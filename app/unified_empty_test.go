package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/absonsnet/daak/internal/database"
)

// EmptyUnifiedFolder clears one folder type ("spam" or "trash") across all
// accounts, continuing past a failing account and reporting it instead of
// aborting.
//
// DeletePermanently emits a Wails event, and the Wails runtime calls
// log.Fatalf (os.Exit) when the context carries no runtime — which a test
// context never does. The fatal happens AFTER the local delete commits,
// so tests that actually delete messages run in a child test process (as
// in empty_folder_test.go) and the parent asserts the DB state left
// behind. Tests that delete nothing (empty folders, invalid type, a
// delete that fails before the emit) run in-process and assert the
// returned result directly.

// runEmptyUnifiedChild runs TestEmptyUnifiedFolder_PositiveChild once
// against the DB file at dbPath. The child exits non-zero via the Wails
// fatal after the first successful delete commits; that is expected —
// only a real test failure ("FAIL" in the output) fails the parent.
func runEmptyUnifiedChild(t *testing.T, dbPath, op string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run", `^TestEmptyUnifiedFolder_PositiveChild$`, "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), "DAAK_UNIFIED_DB="+dbPath, "DAAK_UNIFIED_OP="+op)
	out, _ := cmd.CombinedOutput()
	if strings.Contains(string(out), "FAIL") {
		t.Fatalf("child test failed:\n%s", out)
	}
}

// runEmptyUnifiedPositive seeds the two-account DB, runs the child twice
// (each child run dies after one account's delete commits, so two runs
// cover both accounts), and asserts the named folder type was cleared
// everywhere else untouched.
func runEmptyUnifiedPositive(t *testing.T, op string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db := seedEmptyFolderDB(t, dbPath)
	// Close before spawning the child so it can open the same file.
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	runEmptyUnifiedChild(t, dbPath, op)
	runEmptyUnifiedChild(t, dbPath, op)

	db2, err := database.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer db2.Close()
	for _, acct := range []string{"1", "2"} {
		if got := countMessagesInFolder(t, db2, op+"-"+acct); got != 0 {
			t.Fatalf("messages in %s-%s = %d, want 0 (folder emptied)", op, acct, got)
		}
	}
	// Everything else must be untouched.
	for _, f := range []string{"inbox-1", "spam-1", "trash-1", "spam-2", "trash-2"} {
		if strings.HasPrefix(f, op+"-") {
			continue
		}
		if got := countMessagesInFolder(t, db2, f); got != 1 {
			t.Fatalf("messages in %s = %d, want 1 (untouched)", f, got)
		}
	}
}

func TestEmptyUnifiedFolder_AllSpamCleared(t *testing.T) {
	runEmptyUnifiedPositive(t, "spam")
}

func TestEmptyUnifiedFolder_AllTrashCleared(t *testing.T) {
	runEmptyUnifiedPositive(t, "trash")
}

func TestEmptyUnifiedFolder_PositiveChild(t *testing.T) {
	dbPath := os.Getenv("DAAK_UNIFIED_DB")
	op := os.Getenv("DAAK_UNIFIED_OP")
	if dbPath == "" || op == "" {
		t.Skip("not a child run (DAAK_UNIFIED_DB / DAAK_UNIFIED_OP unset)")
	}
	db, err := database.Open(dbPath)
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	a := newEmptyFolderTestApp(t, db)
	if _, err := a.EmptyUnifiedFolder(op); err != nil {
		t.Fatalf("EmptyUnifiedFolder(%q): %v", op, err)
	}
}

// failDeleteMessage installs a trigger that aborts the delete of one
// message row, simulating a per-account delete failure at the store
// layer without touching production code. (SQLite triggers cannot use
// bound parameters, so the test-only message ID is inlined as a quoted
// literal.)
func failDeleteMessage(t *testing.T, db *database.DB, messageID string) {
	t.Helper()
	literal := "'" + strings.ReplaceAll(messageID, "'", "''") + "'"
	if _, err := db.Exec(
		`CREATE TRIGGER fail_delete_msg BEFORE DELETE ON messages WHEN OLD.id = ` + literal +
			` BEGIN SELECT RAISE(ABORT, 'simulated delete failure'); END`,
	); err != nil {
		t.Fatalf("create fail-delete trigger: %v", err)
	}
}

// orderAccounts pins the processing order so the failing account is
// attempted first.
func orderAccounts(t *testing.T, db *database.DB) {
	t.Helper()
	if _, err := db.Exec(`UPDATE accounts SET order_index = 0 WHERE id = 'acct-1'`); err != nil {
		t.Fatalf("order acct-1: %v", err)
	}
	if _, err := db.Exec(`UPDATE accounts SET order_index = 1 WHERE id = 'acct-2'`); err != nil {
		t.Fatalf("order acct-2: %v", err)
	}
}

