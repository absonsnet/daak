package credentials

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/pbkdf2"
	_ "modernc.org/sqlite"
)

// The helpers below reproduce the pre-fix fallback scheme exactly as the
// old internal/crypto code implemented it: the AES key is PBKDF2 over
// "<prefix>:<hostname>:<username>:<uid>" with a random salt, and the key
// file (device.key) holds salt || derived key. They exist so the
// migration tests can build a genuine old install and prove its stored
// values survive the upgrade re-encrypted under a random key.

func oldSchemeKey(salt []byte, prefix string) []byte {
	hostname, _ := os.Hostname()
	username := os.Getenv("USER")
	if username == "" {
		username = os.Getenv("USERNAME")
	}
	machineData := fmt.Sprintf("%s:%s:%s:%d", prefix, hostname, username, os.Getuid())
	return pbkdf2.Key([]byte(machineData), salt, 100000, 32, sha256.New)
}

func oldSchemeEncrypt(t *testing.T, key []byte, plaintext string) string {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(plaintext), nil))
}

func tryDecryptWithKey(key []byte, ciphertext string) (string, error) {
	data, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(data) < gcm.NonceSize() {
		return "", fmt.Errorf("ciphertext too short")
	}
	plaintext, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], nil)
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}

// writeOldInstall creates a data directory and database exactly as a
// pre-fix install would have left them: device.key holds salt ||
// derived key, and fallback ciphertexts sit in the database columns.
// Returns the salt and the old derived keys (current and pre-rename).
func writeOldInstall(t *testing.T, db *sql.DB, dataDir string) (salt, oldKey, preRenameKey []byte) {
	t.Helper()
	salt = make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		t.Fatal(err)
	}
	oldKey = oldSchemeKey(salt, "daak")
	preRenameKey = oldSchemeKey(salt, "aerion")

	keyData := make([]byte, 64)
	copy(keyData[:32], salt)
	copy(keyData[32:], oldKey)
	if err := os.WriteFile(filepath.Join(dataDir, "device.key"), keyData, 0600); err != nil {
		t.Fatal(err)
	}

	stmts := []string{
		`CREATE TABLE accounts (id TEXT PRIMARY KEY, encrypted_password TEXT,
			encrypted_smtp_password TEXT, encrypted_access_token TEXT,
			encrypted_refresh_token TEXT)`,
		`CREATE TABLE contact_sources (id TEXT PRIMARY KEY, encrypted_password TEXT,
			encrypted_access_token TEXT, encrypted_refresh_token TEXT)`,
		`CREATE TABLE oauth_tokens (account_id TEXT, client_config_id TEXT,
			encrypted_access_token TEXT, encrypted_refresh_token TEXT)`,
		`CREATE TABLE smime_certificates (id TEXT PRIMARY KEY, encrypted_private_key TEXT)`,
		`CREATE TABLE pgp_keys (id TEXT PRIMARY KEY, encrypted_private_key TEXT)`,
		`CREATE TABLE extension_secrets (extension TEXT, key TEXT, encrypted_value TEXT,
			created_at INTEGER)`,
		`CREATE TABLE service_secrets (service TEXT PRIMARY KEY, encrypted_value TEXT,
			updated_at DATETIME)`,
		`CREATE TABLE user_oauth_clients (config_id TEXT PRIMARY KEY, encrypted TEXT,
			updated_at DATETIME)`,
		`CREATE TABLE oauth_custom_providers (account_id TEXT PRIMARY KEY, encrypted TEXT,
			updated_at DATETIME)`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}

	inserts := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO accounts VALUES ('acct1', ?, ?, ?, ?)`, []any{
			oldSchemeEncrypt(t, oldKey, "imap-password"),
			// A value never rewritten since before the rename.
			oldSchemeEncrypt(t, preRenameKey, "smtp-password"),
			oldSchemeEncrypt(t, oldKey, "access-token"),
			oldSchemeEncrypt(t, oldKey, "refresh-token"),
		}},
		{`INSERT INTO contact_sources VALUES ('src1', ?, ?, ?)`, []any{
			oldSchemeEncrypt(t, oldKey, "carddav-password"),
			oldSchemeEncrypt(t, oldKey, "cs-access"),
			oldSchemeEncrypt(t, oldKey, "cs-refresh"),
		}},
		{`INSERT INTO oauth_tokens VALUES ('acct1', 'cfg1', ?, ?)`, []any{
			oldSchemeEncrypt(t, oldKey, "ext-access"),
			oldSchemeEncrypt(t, oldKey, "ext-refresh"),
		}},
		{`INSERT INTO smime_certificates VALUES ('cert1', ?)`, []any{
			oldSchemeEncrypt(t, oldKey, "smime-private-key"),
		}},
		{`INSERT INTO pgp_keys VALUES ('key1', ?)`, []any{
			oldSchemeEncrypt(t, oldKey, "pgp-private-key"),
		}},
		{`INSERT INTO extension_secrets VALUES ('ext1', 'k1', ?, 0)`, []any{
			oldSchemeEncrypt(t, oldKey, "extension-secret"),
		}},
		{`INSERT INTO service_secrets VALUES ('deepl', ?, CURRENT_TIMESTAMP)`, []any{
			oldSchemeEncrypt(t, oldKey, "deepl-api-key"),
		}},
		{`INSERT INTO user_oauth_clients VALUES ('cfg1', ?, CURRENT_TIMESTAMP)`, []any{
			oldSchemeEncrypt(t, oldKey, `{"client_id":"cid","client_secret":"csecret"}`),
		}},
		{`INSERT INTO oauth_custom_providers VALUES ('acct1', ?, CURRENT_TIMESTAMP)`, []any{
			oldSchemeEncrypt(t, oldKey, `{"provider":"custom"}`),
		}},
	}
	for _, ins := range inserts {
		if _, err := db.Exec(ins.query, ins.args...); err != nil {
			t.Fatal(err)
		}
	}
	return salt, oldKey, preRenameKey
}

var migratedColumns = []struct{ table, column, want string }{
	{"accounts", "encrypted_password", "imap-password"},
	{"accounts", "encrypted_smtp_password", "smtp-password"},
	{"accounts", "encrypted_access_token", "access-token"},
	{"accounts", "encrypted_refresh_token", "refresh-token"},
	{"contact_sources", "encrypted_password", "carddav-password"},
	{"contact_sources", "encrypted_access_token", "cs-access"},
	{"contact_sources", "encrypted_refresh_token", "cs-refresh"},
	{"oauth_tokens", "encrypted_access_token", "ext-access"},
	{"oauth_tokens", "encrypted_refresh_token", "ext-refresh"},
	{"smime_certificates", "encrypted_private_key", "smime-private-key"},
	{"pgp_keys", "encrypted_private_key", "pgp-private-key"},
	{"extension_secrets", "encrypted_value", "extension-secret"},
	{"service_secrets", "encrypted_value", "deepl-api-key"},
	{"user_oauth_clients", "encrypted", `{"client_id":"cid","client_secret":"csecret"}`},
	{"oauth_custom_providers", "encrypted", `{"provider":"custom"}`},
}

func storedCiphertext(t *testing.T, db *sql.DB, table, column string) string {
	t.Helper()
	var value sql.NullString
	// Table and column come from the fixed test list above.
	if err := db.QueryRow("SELECT " + column + " FROM " + table).Scan(&value); err != nil {
		t.Fatalf("read %s.%s: %v", table, column, err)
	}
	return value.String
}

// TestOldSchemeCredentialsSurviveUpgrade is the critical migration test:
// a pre-fix install (guessable derived key, fallback ciphertexts in
// every consumer column) upgrades, and every value must still decrypt,
// must have been re-encrypted so the old derived keys no longer open
// it, and the legacy salt must be gone from the key file afterwards.
func TestOldSchemeCredentialsSurviveUpgrade(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	dataDir := t.TempDir()
	salt, oldKey, preRenameKey := writeOldInstall(t, db, dataDir)

	before := map[string]string{}
	for _, c := range migratedColumns {
		before[c.table+"."+c.column] = storedCiphertext(t, db, c.table, c.column)
	}

	store, err := NewStore(db, dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	// Force the fallback read path regardless of host keyring state.
	store.keyringEnabled = false

	password, err := store.GetPassword("acct1")
	if err != nil {
		t.Fatalf("GetPassword after upgrade: %v", err)
	}
	if password != "imap-password" {
		t.Errorf("GetPassword = %q, want %q", password, "imap-password")
	}
	smtpPassword, err := store.GetSMTPPassword("acct1")
	if err != nil {
		t.Fatalf("GetSMTPPassword after upgrade: %v", err)
	}
	if smtpPassword != "smtp-password" {
		t.Errorf("GetSMTPPassword = %q, want %q", smtpPassword, "smtp-password")
	}
	pgpKey, err := store.GetPGPPrivateKey("key1")
	if err != nil {
		t.Fatalf("GetPGPPrivateKey after upgrade: %v", err)
	}
	if string(pgpKey) != "pgp-private-key" {
		t.Errorf("GetPGPPrivateKey = %q, want %q", pgpKey, "pgp-private-key")
	}

	for _, c := range migratedColumns {
		after := storedCiphertext(t, db, c.table, c.column)
		if after == before[c.table+"."+c.column] {
			t.Errorf("%s.%s was not re-encrypted", c.table, c.column)
		}
		if _, err := tryDecryptWithKey(oldKey, after); err == nil {
			t.Errorf("%s.%s still decrypts with the old derived key", c.table, c.column)
		}
		if _, err := tryDecryptWithKey(preRenameKey, after); err == nil {
			t.Errorf("%s.%s still decrypts with the pre-rename derived key", c.table, c.column)
		}
		plaintext, err := store.encryptor.Decrypt(after)
		if err != nil {
			t.Errorf("%s.%s does not decrypt after upgrade: %v", c.table, c.column, err)
		} else if plaintext != c.want {
			t.Errorf("%s.%s = %q, want %q", c.table, c.column, plaintext, c.want)
		}
	}

	keyFile, err := os.ReadFile(filepath.Join(dataDir, "device.key"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(keyFile, salt) {
		t.Error("key file still contains the legacy salt after migration")
	}
	if bytes.Contains(keyFile, oldKey) {
		t.Error("key file still contains the old derived key after migration")
	}

	// A second start (random key loaded from disk) still decrypts.
	store2, err := NewStore(db, dataDir)
	if err != nil {
		t.Fatalf("second NewStore: %v", err)
	}
	store2.keyringEnabled = false
	password, err = store2.GetPassword("acct1")
	if err != nil {
		t.Fatalf("GetPassword on second start: %v", err)
	}
	if password != "imap-password" {
		t.Errorf("second start GetPassword = %q, want %q", password, "imap-password")
	}
}

// TestUndecryptableValueBlocksFinaliseButNotMigration: a value that no
// known key opens (corrupt, or written on another machine) must be left
// untouched, must not stop the other values migrating, and must keep
// the legacy salt in the key file so a later start can retry.
func TestUndecryptableValueBlocksFinaliseButNotMigration(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	dataDir := t.TempDir()
	salt, oldKey, _ := writeOldInstall(t, db, dataDir)

	strangerKey := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, strangerKey); err != nil {
		t.Fatal(err)
	}
	strangerCiphertext := oldSchemeEncrypt(t, strangerKey, "from-another-machine")
	if _, err := db.Exec(
		`UPDATE accounts SET encrypted_refresh_token = ? WHERE id = 'acct1'`,
		strangerCiphertext,
	); err != nil {
		t.Fatal(err)
	}

	store, err := NewStore(db, dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	store.keyringEnabled = false

	if got := storedCiphertext(t, db, "accounts", "encrypted_refresh_token"); got != strangerCiphertext {
		t.Error("undecryptable value was modified")
	}
	after := storedCiphertext(t, db, "accounts", "encrypted_password")
	if _, err := tryDecryptWithKey(oldKey, after); err == nil {
		t.Error("decryptable value was not re-encrypted")
	}
	password, err := store.GetPassword("acct1")
	if err != nil || password != "imap-password" {
		t.Errorf("GetPassword = %q, %v; want imap-password", password, err)
	}

	keyFile, err := os.ReadFile(filepath.Join(dataDir, "device.key"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(keyFile, salt) {
		t.Error("legacy salt dropped while an undecryptable value remains; retry would be impossible")
	}
}
