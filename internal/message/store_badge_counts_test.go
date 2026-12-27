package message

import (
	"testing"
	"time"
)

// TestBadgeCountsMatchLocalList reproduces the Dec 27 2026 report: the
// unified Spam badge showed 35 and Trash 32 while the Spam list said
// "No messages in this folder", across refresh and reload. The badge
// queries summed folders.unread_count — the server's whole-mailbox
// STATUS UNSEEN, which counts mail older than the sync period (and any
// stale value a failed STATUS left behind) — while the list shows only
// local rows inside the sync window. The badge must count the same
// rows the list can show: local, not hidden, unread.
func TestBadgeCountsMatchLocalList(t *testing.T) {
	s, _, acct1, inbox1 := newBodyFailedTestStore(t)
	db := s.db
	now := time.Now().UTC()

	// Second account, as in the report (two accounts in the sidebar).
	const acct2 = "acct-2"
	if _, err := db.Exec(
		`INSERT INTO accounts (id, name, email, imap_host, smtp_host, username)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		acct2, "Test 2", "test2@example.com", "imap.example.com", "smtp.example.com", "test2@example.com",
	); err != nil {
		t.Fatalf("seed account 2: %v", err)
	}

	// Cached server counts exactly as in the screenshot: Spam 35 and
	// Trash 32 across the two accounts, plus a large whole-mailbox
	// inbox count. No local spam/trash rows at all — the list is empty.
	folders := []struct {
		id, accountID, name, typ string
		total, unread            int
	}{
		{"spam-1", acct1, "Spam", "spam", 40, 20},
		{"spam-2", acct2, "Junk", "spam", 20, 15},
		{"trash-1", acct1, "Trash", "trash", 32, 32},
		{"sent-1", acct1, "Sent", "sent", 10, 4},
		{"drafts-1", acct1, "Drafts", "drafts", 3, 3},
	}
	for _, f := range folders {
		if _, err := db.Exec(
			`INSERT INTO folders (id, account_id, name, path, folder_type, total_count, unread_count)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			f.id, f.accountID, f.name, f.name, f.typ, f.total, f.unread,
		); err != nil {
			t.Fatalf("seed folder %s: %v", f.id, err)
		}
	}
	if _, err := db.Exec(
		`UPDATE folders SET total_count = 7739, unread_count = 7739 WHERE id = ?`, inbox1,
	); err != nil {
		t.Fatalf("seed inbox counts: %v", err)
	}

	// Local rows the list can show: two unread inbox, one read inbox,
	// one unread sent. Nothing in spam/trash/drafts.
	msgs := []*Message{
		{ID: "m-in-1", AccountID: acct1, FolderID: inbox1, UID: 1, Subject: "Unread A", FromEmail: "a@example.com", Date: now.Add(-time.Hour)},
		{ID: "m-in-2", AccountID: acct1, FolderID: inbox1, UID: 2, Subject: "Unread B", FromEmail: "b@example.com", Date: now.Add(-2 * time.Hour), IsStarred: true},
		{ID: "m-in-3", AccountID: acct1, FolderID: inbox1, UID: 3, Subject: "Read", FromEmail: "c@example.com", Date: now.Add(-3 * time.Hour), IsRead: true},
		{ID: "m-sent-1", AccountID: acct1, FolderID: "sent-1", UID: 1, Subject: "Sent unread", FromEmail: "me@example.com", Date: now.Add(-4 * time.Hour)},
	}
	for _, m := range msgs {
		if err := s.Create(m); err != nil {
			t.Fatalf("Create %s: %v", m.ID, err)
		}
	}
	// A hidden unread row is filtered out of every list, so it must not
	// count toward a badge either.
	if _, err := db.Exec(
		`INSERT INTO messages (id, account_id, folder_id, uid, subject, from_email, date, is_read, is_hidden)
		 VALUES ('m-hidden', ?, 'spam-1', 99, 'Hidden', 'x@example.com', ?, 0, 1)`,
		acct1, now.Format(time.RFC3339),
	); err != nil {
		t.Fatalf("seed hidden message: %v", err)
	}

	// The list side of the screenshot: unified Spam is empty.
	convs, err := s.ListConversationsUnifiedFolder("spam", 0, 10, "newest", "", "", "")
	if err != nil {
		t.Fatalf("ListConversationsUnifiedFolder(spam): %v", err)
	}
	if len(convs) != 0 {
		t.Fatalf("unified spam list = %d conversations, want 0", len(convs))
	}

	counts, err := s.GetUnifiedFolderUnreadCounts()
	if err != nil {
		t.Fatalf("GetUnifiedFolderUnreadCounts: %v", err)
	}
	want := map[string]int{
		"inbox": 2, "starred": 1, "sent": 1, "drafts": 0, "spam": 0, "trash": 0,
	}
	for typ, wantN := range want {
		if counts[typ] != wantN {
			t.Errorf("badge %s = %d, want %d (all: %v)", typ, counts[typ], wantN, counts)
		}
	}

	// The OS badge source follows the same definition.
	inboxUnread, err := s.GetUnifiedInboxUnreadCount()
	if err != nil {
		t.Fatalf("GetUnifiedInboxUnreadCount: %v", err)
	}
	if inboxUnread != 2 {
		t.Errorf("unified inbox unread = %d, want 2", inboxUnread)
	}

	// Per-folder badge counts (account tree) follow it too, including
	// folders with no local unread rows reporting an explicit zero.
	perFolder, err := s.UnreadCountsByFolderIDs([]string{inbox1, "spam-1", "trash-1", "sent-1"})
	if err != nil {
		t.Fatalf("UnreadCountsByFolderIDs: %v", err)
	}
	wantPerFolder := map[string]int{inbox1: 2, "spam-1": 0, "trash-1": 0, "sent-1": 1}
	for id, wantN := range wantPerFolder {
		if perFolder[id] != wantN {
			t.Errorf("per-folder badge %s = %d, want %d (all: %v)", id, perFolder[id], wantN, perFolder)
		}
	}
}