func TestEmptyUnifiedFolder_OneAccountFails(t *testing.T) {
	db := seedEmptyFolderDB(t, filepath.Join(t.TempDir(), "test.db"))
	a := newEmptyFolderTestApp(t, db)
	orderAccounts(t, db)
	failDeleteMessage(t, db, "msg-spam-1")
	// acct-2's spam is already empty, so no successful delete happens
	// anywhere and the call returns normally in-process.
	if _, err := db.Exec(`DELETE FROM messages WHERE id = 'msg-spam-2'`); err != nil {
		t.Fatalf("empty acct-2 spam: %v", err)
	}
	// acct-2 has no email address: its Emptied entry must fall back to
	// the account ID.
	if _, err := db.Exec(`UPDATE accounts SET email = '' WHERE id = 'acct-2'`); err != nil {
		t.Fatalf("clear acct-2 email: %v", err)
	}

	result, err := a.EmptyUnifiedFolder("spam")
	if err != nil {
		t.Fatalf("EmptyUnifiedFolder returned error %v, want nil (partial failure is reported via Failed)", err)
	}
	if result.Deleted != 0 {
		t.Fatalf("Deleted = %d, want 0", result.Deleted)
	}
	if len(result.Emptied) != 1 || result.Emptied[0] != "acct-2" {
		t.Fatalf("Emptied = %v, want [acct-2] (email fallback)", result.Emptied)
	}
	if len(result.Failed) != 1 {
		t.Fatalf("Failed = %v, want exactly one failure", result.Failed)
	}
	f := result.Failed[0]
	if f.AccountID != "acct-1" {
		t.Fatalf("Failed[0].AccountID = %q, want acct-1", f.AccountID)
	}
	if f.Email != "acct-1@example.com" {
		t.Fatalf("Failed[0].Email = %q, want acct-1@example.com", f.Email)
	}
	if !strings.Contains(f.Error, "failed to delete messages batch") {
		t.Fatalf("Failed[0].Error = %q, want it to name the delete failure", f.Error)
	}
	// The failed account's spam is untouched; nothing else changed.
	if got := countMessagesInFolder(t, db, "spam-1"); got != 1 {
		t.Fatalf("messages in spam-1 = %d, want 1 (failed account untouched)", got)
	}
	for _, f := range []string{"inbox-1", "trash-1", "trash-2"} {
		if got := countMessagesInFolder(t, db, f); got != 1 {
			t.Fatalf("messages in %s = %d, want 1 (untouched)", f, got)
		}
	}
}

// TestEmptyUnifiedFolder_OneAccountFailsOthersStillCleared proves the
// continuation with a real delete: acct-1's delete fails, acct-2's spam
// must still be cleared. Runs in a child process because acct-2's
// delete commits and then hits the Wails emit fatal.
func TestEmptyUnifiedFolder_OneAccountFailsOthersStillCleared(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db := seedEmptyFolderDB(t, dbPath)
	orderAccounts(t, db)
	failDeleteMessage(t, db, "msg-spam-1")
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	runEmptyUnifiedChild(t, dbPath, "spam")

	db2, err := database.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer db2.Close()
	if got := countMessagesInFolder(t, db2, "spam-1"); got != 1 {
		t.Fatalf("messages in spam-1 = %d, want 1 (failed account untouched)", got)
	}
	if got := countMessagesInFolder(t, db2, "spam-2"); got != 0 {
		t.Fatalf("messages in spam-2 = %d, want 0 (cleared despite acct-1 failing)", got)
	}
	for _, f := range []string{"inbox-1", "trash-1", "trash-2"} {
		if got := countMessagesInFolder(t, db2, f); got != 1 {
			t.Fatalf("messages in %s = %d, want 1 (untouched)", f, got)
		}
	}
}

// seedAccountsOnlyDB creates a migrated temp DB with two accounts and no
// folders at all.
func seedAccountsOnlyDB(t *testing.T, path string) *database.DB {
	t.Helper()
	db, err := database.Open(path)
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	for _, acct := range []string{"acct-1", "acct-2"} {
		if _, err := db.Exec(
			`INSERT INTO accounts (id, name, email, imap_host, smtp_host, username) VALUES (?, ?, ?, ?, ?, ?)`,
			acct, "Test "+acct, acct+"@example.com", "imap.example.com", "smtp.example.com", acct+"@example.com",
		); err != nil {
			t.Fatalf("seed account: %v", err)
		}
	}
	return db
}

func TestEmptyUnifiedFolder_NoFolders(t *testing.T) {
	db := seedAccountsOnlyDB(t, filepath.Join(t.TempDir(), "test.db"))
	a := newEmptyFolderTestApp(t, db)

	for _, op := range []string{"spam", "trash"} {
		result, err := a.EmptyUnifiedFolder(op)
		if err != nil {
			t.Fatalf("EmptyUnifiedFolder(%q) returned error %v, want nil no-op", op, err)
		}
		if result.Deleted != 0 {
			t.Fatalf("EmptyUnifiedFolder(%q) Deleted = %d, want 0", op, result.Deleted)
		}
		if len(result.Emptied) != 0 {
			t.Fatalf("EmptyUnifiedFolder(%q) Emptied = %v, want empty", op, result.Emptied)
		}
		if len(result.Failed) != 0 {
			t.Fatalf("EmptyUnifiedFolder(%q) Failed = %v, want empty", op, result.Failed)
		}
	}
}

func TestEmptyUnifiedFolder_InvalidTypeRefused(t *testing.T) {
	db := seedEmptyFolderDB(t, filepath.Join(t.TempDir(), "test.db"))
	a := newEmptyFolderTestApp(t, db)

	// The type guard must refuse anything but exactly "spam" or "trash" —
	// including folder types that really exist, like the inbox — and must
	// never delete a message.
	for _, bad := range []string{"inbox", "INBOX", "Spam", "sent", "all", ""} {
		if _, err := a.EmptyUnifiedFolder(bad); err == nil {
			t.Fatalf("EmptyUnifiedFolder(%q) should error, got nil", bad)
		}
	}
	for _, f := range []string{"inbox-1", "spam-1", "trash-1", "spam-2", "trash-2"} {
		if got := countMessagesInFolder(t, db, f); got != 1 {
			t.Fatalf("messages in %s = %d, want 1 (nothing deleted)", f, got)
		}
	}
}
