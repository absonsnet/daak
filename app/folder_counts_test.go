package app

import (
	"path/filepath"
	"testing"

	"github.com/absonsnet/daak/internal/account"
	"github.com/absonsnet/daak/internal/database"
	"github.com/absonsnet/daak/internal/folder"
	"github.com/absonsnet/daak/internal/message"
)

func TestUnreadIn(t *testing.T) {
	msgs := []*message.Message{{IsRead: false}, {IsRead: true}, nil, {IsRead: false}}
	if got := unreadIn(msgs); got != 2 {
		t.Fatalf("unreadIn = %d, want 2", got)
	}
	if got := unreadIn(nil); got != 0 {
		t.Fatalf("unreadIn(nil) = %d, want 0", got)
	}
}

func TestReadFlipDelta(t *testing.T) {
	mixed := []*message.Message{{IsRead: false}, {IsRead: true}, {IsRead: false}}
	cases := []struct {
		name   string
		msgs   []*message.Message
		isRead bool
		want   int
	}{
		{"mark read: two unread flip", mixed, true, -2},
		{"mark unread: one read flips", mixed, false, 1},
		{"already read, mark read", []*message.Message{{IsRead: true}, {IsRead: true}}, true, 0},
		{"already unread, mark unread", []*message.Message{{IsRead: false}}, false, 0},
		{"empty", nil, true, 0},
	}
	for _, tc := range cases {
		if got := readFlipDelta(tc.msgs, tc.isRead); got != tc.want {
			t.Errorf("%s: readFlipDelta = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestFolderBadgesMatchLocalList: per-account tree badges and the
// folders:countsChanged payload follow the same definition as the
// unified badges — local unread rows — not the stored server counts.
// Seed mirrors the Dec 27 2026 report: Spam stored unread 35 with no
// local rows (empty list), Inbox stored 7739 with one local unread.
// The stored total stays untouched: it still describes the server
// mailbox for the Empty menu gate and the older-mail empty state.
func TestFolderBadgesMatchLocalList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := database.Open(path)
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO accounts (id, name, email, imap_host, smtp_host, username)
		 VALUES ('acct-1', 'Test', 'test@example.com', 'imap.example.com', 'smtp.example.com', 'test@example.com')`,
	); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	for _, f := range []struct {
		id, name, typ string
		total, unread int
	}{
		{"inbox-1", "INBOX", "inbox", 7739, 7739},
		{"spam-1", "Spam", "spam", 40, 35},
	} {
		if _, err := db.Exec(
			`INSERT INTO folders (id, account_id, name, path, folder_type, total_count, unread_count)
			 VALUES (?, 'acct-1', ?, ?, ?, ?, ?)`,
			f.id, f.name, f.name, f.typ, f.total, f.unread,
		); err != nil {
			t.Fatalf("seed folder %s: %v", f.id, err)
		}
	}
	if _, err := db.Exec(
		`INSERT INTO messages (id, account_id, folder_id, uid, subject, from_email, is_read)
		 VALUES ('m-1', 'acct-1', 'inbox-1', 1, 'Unread', 'a@example.com', 0)`,
	); err != nil {
		t.Fatalf("seed message: %v", err)
	}

	a := &App{
		accountStore: account.NewStore(db),
		folderStore:  folder.NewStore(db),
		messageStore: message.NewStore(db),
	}

	tree, err := a.GetFolderTree("acct-1")
	if err != nil {
		t.Fatalf("GetFolderTree: %v", err)
	}
	badges := map[string]int{}
	totals := map[string]int{}
	var walk func(trees []*folder.FolderTree)
	walk = func(trees []*folder.FolderTree) {
		for _, tr := range trees {
			if tr.Folder != nil {
				badges[tr.Folder.ID] = tr.Folder.UnreadCount
				totals[tr.Folder.ID] = tr.Folder.TotalCount
			}
			walk(tr.Children)
		}
	}
	walk(tree)
	if badges["spam-1"] != 0 {
		t.Errorf("spam tree badge = %d, want 0 (empty local list)", badges["spam-1"])
	}
	if badges["inbox-1"] != 1 {
		t.Errorf("inbox tree badge = %d, want 1 (one local unread)", badges["inbox-1"])
	}
	if totals["spam-1"] != 40 || totals["inbox-1"] != 7739 {
		t.Errorf("stored totals changed: %v, want spam 40 / inbox 7739", totals)
	}

	// The event payload is recomputed the same way, whatever server
	// count the caller passed in.
	got := a.badgeCounts(map[string]int{"spam-1": 35, "inbox-1": 7739})
	if got["spam-1"] != 0 || got["inbox-1"] != 1 {
		t.Errorf("badgeCounts = %v, want spam-1:0 inbox-1:1", got)
	}
}
