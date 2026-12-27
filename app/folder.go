package app

import (
	"fmt"

	"github.com/absonsnet/daak/internal/folder"
	"github.com/absonsnet/daak/internal/logging"
)

// ============================================================================
// Folder API - Exposed to frontend via Wails bindings
// ============================================================================

// overlayBadgeCounts replaces each folder's UnreadCount with the
// badge count (local unread rows) for the frontend. The stored column
// holds the server's whole-mailbox UNSEEN, which badged an empty Spam
// list with 35 (Dec 27 2026 report); TotalCount keeps the server
// number, which the Empty menu gate and the older-mail empty state
// still need. See folder_counts.go. A query failure leaves the stored
// values in place rather than failing the folder list.
func (a *App) overlayBadgeCounts(folders []*folder.Folder) {
	if len(folders) == 0 || a.messageStore == nil {
		return
	}
	ids := make([]string, 0, len(folders))
	for _, f := range folders {
		if f != nil {
			ids = append(ids, f.ID)
		}
	}
	counts, err := a.messageStore.UnreadCountsByFolderIDs(ids)
	if err != nil {
		log := logging.WithComponent("app")
		log.Error().Err(err).Msg("Failed to overlay badge counts on folder list")
		return
	}
	for _, f := range folders {
		if f != nil {
			f.UnreadCount = counts[f.ID]
		}
	}
}

// GetFolders returns all folders for an account. UnreadCount is the
// badge count (local unread rows), not the stored server count.
func (a *App) GetFolders(accountID string) ([]*folder.Folder, error) {
	folders, err := a.folderStore.List(accountID)
	if err != nil {
		return nil, err
	}
	a.overlayBadgeCounts(folders)

	// Sort folders (special folders first)
	folder.SortFolders(folders)
	return folders, nil
}

// GetFolderTree returns folders as a tree structure. UnreadCount is
// the badge count (local unread rows), not the stored server count.
func (a *App) GetFolderTree(accountID string) ([]*folder.FolderTree, error) {
	folders, err := a.folderStore.List(accountID)
	if err != nil {
		return nil, err
	}
	a.overlayBadgeCounts(folders)

	// Sort folders (INBOX first, then special folders, then alphabetically)
	folder.SortFolders(folders)
	return folder.BuildTree(folders), nil
}

// syncFoldersSkipStatus synchronizes the folder list with the IMAP server,
// skipping the STATUS round trip for the given mailbox paths (the folders the
// caller is about to message-sync), then checkpoints the WAL.
func (a *App) syncFoldersSkipStatus(accountID string, skipStatusPaths map[string]bool) error {
	log := logging.WithComponent("app")
	err := a.syncEngine.SyncFoldersSkipStatus(a.ctx, accountID, skipStatusPaths)
	if err == nil {
		// Checkpoint WAL after heavy sync operation
		if checkpointErr := a.db.Checkpoint(); checkpointErr != nil {
			log.Warn().Err(checkpointErr).Msg("WAL checkpoint after SyncFolders failed")
		}
	}
	return err
}

// GetAccountFoldersForMapping returns all folders for an account (for folder mapping UI).
// Triggers a folder sync if no folders exist yet.
func (a *App) GetAccountFoldersForMapping(accountID string) ([]*folder.Folder, error) {
	log := logging.WithComponent("app")

	folders, err := a.folderStore.List(accountID)
	if err != nil {
		return nil, fmt.Errorf("failed to list folders: %w", err)
	}

	// If no folders, trigger sync first
	if len(folders) == 0 {
		log.Info().Str("accountID", accountID).Msg("No folders found, triggering sync")
		if err := a.syncEngine.SyncFolders(a.ctx, accountID); err != nil {
			return nil, fmt.Errorf("failed to sync folders: %w", err)
		}
		folders, err = a.folderStore.List(accountID)
		if err != nil {
			return nil, fmt.Errorf("failed to list folders after sync: %w", err)
		}
	}

	// Sort using existing logic
	folder.SortFolders(folders)
	return folders, nil
}

// GetAutoDetectedFolders returns the auto-detected special folders for an account.
// Returns map of folder type -> folder path (e.g., {"sent": "Sent Mail", "trash": "Deleted Items"}).
func (a *App) GetAutoDetectedFolders(accountID string) (map[string]string, error) {
	folders, err := a.folderStore.List(accountID)
	if err != nil {
		return nil, fmt.Errorf("failed to list folders: %w", err)
	}

	result := make(map[string]string)
	for _, f := range folders {
		if f.Type != folder.TypeFolder && f.Type != folder.TypeInbox {
			result[string(f.Type)] = f.Path
		}
	}
	return result, nil
}

