package app

import (
	"github.com/absonsnet/daak/internal/logging"
	"github.com/absonsnet/daak/internal/message"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// Folder count maintenance for local actions (read flips, moves, deletes).
//
// Two different counts live here, and they must not be conflated:
//
//   - folders.total_count / unread_count hold the server's whole-mailbox
//     numbers (STATUS MESSAGES / UNSEEN, written by the sync paths).
//     Local message rows only cover the account's sync window, so
//     recounting them into those columns would replace a 7739 with the
//     window's 403 until the next sync. Actions therefore apply the
//     delta they caused, computed from the pre-mutation message
//     objects. The stored counts feed the whole-folder mark coverage
//     check and the "older than your sync period" empty state.
//   - Sidebar badges (unified, per-account tree, account header, OS
//     badge) count the local rows the message list can show: unread
//     and not hidden. Badging the server number put 35 on an empty
//     Spam list — mail older than the sync period is real, but a badge
//     on a folder that opens empty reads as a stuck counter, and no
//     refresh could clear it (Dec 27 2026 report). Every badge surface
//     therefore recomputes from the messages table; see the badge-count
//     note in internal/message/store.go.

// unreadIn counts the unread messages in msgs.
func unreadIn(msgs []*message.Message) int {
	n := 0
	for _, m := range msgs {
		if m != nil && !m.IsRead {
			n++
		}
	}
	return n
}

// readFlipDelta is the signed change in unread count from marking msgs with
// isRead: messages already in that state contribute nothing.
func readFlipDelta(msgs []*message.Message, isRead bool) int {
	flipped := 0
	for _, m := range msgs {
		if m != nil && m.IsRead != isRead {
			flipped++
		}
	}
	if isRead {
		return -flipped
	}
	return flipped
}

// adjustFolderCounts shifts one folder's stored server counts and
// records the folder in counts for the folders:countsChanged event.
// The recorded value is replaced with the local badge count at emit
// time (badgeCounts), so callers never publish a server number as a
// badge.
func (a *App) adjustFolderCounts(counts map[string]int, folderID string, totalDelta, unreadDelta int) {
	f, err := a.folderStore.AdjustCounts(folderID, totalDelta, unreadDelta)
	if err != nil {
		log := logging.WithComponent("app")
		log.Error().Err(err).Str("folderID", folderID).Msg("Failed to adjust folder counts")
		return
	}
	counts[folderID] = f.UnreadCount
}

// badgeCounts rewrites a folderID → count map with the badge
// definition (local unread rows) for the same folder IDs. Callers pass
// whatever count they have — usually the stored server number after a
// sync or delta — and the database, not the caller, decides what the
// sidebar shows. On a query failure the caller's values pass through
// unchanged rather than dropping the event: the next sync or reload
// recomputes from the database anyway.
func (a *App) badgeCounts(counts map[string]int) map[string]int {
	if len(counts) == 0 || a.messageStore == nil {
		return counts
	}
	ids := make([]string, 0, len(counts))
	for id := range counts {
		ids = append(ids, id)
	}
	local, err := a.messageStore.UnreadCountsByFolderIDs(ids)
	if err != nil {
		log := logging.WithComponent("app")
		log.Error().Err(err).Msg("Failed to recompute badge counts; publishing caller counts")
		return counts
	}
	return local
}

// emitFolderCounts publishes updated unread counts to the sidebar.
func (a *App) emitFolderCounts(counts map[string]int) {
	a.emitFolderCountsChanged(counts)
}

// emitFolderCountsChanged publishes updated badge counts to the
// sidebar and refreshes the OS unread badge (Dock/taskbar/tray).
// Every path that changes unread counts — sync completion, read
// flips, moves, deletes — must emit through here so the badge never
// goes stale. The payload is recomputed as local badge counts
// (badgeCounts) whatever the caller passed in.
func (a *App) emitFolderCountsChanged(counts map[string]int) {
	if len(counts) == 0 {
		return
	}
	wailsRuntime.EventsEmit(a.ctx, "folders:countsChanged", a.badgeCounts(counts))
	a.refreshBadge()
}
