package pgp

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"fmt"
	"mime/quotedprintable"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/absonsnet/daak/internal/credentials"
	"github.com/rs/zerolog"
	_ "modernc.org/sqlite"
)

// Regression tests for upstream aerion#360 ("GPG/PGP emails not
// decrypting"): the reporter's log showed a listed key whose private
// key lookup failed with "credential not found", so decryption failed
// with "no private keys found for account" and signing failed too.

func newDecryptTestStores(t *testing.T) (*Store, *credentials.Store) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// Same pgp_keys shape as migration 58 leaves the table.
	_, err = db.Exec(`CREATE TABLE pgp_keys (
		id TEXT PRIMARY KEY, account_id TEXT NOT NULL, email TEXT NOT NULL,
		emails TEXT NOT NULL DEFAULT '',
		key_id TEXT NOT NULL, fingerprint TEXT NOT NULL, user_id TEXT NOT NULL,
		algorithm TEXT NOT NULL, key_size INTEGER, created_at_key DATETIME,
		expires_at_key DATETIME, public_key_armored TEXT NOT NULL,
		encrypted_private_key TEXT, is_default INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		UNIQUE(account_id, fingerprint))`)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := credentials.NewStore(db, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(db, zerolog.Nop()), cred
}

// importKeyForTest mirrors app.ImportPGPKeyFromPath: SaveKey, then store
// the private key under the resulting key.ID.
func importKeyForTest(t *testing.T, store *Store, cred *credentials.Store, accountID string, entity *openpgp.Entity, withPrivate bool) *Key {
	t.Helper()
	key := ExtractKeyMetadata(entity)
	key.AccountID = accountID
	pub, err := ArmorPublicKey(entity)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveKey(key, pub); err != nil {
		t.Fatal(err)
	}
	if withPrivate {
		priv, err := ArmorPrivateKey(entity)
		if err != nil {
			t.Fatal(err)
		}
		if err := cred.SetPGPPrivateKey(key.ID, []byte(priv)); err != nil {
			t.Fatal(err)
		}
	}
	return key
}

