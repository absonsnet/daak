package credentials

import (
	"database/sql"
	"testing"

	"github.com/absonsnet/daak/internal/crypto"
	"github.com/rs/zerolog"
	_ "modernc.org/sqlite"
)

// Storing a PGP private key under an ID with no pgp_keys row must fail
// instead of silently dropping the key while the import reports
// success (upstream aerion#360: listed key, "credential not found").
func TestSetPGPPrivateKey_UnknownKeyIDFails(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE pgp_keys (
		id TEXT PRIMARY KEY, encrypted_private_key TEXT)`); err != nil {
		t.Fatal(err)
	}
	encryptor, err := crypto.NewEncryptor(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := &Store{db: db, encryptor: encryptor, keyringEnabled: false, log: zerolog.Nop()}

	if err := store.SetPGPPrivateKey("no-such-key", []byte("armored")); err == nil {
		t.Fatal("SetPGPPrivateKey with unknown ID succeeded, want error")
	}

	if _, err := db.Exec("INSERT INTO pgp_keys (id) VALUES ('known-key')"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPGPPrivateKey("known-key", []byte("armored")); err != nil {
		t.Fatalf("SetPGPPrivateKey with known ID: %v", err)
	}
	got, err := store.GetPGPPrivateKey("known-key")
	if err != nil {
		t.Fatalf("GetPGPPrivateKey: %v", err)
	}
	if string(got) != "armored" {
		t.Errorf("round trip = %q, want %q", got, "armored")
	}
}
