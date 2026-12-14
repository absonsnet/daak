package pgp

import (
	"path/filepath"
	"testing"

	"github.com/absonsnet/daak/internal/database"
	"github.com/rs/zerolog"
)

// TestSaveKey_SameKeyTwoAccounts (upstream hkdb/aerion#517): one PGP key
// attached to two accounts keeps a row per account. Importing into the
// second account must not move the first account's row away, re-import
// into the same account refreshes that row and adopts its ID, and
// deleting one account's copy leaves the other account's untouched.
func TestSaveKey_SameKeyTwoAccounts(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, acc := range []struct{ id, email string }{{"a", "a@x.test"}, {"b", "b@x.test"}} {
		if _, err := db.Exec(
			`INSERT INTO accounts (id, name, email, imap_host, smtp_host, username) VALUES (?, ?, ?, 'imap', 'smtp', ?)`,
			acc.id, acc.id, acc.email, acc.email,
		); err != nil {
			t.Fatalf("insert account %s: %v", acc.id, err)
		}
	}
	store := NewStore(db.DB, zerolog.Nop())

	newKey := func(accountID, email string) *Key {
		return &Key{
			AccountID:   accountID,
			Email:       email,
			Emails:      []string{"a@x.test", "b@x.test"},
			KeyID:       "0000000000000001",
			Fingerprint: "FP1",
			UserID:      "A <a@x.test>",
			Algorithm:   "EdDSA",
		}
	}

	keyA := newKey("a", "a@x.test")
	keyA.IsDefault = true
	if err := store.SaveKey(keyA, "pub"); err != nil {
		t.Fatalf("SaveKey account a: %v", err)
	}
	if keyA.ID == "" {
		t.Fatal("SaveKey did not assign an ID")
	}
	// Pretend the private key was stored on account a's row.
	if _, err := db.Exec(`UPDATE pgp_keys SET encrypted_private_key = 'enc-priv' WHERE id = ?`, keyA.ID); err != nil {
		t.Fatal(err)
	}

	keyB := newKey("b", "b@x.test")
	keyB.IsDefault = true
	if err := store.SaveKey(keyB, "pub"); err != nil {
		t.Fatalf("SaveKey same key account b: %v", err)
	}
	if keyB.ID == "" || keyB.ID == keyA.ID {
		t.Fatalf("account b row ID = %q, want its own row distinct from a's %q", keyB.ID, keyA.ID)
	}

	// Both accounts still hold the key; a's row was not moved or stripped.
	for acc, wantID := range map[string]string{"a": keyA.ID, "b": keyB.ID} {
		keys, err := store.ListKeys(acc)
		if err != nil {
			t.Fatalf("ListKeys %s: %v", acc, err)
		}
		if len(keys) != 1 || keys[0].ID != wantID {
			t.Fatalf("ListKeys %s = %+v, want the one key %s", acc, keys, wantID)
		}
		if len(keys[0].Emails) != 2 {
			t.Errorf("ListKeys %s emails = %v, want both addresses", acc, keys[0].Emails)
		}
	}
	var encPriv string
	if err := db.QueryRow(`SELECT encrypted_private_key FROM pgp_keys WHERE id = ?`, keyA.ID).Scan(&encPriv); err != nil || encPriv != "enc-priv" {
		t.Errorf("account a encrypted_private_key = %q, %v; want kept", encPriv, err)
	}

	// Per-account default selection is independent.
	if err := store.SetDefaultKey("a", keyA.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDefaultKey("b", keyB.ID); err != nil {
		t.Fatal(err)
	}
	for acc, wantID := range map[string]string{"a": keyA.ID, "b": keyB.ID} {
		def, _, err := store.GetDefaultKey(acc)
		if err != nil || def.ID != wantID {
			t.Errorf("GetDefaultKey %s = %+v, %v; want %s", acc, def, err, wantID)
		}
	}

	// Lookup by a secondary address on the key finds the account's row.
	byAlias, _, err := store.GetKeyByEmail("b", "A@x.test")
	if err != nil || byAlias == nil || byAlias.ID != keyB.ID {
		t.Errorf("GetKeyByEmail b by secondary address = %+v, %v; want %s", byAlias, err, keyB.ID)
	}

	// Re-import into account a: same row, ID adopted, default and
	// private key preserved even though the import says not-default.
	reimport := newKey("a", "a@x.test")
	reimport.IsDefault = false
	if err := store.SaveKey(reimport, "pub2"); err != nil {
		t.Fatalf("re-import account a: %v", err)
	}
	if reimport.ID != keyA.ID {
		t.Errorf("re-import ID = %q, want existing row %q adopted", reimport.ID, keyA.ID)
	}
	keysA, err := store.ListKeys("a")
	if err != nil || len(keysA) != 1 || !keysA[0].IsDefault {
		t.Errorf("account a after re-import = %+v, %v; want one key still default", keysA, err)
	}
	if err := db.QueryRow(`SELECT encrypted_private_key FROM pgp_keys WHERE id = ?`, keyA.ID).Scan(&encPriv); err != nil || encPriv != "enc-priv" {
		t.Errorf("account a encrypted_private_key after re-import = %q, %v; want kept", encPriv, err)
	}

	// Deleting account b's copy leaves account a's key in place.
	if err := store.DeleteKey(keyB.ID); err != nil {
		t.Fatal(err)
	}
	if keys, err := store.ListKeys("b"); err != nil || len(keys) != 0 {
		t.Errorf("ListKeys b after delete = %+v, %v; want none", keys, err)
	}
	if keys, err := store.ListKeys("a"); err != nil || len(keys) != 1 || keys[0].ID != keyA.ID {
		t.Errorf("ListKeys a after deleting b's copy = %+v, %v; want key kept", keys, err)
	}
}