func encryptArmoredForTest(t *testing.T, entity *openpgp.Entity, plaintext string) string {
	t.Helper()
	var buf bytes.Buffer
	w, err := openpgp.Encrypt(&buf, openpgp.EntityList{entity}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(plaintext)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	var arm bytes.Buffer
	aw, err := armor.Encode(&arm, "PGP MESSAGE", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := aw.Write(buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := aw.Close(); err != nil {
		t.Fatal(err)
	}
	return arm.String()
}

// wrapPGPMIME builds a multipart/encrypted message around the armored
// block, optionally transfer-encoding the encrypted part.
func wrapPGPMIME(t *testing.T, armored, cte string) []byte {
	t.Helper()
	body := armored
	cteHeader := ""
	switch cte {
	case "base64":
		encoded := base64.StdEncoding.EncodeToString([]byte(armored))
		var wrapped strings.Builder
		for len(encoded) > 76 {
			wrapped.WriteString(encoded[:76] + "\r\n")
			encoded = encoded[76:]
		}
		wrapped.WriteString(encoded)
		body = wrapped.String()
		cteHeader = "Content-Transfer-Encoding: base64\r\n"
	case "quoted-printable":
		var buf bytes.Buffer
		qw := quotedprintable.NewWriter(&buf)
		if _, err := qw.Write([]byte(armored)); err != nil {
			t.Fatal(err)
		}
		if err := qw.Close(); err != nil {
			t.Fatal(err)
		}
		body = buf.String()
		cteHeader = "Content-Transfer-Encoding: quoted-printable\r\n"
	}
	return []byte(fmt.Sprintf("From: sender@example.com\r\nTo: test@example.com\r\n"+
		"Content-Type: multipart/encrypted; protocol=\"application/pgp-encrypted\"; boundary=\"BB\"\r\n\r\n"+
		"--BB\r\nContent-Type: application/pgp-encrypted\r\n\r\nVersion: 1\r\n\r\n"+
		"--BB\r\nContent-Type: application/octet-stream\r\n%s\r\n%s\r\n--BB--\r\n", cteHeader, body))
}

const decryptTestInner = "Content-Type: text/plain\r\n\r\nhello secret world\r\n"

// Importing the public key first and the secret key afterwards (the
// natural remedy when mail will not decrypt) must leave a usable
// private key. Before the fix the second SaveKey kept the first row's
// ID while the caller stored the private key under a new ID, so the
// listed key had no credential and decryption failed.
func TestDecryptMessage_PublicThenSecretReimport(t *testing.T) {
	entity := generateTestKey(t)
	store, cred := newDecryptTestStores(t)

	first := importKeyForTest(t, store, cred, "acct1", entity, false)
	second := importKeyForTest(t, store, cred, "acct1", entity, true)

	if second.ID != first.ID {
		t.Errorf("re-import ID = %q, want existing row ID %q", second.ID, first.ID)
	}
	listed, err := store.ListKeys("acct1")
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 {
		t.Fatalf("listed %d keys, want 1", len(listed))
	}
	if _, err := cred.GetPGPPrivateKey(listed[0].ID); err != nil {
		t.Fatalf("private key for listed key not found: %v", err)
	}

	dec := NewDecryptor(store, cred, zerolog.Nop())
	raw := wrapPGPMIME(t, encryptArmoredForTest(t, entity, decryptTestInner), "")
	out, isEncrypted, err := dec.DecryptMessage("acct1", "test@example.com", raw)
	if err != nil {
		t.Fatalf("DecryptMessage: %v", err)
	}
	if !isEncrypted || string(out) != decryptTestInner {
		t.Errorf("isEncrypted=%v out=%q, want true and %q", isEncrypted, out, decryptTestInner)
	}
}

// With two keys for the same email address, a message encrypted to the
// key the identity lookup does not return must still decrypt by
// retrying with every account key.
func TestDecryptMessage_FallsBackToOtherAccountKey(t *testing.T) {
	entity := generateTestKey(t)
	other := generateTestKey(t)
	store, cred := newDecryptTestStores(t)

	// Import the unrelated key first so the identity lookup returns it;
	// the message is encrypted to the second key.
	importKeyForTest(t, store, cred, "acct1", other, true)
	importKeyForTest(t, store, cred, "acct1", entity, true)

	dec := NewDecryptor(store, cred, zerolog.Nop())
	raw := wrapPGPMIME(t, encryptArmoredForTest(t, entity, decryptTestInner), "")
	out, isEncrypted, err := dec.DecryptMessage("acct1", "test@example.com", raw)
	if err != nil {
		t.Fatalf("DecryptMessage: %v", err)
	}
	if !isEncrypted || string(out) != decryptTestInner {
		t.Errorf("isEncrypted=%v out=%q, want true and %q", isEncrypted, out, decryptTestInner)
	}
}

// Some clients base64- or quoted-printable-encode the encrypted part;
// the encoding must be undone before OpenPGP sees the bytes.
func TestDecryptMessage_TransferEncodedPart(t *testing.T) {
	entity := generateTestKey(t)
	store, cred := newDecryptTestStores(t)
	importKeyForTest(t, store, cred, "acct1", entity, true)

	dec := NewDecryptor(store, cred, zerolog.Nop())
	armored := encryptArmoredForTest(t, entity, decryptTestInner)
	for _, cte := range []string{"", "base64", "quoted-printable"} {
		out, isEncrypted, err := dec.DecryptMessage("acct1", "test@example.com", wrapPGPMIME(t, armored, cte))
		if err != nil {
			t.Errorf("CTE %q: DecryptMessage: %v", cte, err)
			continue
		}
		if !isEncrypted || string(out) != decryptTestInner {
			t.Errorf("CTE %q: isEncrypted=%v out=%q, want true and %q", cte, isEncrypted, out, decryptTestInner)
		}
	}
}