// GetSpecialFolder returns the folder for a special type, checking account mappings first.
// If no mapping is set, falls back to auto-detected folder type.
func (a *App) GetSpecialFolder(accountID string, folderType folder.Type) (*folder.Folder, error) {
	// Get account to check mappings
	acc, err := a.accountStore.Get(accountID)
	if err != nil {
		return nil, fmt.Errorf("failed to get account: %w", err)
	}
	if acc == nil {
		return nil, fmt.Errorf("account not found: %s", accountID)
	}

	// Check if account has a manual mapping
	mappedPath := acc.GetFolderMapping(string(folderType))
	if mappedPath != "" {
		f, err := a.folderStore.GetByPath(accountID, mappedPath)
		if err != nil {
			return nil, err
		}
		if f != nil {
			return f, nil
		}
		// Mapped folder not found, fall through to auto-detect
	}

	// Fall back to auto-detected type
	f, err := a.folderStore.GetByType(accountID, folderType)
	if err != nil {
		return nil, err
	}
	if f != nil {
		return f, nil
	}

	// Gmail has no Archive folder: archiving there is "remove the Inbox
	// label", which over IMAP is a move to All Mail. The sync-time mapping
	// default (#464) covers accounts that have synced since it landed, but
	// an account whose mapping was never persisted (or whose folders were
	// never synced) still has nowhere to archive to — fall back to All Mail
	// here so Archive works instead of failing with "no archive folder
	// configured".
	if folderType == folder.TypeArchive {
		return a.folderStore.GetByType(accountID, folder.TypeAll)
	}
	return nil, nil
}

// SubscribeFolder subscribes to an IMAP folder for automatic sync.
func (a *App) SubscribeFolder(accountID, folderID string) error {
	log := logging.WithComponent("app")

	f, err := a.folderStore.Get(folderID)
	if err != nil {
		return fmt.Errorf("failed to get folder: %w", err)
	}
	if f == nil {
		return fmt.Errorf("folder not found: %s", folderID)
	}

	// Subscribe on IMAP server
	conn, connErr := a.syncEngine.GetPoolConnection(a.ctx, accountID)
	if connErr != nil {
		return fmt.Errorf("failed to get IMAP connection: %w", connErr)
	}
	defer a.syncEngine.ReleasePoolConnection(conn)

	if subErr := conn.Client().Subscribe(f.Path); subErr != nil {
		return fmt.Errorf("IMAP SUBSCRIBE failed: %w", subErr)
	}

	// Update local cache
	if dbErr := a.folderStore.UpdateSubscribed(folderID, true); dbErr != nil {
		log.Warn().Err(dbErr).Msg("Failed to update local subscription cache")
	}

	log.Info().Str("folder", f.Path).Msg("Subscribed to folder")
	return nil
}

// UnsubscribeFolder unsubscribes from an IMAP folder for automatic sync.
func (a *App) UnsubscribeFolder(accountID, folderID string) error {
	log := logging.WithComponent("app")

	f, err := a.folderStore.Get(folderID)
	if err != nil {
		return fmt.Errorf("failed to get folder: %w", err)
	}
	if f == nil {
		return fmt.Errorf("folder not found: %s", folderID)
	}

	// Unsubscribe on IMAP server
	conn, connErr := a.syncEngine.GetPoolConnection(a.ctx, accountID)
	if connErr != nil {
		return fmt.Errorf("failed to get IMAP connection: %w", connErr)
	}
	defer a.syncEngine.ReleasePoolConnection(conn)

	if subErr := conn.Client().Unsubscribe(f.Path); subErr != nil {
		return fmt.Errorf("IMAP UNSUBSCRIBE failed: %w", subErr)
	}

	// Update local cache
	if dbErr := a.folderStore.UpdateSubscribed(folderID, false); dbErr != nil {
		log.Warn().Err(dbErr).Msg("Failed to update local subscription cache")
	}

	log.Info().Str("folder", f.Path).Msg("Unsubscribed from folder")
	return nil
}

// SubscribeAllFolders subscribes to all IMAP folders for an account.
func (a *App) SubscribeAllFolders(accountID string) error {
	log := logging.WithComponent("app")

	folders, err := a.folderStore.List(accountID)
	if err != nil {
		return fmt.Errorf("failed to list folders: %w", err)
	}

	conn, connErr := a.syncEngine.GetPoolConnection(a.ctx, accountID)
	if connErr != nil {
		return fmt.Errorf("failed to get IMAP connection: %w", connErr)
	}
	defer a.syncEngine.ReleasePoolConnection(conn)

	for _, f := range folders {
		if subErr := conn.Client().Subscribe(f.Path); subErr != nil {
			log.Warn().Err(subErr).Str("folder", f.Path).Msg("Failed to subscribe")
			continue
		}
		if err := a.folderStore.UpdateSubscribed(f.ID, true); err != nil {
			log.Warn().Err(err).Str("folder", f.Path).Msg("Failed to update subscribed flag")
		}
	}

	log.Info().Str("accountID", accountID).Int("count", len(folders)).Msg("Subscribed to all folders")
	return nil
}
