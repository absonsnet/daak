package pgp

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/absonsnet/daak/internal/database"
	"github.com/rs/zerolog"
)

func mismatchTestStore(t *testing.T) *Store {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return NewStore(db.DB, zerolog.Nop())
}

func mismatchTestEntity(t *testing.T, email string) *openpgp.Entity {
	t.Helper()
	entity, err := openpgp.NewEntity("Test User", "", email, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, ident := range entity.Identities {
		if ident.SelfSignature != nil {
			ident.SelfSignature.KeyLifetimeSecs = nil
		}
	}
	return entity
}

// signedMessageFrom builds a PGP/MIME multipart/signed message whose
// From header is fromEmail, signed by entity (whose key may carry a
// different address).
func signedMessageFrom(t *testing.T, entity *openpgp.Entity, fromEmail string) []byte {
	t.Helper()
	inner := "Content-Type: text/plain; charset=utf-8\r\n\r\nhello\r\n"
	var sigBuf bytes.Buffer
	armorWriter, err := armor.Encode(&sigBuf, "PGP SIGNATURE", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := openpgp.DetachSignText(armorWriter, entity, strings.NewReader(inner), nil); err != nil {
		t.Fatal(err)
	}
	if err := armorWriter.Close(); err != nil {
		t.Fatal(err)
	}
	boundary := "----=_pgp_mismatch_test"
	var msg bytes.Buffer
	msg.WriteString("From: Sender <" + fromEmail + ">\r\n")
	msg.WriteString("To: rcpt@x.test\r\nSubject: hi\r\nMIME-Version: 1.0\r\n")
	msg.WriteString("Content-Type: multipart/signed;\r\n\tprotocol=\"application/pgp-signature\";\r\n\tboundary=\"" + boundary + "\"\r\n\r\n")
	msg.WriteString("--" + boundary + "\r\n")
	msg.WriteString(inner)
	msg.WriteString("\r\n--" + boundary + "\r\n")
	msg.WriteString("Content-Type: application/pgp-signature; name=\"signature.asc\"\r\n\r\n")
	msg.Write(sigBuf.Bytes())
	msg.WriteString("\r\n--" + boundary + "--\r\n")
	return msg.Bytes()
}

// configureSenderKey gives account "acc" a usable key for me@x.test:
// encryption requires the sender's own key (fail-closed send policy),
// so recipient-trust tests must configure one.
func configureSenderKey(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.db.Exec(
		`INSERT INTO accounts (id, name, email, imap_host, smtp_host, username)
		 VALUES ('acc', 'Me', 'me@x.test', 'imap', 'smtp', 'me')`,
	); err != nil {
		t.Fatal(err)
	}
	entity := mismatchTestEntity(t, "me@x.test")
	key := ExtractKeyMetadata(entity)
	key.AccountID = "acc"
	key.IsDefault = true
	pub, err := ArmorPublicKey(entity)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveKey(key, pub); err != nil {
		t.Fatal(err)
	}
}

func cacheEntity(t *testing.T, store *Store, filedUnder string, entity *openpgp.Entity) string {
	t.Helper()
	armored, err := ArmorPublicKey(entity)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CacheSenderKey(filedUnder, armored, "manual"); err != nil {
		t.Fatal(err)
	}
	return KeyFingerprint(entity)
}

// A valid signature by a key that does not carry the From address must
// never report as a clean verified ("signed") signature. Explicitly
// trusting that key for the From address yields a distinct trusted
// mismatch status, still not "signed", and revoking restores the
// warning.
func TestVerify_SignerMismatchNeverSigned(t *testing.T) {
	store := mismatchTestStore(t)
	entity := mismatchTestEntity(t, "alice@x.test")
	fp := cacheEntity(t, store, "alice@x.test", entity)
	verifier := NewVerifier(store, zerolog.Nop())
	raw := signedMessageFrom(t, entity, "bob@x.test")

	result, _ := verifier.VerifyAndUnwrap(raw)
	if result == nil {
		t.Fatal("no verification result")
	}
	if result.Status != StatusAddressMismatch {
		t.Fatalf("status = %q, want %q (never %q)", result.Status, StatusAddressMismatch, StatusSigned)
	}
	if result.SignerEmail != "alice@x.test" || result.FromEmail != "bob@x.test" {
		t.Errorf("signer/from = %q/%q, want alice@x.test/bob@x.test", result.SignerEmail, result.FromEmail)
	}
	if result.SignerFingerprint != fp {
		t.Errorf("fingerprint = %q, want %q", result.SignerFingerprint, fp)
	}

	// Trust scoped to a different address must not help bob.
	if err := store.TrustKeyForAddress("carol@x.test", fp); err != nil {
		t.Fatal(err)
	}
	result, _ = verifier.VerifyAndUnwrap(raw)
	if result.Status != StatusAddressMismatch {
		t.Fatalf("after trusting for carol, status = %q, want %q", result.Status, StatusAddressMismatch)
	}

	// Trust for bob: distinct status, still never clean "signed".
	if err := store.TrustKeyForAddress("Bob@X.test", fp); err != nil {
		t.Fatal(err)
	}
	result, _ = verifier.VerifyAndUnwrap(raw)
	if result.Status != StatusSignedTrustedMismatch {
		t.Fatalf("after trusting for bob, status = %q, want %q", result.Status, StatusSignedTrustedMismatch)
	}

	// Revoking brings the warning back.
	if err := store.UntrustKeyForAddress("bob@x.test", fp); err != nil {
		t.Fatal(err)
	}
	result, _ = verifier.VerifyAndUnwrap(raw)
	if result.Status != StatusAddressMismatch {
		t.Fatalf("after revoke, status = %q, want %q", result.Status, StatusAddressMismatch)
	}
}

// A key carrying the From address (any of its user IDs, any case)
// still verifies as plain "signed" with no trust decision needed.
func TestVerify_MatchedSignerStillSigned(t *testing.T) {
	store := mismatchTestStore(t)
	entity := mismatchTestEntity(t, "alice@x.test")
	cacheEntity(t, store, "alice@x.test", entity)
	verifier := NewVerifier(store, zerolog.Nop())

	result, _ := verifier.VerifyAndUnwrap(signedMessageFrom(t, entity, "Alice@X.test"))
	if result == nil || result.Status != StatusSigned {
		t.Fatalf("matched signer status = %+v, want %q", result, StatusSigned)
	}
}

// With no From to compare against (inner content of an encrypted
// message verified without a sender), a valid signature must not be
// reported as clean verified either.
func TestVerify_UnknownSenderNeverSigned(t *testing.T) {
	store := mismatchTestStore(t)
	entity := mismatchTestEntity(t, "alice@x.test")
	cacheEntity(t, store, "alice@x.test", entity)
	verifier := NewVerifier(store, zerolog.Nop())

	raw := signedMessageFrom(t, entity, "alice@x.test")
	// Strip the From header, as decrypted inner content has none.
	raw = bytes.Replace(raw, []byte("From: Sender <alice@x.test>\r\n"), nil, 1)
	result, _ := verifier.VerifyAndUnwrap(raw)
	if result == nil || result.Status == StatusSigned {
		t.Fatalf("unknown-sender status = %+v, must not be %q", result, StatusSigned)
	}
	// Supplying the sender explicitly restores the clean result.
	result, _ = verifier.VerifyAndUnwrapForSender(raw, "alice@x.test")
	if result == nil || result.Status != StatusSigned {
		t.Fatalf("explicit-sender status = %+v, want %q", result, StatusSigned)
	}
}

// Encryption to a recipient whose cached key carries a different
// address fails closed until the user trusts that key for the
// recipient; trust for one address does not cover another.
func TestEncrypt_MismatchedRecipientKeyNeedsTrust(t *testing.T) {
	store := mismatchTestStore(t)
	configureSenderKey(t, store)
	entity := mismatchTestEntity(t, "alice@x.test")
	fp := cacheEntity(t, store, "bob@x.test", entity)
	// The same key also filed under carol: trusting it for bob must
	// not silently make it usable for carol.
	cacheEntity(t, store, "carol@x.test", entity)

	enc := NewEncryptor(store, nil, zerolog.Nop())
	raw := []byte("From: me@x.test\r\nTo: bob@x.test\r\nSubject: hi\r\nContent-Type: text/plain\r\n\r\nhello\r\n")

	statuses, err := store.RecipientKeyStatuses([]string{"bob@x.test", "carol@x.test", "dave@x.test"})
	if err != nil {
		t.Fatal(err)
	}
	if statuses[0].Status != RecipientKeyAddressMismatch || statuses[0].Fingerprint != fp {
		t.Errorf("bob status = %+v, want address_mismatch with fingerprint", statuses[0])
	}
	if len(statuses[0].KeyEmails) != 1 || statuses[0].KeyEmails[0] != "alice@x.test" {
		t.Errorf("bob key emails = %v, want [alice@x.test]", statuses[0].KeyEmails)
	}
	if statuses[2].Status != RecipientKeyMissing {
		t.Errorf("dave status = %+v, want missing", statuses[2])
	}

	if _, err := enc.EncryptMessage("acc", "me@x.test", []string{"bob@x.test"}, raw); err == nil {
		t.Fatal("encryption to untrusted mismatched key succeeded")
	} else if !strings.Contains(err.Error(), "not trusted") {
		t.Errorf("error = %v, want it to say the key is not trusted for the recipient", err)
	}

	armoreds, err := store.GetSenderKeyArmoreds([]string{"bob@x.test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := armoreds["bob@x.test"]; ok {
		t.Error("untrusted mismatched key returned as usable for encryption")
	}

	if err := store.TrustKeyForAddress("bob@x.test", fp); err != nil {
		t.Fatal(err)
	}
	if _, err := enc.EncryptMessage("acc", "me@x.test", []string{"bob@x.test"}, raw); err != nil {
		t.Fatalf("encryption after trusting for bob: %v", err)
	}
	if _, err := enc.EncryptMessage("acc", "me@x.test", []string{"carol@x.test"}, raw); err == nil {
		t.Fatal("trust for bob silently covered carol")
	}

	statuses, err = store.RecipientKeyStatuses([]string{"bob@x.test"})
	if err != nil {
		t.Fatal(err)
	}
	if statuses[0].Status != RecipientKeyTrustedMismatch || !statuses[0].Trusted {
		t.Errorf("bob status after trust = %+v, want trusted_mismatch", statuses[0])
	}
}

// A recipient key that carries the recipient address is usable with
// no trust decision.
func TestEncrypt_MatchedRecipientKeyUsable(t *testing.T) {
	store := mismatchTestStore(t)
	configureSenderKey(t, store)
	entity := mismatchTestEntity(t, "alice@x.test")
	cacheEntity(t, store, "alice@x.test", entity)

	statuses, err := store.RecipientKeyStatuses([]string{"Alice@x.test"})
	if err != nil {
		t.Fatal(err)
	}
	if statuses[0].Status != RecipientKeyOK {
		t.Fatalf("status = %+v, want ok", statuses[0])
	}
	enc := NewEncryptor(store, nil, zerolog.Nop())
	raw := []byte("From: me@x.test\r\nTo: alice@x.test\r\nSubject: hi\r\nContent-Type: text/plain\r\n\r\nhello\r\n")
	if _, err := enc.EncryptMessage("acc", "me@x.test", []string{"alice@x.test"}, raw); err != nil {
		t.Fatalf("encryption to matched key: %v", err)
	}
}

// Trust decisions persist per (address, fingerprint), are
// case-insensitive for the address, reject empty values, and are
// removed when the cached key row they belong to is deleted.
func TestAddressTrustScoping(t *testing.T) {
	store := mismatchTestStore(t)
	entity := mismatchTestEntity(t, "alice@x.test")
	fp := cacheEntity(t, store, "bob@x.test", entity)

	if store.IsKeyTrustedForAddress("bob@x.test", fp) {
		t.Fatal("trusted by default")
	}
	if err := store.TrustKeyForAddress("", fp); err == nil {
		t.Error("empty address accepted")
	}
	if err := store.TrustKeyForAddress("bob@x.test", ""); err == nil {
		t.Error("empty fingerprint accepted")
	}
	if store.IsKeyTrustedForAddress("", fp) || store.IsKeyTrustedForAddress("bob@x.test", "") {
		t.Error("empty address/fingerprint reported trusted")
	}

	if err := store.TrustKeyForAddress("BOB@x.test", strings.ToLower(fp)); err != nil {
		t.Fatal(err)
	}
	if !store.IsKeyTrustedForAddress("bob@x.test", fp) {
		t.Error("trust not found for the address it was given to")
	}
	if store.IsKeyTrustedForAddress("carol@x.test", fp) {
		t.Error("trust leaked to another address")
	}
	if store.IsKeyTrustedForAddress("bob@x.test", "DEADBEEF") {
		t.Error("trust leaked to another fingerprint")
	}

	// The sender-key listing exposes the key's own addresses and the
	// trust state for the address it is filed under, so settings can
	// show and revoke it.
	keys, err := store.ListAllSenderKeys()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || len(keys[0].Emails) != 1 || keys[0].Emails[0] != "alice@x.test" {
		t.Fatalf("listed keys = %+v, want key emails [alice@x.test]", keys)
	}
	if !keys[0].AddressMismatch || !keys[0].TrustedForAddress {
		t.Errorf("listed key mismatch/trusted = %v/%v, want true/true", keys[0].AddressMismatch, keys[0].TrustedForAddress)
	}

	// Deleting the cached key revokes its trust: re-adding the same
	// key later must not silently regain it.
	if err := store.DeleteSenderKey(keys[0].ID); err != nil {
		t.Fatal(err)
	}
	if store.IsKeyTrustedForAddress("bob@x.test", fp) {
		t.Error("trust survived deletion of the cached key")
	}
}
