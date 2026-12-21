package smime

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"path/filepath"
	"strings"
	"testing"

	"github.com/absonsnet/daak/internal/database"
	"github.com/rs/zerolog"
)

func newTrustTestStore(t *testing.T) *Store {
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

// makeRSALeaf issues an RSA leaf (the key type S/MIME encryption
// supports) from the given CA.
func makeRSALeaf(t *testing.T, cn, email string, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*x509.Certificate, *rsa.PrivateKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	nb, na := validWindow()
	tmpl := &x509.Certificate{
		SerialNumber:   nextSerial(),
		Subject:        pkix.Name{CommonName: cn},
		EmailAddresses: []string{email},
		NotBefore:      nb,
		NotAfter:       na,
		KeyUsage:       x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:    []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

// configureSenderCert gives account "acct" a usable RSA certificate
// for me@example.com: encryption requires the sender's own certificate
// (fail-closed send policy), so recipient-trust tests must set one up.
func configureSenderCert(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.db.Exec(
		`INSERT INTO accounts (id, name, email, imap_host, smtp_host, username)
		 VALUES ('acct', 'Me', 'me@example.com', 'imap', 'smtp', 'me')`,
	); err != nil {
		t.Fatal(err)
	}
	ca, caKey := makeCA(t, "Sender Root")
	leaf, _ := makeRSALeaf(t, "Me", "me@example.com", ca, caKey)
	cert := &Certificate{
		AccountID:    "acct",
		Email:        "me@example.com",
		Subject:      leaf.Subject.String(),
		Issuer:       leaf.Issuer.String(),
		SerialNumber: leaf.SerialNumber.String(),
		Fingerprint:  "sender-fp",
		NotBefore:    leaf.NotBefore,
		NotAfter:     leaf.NotAfter,
		IsDefault:    true,
	}
	if err := store.SaveCertificate(cert, certPEM(leaf)); err != nil {
		t.Fatal(err)
	}
}

func certPEM(cert *x509.Certificate) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))
}

func cachedTrust(t *testing.T, store *Store, email string) SenderCertTrust {
	t.Helper()
	certs, err := store.GetSenderCerts(email)
	if err != nil {
		t.Fatal(err)
	}
	if len(certs) != 1 {
		t.Fatalf("cached %d certs for %s, want 1", len(certs), email)
	}
	return certs[0].TrustState
}

// A self-signed signer is cached as untrusted, is never reported as a
// verified (signed) signature, and is excluded from the encryption
// lookup. Encrypting to that recipient fails closed with a clear error
// instead of encrypting to the unverified cert or sending plaintext.
func TestTrust_SelfSignedCachedUntrustedAndExcludedFromEncryption(t *testing.T) {
	store := newTrustTestStore(t)
	v := NewVerifier(store, zerolog.Nop())
	v.roots = x509.NewCertPool()

	nb, na := validWindow()
	cert, key := makeSelfSigned(t, "Self", "self@example.com", nb, na)
	res := v.verifyPKCS7(signContent(t, []byte("hello"), cert, key))
	if res.Status == StatusSigned {
		t.Fatal("self-signed signer reported as verified")
	}
	if res.Status != StatusSelfSigned {
		t.Fatalf("status = %q, want %q", res.Status, StatusSelfSigned)
	}
	if got := cachedTrust(t, store, "self@example.com"); got != TrustUntrusted {
		t.Fatalf("cached trust = %q, want %q", got, TrustUntrusted)
	}

	pems, err := store.GetSenderCertPEMs([]string{"self@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(pems) != 0 {
		t.Fatalf("encryption lookup returned untrusted cert: %v", pems)
	}

	enc := NewEncryptor(store, nil, zerolog.Nop())
	raw := []byte("From: me@example.com\r\nTo: self@example.com\r\nSubject: hi\r\n\r\nbody\r\n")
	if _, err := enc.EncryptMessage("acct", "me@example.com", []string{"self@example.com"}, raw); err == nil {
		t.Fatal("EncryptMessage succeeded with only an untrusted recipient cert")
	} else if !strings.Contains(err.Error(), "untrusted") {
		t.Fatalf("error does not explain the untrusted cert: %v", err)
	}
}

// A signer whose chain validates against the trust roots is cached as
// trusted and is usable for encryption.
func TestTrust_ChainValidatedTrustedAndUsable(t *testing.T) {
	store := newTrustTestStore(t)
	configureSenderCert(t, store)
	ca, caKey := makeCA(t, "Test Root")
	leaf, leafKey := makeRSALeaf(t, "Alice", "alice@example.com", ca, caKey)

	roots := x509.NewCertPool()
	roots.AddCert(ca)
	v := NewVerifier(store, zerolog.Nop())
	v.roots = roots

	res := v.verifyPKCS7(signContent(t, []byte("hello"), leaf, leafKey, ca))
	if res.Status != StatusSigned {
		t.Fatalf("status = %q, want %q (err %q)", res.Status, StatusSigned, res.ErrorMessage)
	}
	if got := cachedTrust(t, store, "alice@example.com"); got != TrustTrusted {
		t.Fatalf("cached trust = %q, want %q", got, TrustTrusted)
	}

	pems, err := store.GetSenderCertPEMs([]string{"alice@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if pems["alice@example.com"] == "" {
		t.Fatal("encryption lookup did not return the trusted cert")
	}

	enc := NewEncryptor(store, nil, zerolog.Nop())
	raw := []byte("From: me@example.com\r\nTo: alice@example.com\r\nSubject: hi\r\n\r\nbody\r\n")
	out, err := enc.EncryptMessage("acct", "me@example.com", []string{"alice@example.com"}, raw)
	if err != nil {
		t.Fatalf("EncryptMessage to trusted recipient: %v", err)
	}
	if !strings.Contains(string(out), "pkcs7-mime") {
		t.Fatal("encrypted output is not S/MIME enveloped data")
	}
}

// A legacy cached cert (trust unknown, as the migration leaves it) is
// excluded from encryption until a new signed message re-validates it:
// chain validation upgrades it to trusted, a failed chain marks it
// untrusted. It is never silently trusted.
func TestTrust_LegacyUnknownExcludedUntilRevalidated(t *testing.T) {
	store := newTrustTestStore(t)
	ca, caKey := makeCA(t, "Test Root")
	nb, na := validWindow()
	leaf, leafKey := makeLeaf(t, "Alice", "alice@example.com", ca, caKey, nb, na)

	// Simulate a pre-change cached cert: present, trust unknown.
	if err := store.CacheSenderCert("alice@example.com", certPEM(leaf), TrustUnknown); err != nil {
		t.Fatal(err)
	}
	if got := cachedTrust(t, store, "alice@example.com"); got != TrustUnknown {
		t.Fatalf("legacy trust = %q, want %q", got, TrustUnknown)
	}
	pems, err := store.GetSenderCertPEMs([]string{"alice@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(pems) != 0 {
		t.Fatal("encryption lookup returned a legacy cert of unknown trust")
	}

	// Re-validation against a root that does not issue the cert marks
	// it untrusted, and the status is never verified.
	v := NewVerifier(store, zerolog.Nop())
	v.roots = x509.NewCertPool()
	res := v.verifyPKCS7(signContent(t, []byte("hello"), leaf, leafKey, ca))
	if res.Status == StatusSigned {
		t.Fatal("untrusted-chain signer reported as verified")
	}
	if got := cachedTrust(t, store, "alice@example.com"); got != TrustUntrusted {
		t.Fatalf("trust after failed re-validation = %q, want %q", got, TrustUntrusted)
	}

	// A later message whose chain validates upgrades the same cert.
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	v.roots = roots
	res = v.verifyPKCS7(signContent(t, []byte("hello again"), leaf, leafKey, ca))
	if res.Status != StatusSigned {
		t.Fatalf("status = %q, want %q", res.Status, StatusSigned)
	}
	if got := cachedTrust(t, store, "alice@example.com"); got != TrustTrusted {
		t.Fatalf("trust after successful re-validation = %q, want %q", got, TrustTrusted)
	}
	pems, err = store.GetSenderCertPEMs([]string{"alice@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if pems["alice@example.com"] == "" {
		t.Fatal("encryption lookup did not return the re-validated cert")
	}
}

// Trust is monotonic for a given certificate: once chain-validated (or
// explicitly imported), a later message that omits intermediates so the
// chain cannot be re-checked does not revoke the recorded trust, even
// though that message itself is not reported as verified.
func TestTrust_TrustedCertNotDowngradedByUnverifiableMessage(t *testing.T) {
	store := newTrustTestStore(t)
	ca, caKey := makeCA(t, "Test Root")
	nb, na := validWindow()
	leaf, leafKey := makeLeaf(t, "Alice", "alice@example.com", ca, caKey, nb, na)

	roots := x509.NewCertPool()
	roots.AddCert(ca)
	v := NewVerifier(store, zerolog.Nop())
	v.roots = roots
	if res := v.verifyPKCS7(signContent(t, []byte("hello"), leaf, leafKey, ca)); res.Status != StatusSigned {
		t.Fatalf("status = %q, want %q", res.Status, StatusSigned)
	}

	v.roots = x509.NewCertPool()
	res := v.verifyPKCS7(signContent(t, []byte("hello"), leaf, leafKey))
	if res.Status == StatusSigned {
		t.Fatal("signer without a validating chain reported as verified")
	}
	if got := cachedTrust(t, store, "alice@example.com"); got != TrustTrusted {
		t.Fatalf("trust downgraded to %q, want %q", got, TrustTrusted)
	}
}

// A recipient certificate the user explicitly imports from a file is a
// deliberate trust decision: it is usable for encryption, and importing
// a cert previously cached as untrusted upgrades it.
func TestTrust_ExplicitImportIsTrusted(t *testing.T) {
	store := newTrustTestStore(t)
	nb, na := validWindow()
	cert, key := makeSelfSigned(t, "Self", "self@example.com", nb, na)

	v := NewVerifier(store, zerolog.Nop())
	v.roots = x509.NewCertPool()
	v.verifyPKCS7(signContent(t, []byte("hello"), cert, key))
	if got := cachedTrust(t, store, "self@example.com"); got != TrustUntrusted {
		t.Fatalf("trust = %q, want %q", got, TrustUntrusted)
	}

	if err := store.ImportSenderCertFromFile("self@example.com", []byte(certPEM(cert))); err != nil {
		t.Fatal(err)
	}
	if got := cachedTrust(t, store, "self@example.com"); got != TrustTrusted {
		t.Fatalf("trust after explicit import = %q, want %q", got, TrustTrusted)
	}
	pems, err := store.GetSenderCertPEMs([]string{"self@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if pems["self@example.com"] == "" {
		t.Fatal("encryption lookup did not return the explicitly imported cert")
	}
}

// A newer untrusted cert for an address must not shadow an older trusted
// cert for the same address in the encryption lookup.
func TestTrust_NewerUntrustedDoesNotShadowOlderTrusted(t *testing.T) {
	store := newTrustTestStore(t)
	ca, caKey := makeCA(t, "Test Root")
	nb, na := validWindow()
	leaf, leafKey := makeLeaf(t, "Alice", "alice@example.com", ca, caKey, nb, na)
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	v := NewVerifier(store, zerolog.Nop())
	v.roots = roots
	v.verifyPKCS7(signContent(t, []byte("hello"), leaf, leafKey, ca))

	// Attacker sends signed mail claiming the same address with a
	// self-signed cert, seen more recently.
	evil, evilKey := makeSelfSigned(t, "Alice", "alice@example.com", nb, na)
	v.roots = x509.NewCertPool()
	res := v.verifyPKCS7(signContent(t, []byte("trust me"), evil, evilKey))
	if res.Status == StatusSigned {
		t.Fatal("attacker self-signed signer reported as verified")
	}

	pems, err := store.GetSenderCertPEMs([]string{"alice@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseCertificateFromPEM(pems["alice@example.com"])
	if err != nil {
		t.Fatalf("encryption lookup returned no usable cert: %v", err)
	}
	if got.SerialNumber.Cmp(leaf.SerialNumber) != 0 {
		t.Fatal("encryption lookup returned the newer untrusted cert instead of the trusted one")
	}
}

// A trusted recipient certificate with a key type S/MIME encryption
// cannot use (ECDSA) fails with a clear error, never a panic and never
// a plaintext fallback.
func TestTrust_TrustedECDSARecipientFailsCleanly(t *testing.T) {
	store := newTrustTestStore(t)
	configureSenderCert(t, store)
	ca, caKey := makeCA(t, "Test Root")
	nb, na := validWindow()
	leaf, leafKey := makeLeaf(t, "Alice", "alice@example.com", ca, caKey, nb, na)
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	v := NewVerifier(store, zerolog.Nop())
	v.roots = roots
	if res := v.verifyPKCS7(signContent(t, []byte("hello"), leaf, leafKey, ca)); res.Status != StatusSigned {
		t.Fatalf("status = %q, want %q", res.Status, StatusSigned)
	}

	enc := NewEncryptor(store, nil, zerolog.Nop())
	raw := []byte("From: me@example.com\r\nTo: alice@example.com\r\nSubject: hi\r\n\r\nbody\r\n")
	if _, err := enc.EncryptMessage("acct", "me@example.com", []string{"alice@example.com"}, raw); err == nil {
		t.Fatal("EncryptMessage to ECDSA recipient succeeded, want a clean error")
	} else if !strings.Contains(err.Error(), "unsupported recipient certificate key type") {
		t.Fatalf("unexpected error: %v", err)
	}
}
