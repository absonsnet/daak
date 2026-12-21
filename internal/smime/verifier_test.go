package smime

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"path/filepath"
	"testing"
	"time"

	"github.com/absonsnet/daak/internal/database"
	"github.com/rs/zerolog"
	"go.mozilla.org/pkcs7"
)

var testSerial int64 = 1000

func nextSerial() *big.Int {
	testSerial++
	return big.NewInt(testSerial)
}

func makeCA(t *testing.T, cn string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          nextSerial(),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

func makeLeaf(t *testing.T, cn, email string, parent *x509.Certificate, parentKey *ecdsa.PrivateKey, notBefore, notAfter time.Time) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:   nextSerial(),
		Subject:        pkix.Name{CommonName: cn},
		EmailAddresses: []string{email},
		NotBefore:      notBefore,
		NotAfter:       notAfter,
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

func makeSelfSigned(t *testing.T, cn, email string, notBefore, notAfter time.Time) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:   nextSerial(),
		Subject:        pkix.Name{CommonName: cn},
		EmailAddresses: []string{email},
		NotBefore:      notBefore,
		NotAfter:       notAfter,
		KeyUsage:       x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:    []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

// signContent builds a PKCS#7 signed-data object over content, embedding
// extraCerts before the signer cert in the structure where possible.
func signContent(t *testing.T, content []byte, signer *x509.Certificate, key crypto.Signer, extraCerts ...*x509.Certificate) *pkcs7.PKCS7 {
	t.Helper()
	sd, err := pkcs7.NewSignedData(content)
	if err != nil {
		t.Fatal(err)
	}
	sd.SetDigestAlgorithm(pkcs7.OIDDigestAlgorithmSHA256)
	for _, c := range extraCerts {
		sd.AddCertificate(c)
	}
	if err := sd.AddSigner(signer, key, pkcs7.SignerInfoConfig{}); err != nil {
		t.Fatal(err)
	}
	der, err := sd.Finish()
	if err != nil {
		t.Fatal(err)
	}
	p7, err := pkcs7.Parse(der)
	if err != nil {
		t.Fatal(err)
	}
	return p7
}

func newTestVerifier(roots *x509.CertPool) *Verifier {
	v := NewVerifier(nil, zerolog.Nop())
	v.roots = roots
	return v
}

func validWindow() (time.Time, time.Time) {
	return time.Now().Add(-time.Hour), time.Now().Add(24 * time.Hour)
}

// A leaf issued by an attacker-controlled CA (not self-signed, chain does
// not reach a system root) must not be reported as a trusted signature.
func TestVerify_UntrustedCAIsNotTrusted(t *testing.T) {
	ca, caKey := makeCA(t, "Attacker CA")
	nb, na := validWindow()
	leaf, leafKey := makeLeaf(t, "Victim", "victim@example.com", ca, caKey, nb, na)

	p7 := signContent(t, []byte("hello"), leaf, leafKey, ca)
	res := newTestVerifier(x509.NewCertPool()).verifyPKCS7(p7)
	if res.Status != StatusUnknownSigner {
		t.Fatalf("status = %q, want %q (err %q)", res.Status, StatusUnknownSigner, res.ErrorMessage)
	}
	if res.SignerEmail != "victim@example.com" {
		t.Fatalf("signer email = %q", res.SignerEmail)
	}
}

func TestVerify_SelfSignedIsNotTrusted(t *testing.T) {
	nb, na := validWindow()
	cert, key := makeSelfSigned(t, "Self", "self@example.com", nb, na)
	p7 := signContent(t, []byte("hello"), cert, key)
	res := newTestVerifier(x509.NewCertPool()).verifyPKCS7(p7)
	if res.Status != StatusSelfSigned {
		t.Fatalf("status = %q, want %q", res.Status, StatusSelfSigned)
	}
}

// A chain reaching an injected root is trusted.
func TestVerify_ChainToRootIsTrusted(t *testing.T) {
	ca, caKey := makeCA(t, "Test Root")
	nb, na := validWindow()
	leaf, leafKey := makeLeaf(t, "Alice", "alice@example.com", ca, caKey, nb, na)

	roots := x509.NewCertPool()
	roots.AddCert(ca)
	p7 := signContent(t, []byte("hello"), leaf, leafKey, ca)
	res := newTestVerifier(roots).verifyPKCS7(p7)
	if res.Status != StatusSigned {
		t.Fatalf("status = %q, want %q (err %q)", res.Status, StatusSigned, res.ErrorMessage)
	}
	if res.SignerEmail != "alice@example.com" {
		t.Fatalf("signer email = %q", res.SignerEmail)
	}
}

// An expired signer cert is flagged expired even when its chain would
// otherwise reach a trusted root.
func TestVerify_ExpiredCertFlagged(t *testing.T) {
	ca, caKey := makeCA(t, "Test Root")
	leaf, leafKey := makeLeaf(t, "Alice", "alice@example.com", ca, caKey,
		time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour))

	roots := x509.NewCertPool()
	roots.AddCert(ca)
	p7 := signContent(t, []byte("hello"), leaf, leafKey, ca)
	res := newTestVerifier(roots).verifyPKCS7(p7)
	if res.Status != StatusExpiredCert {
		t.Fatalf("status = %q, want %q (err %q)", res.Status, StatusExpiredCert, res.ErrorMessage)
	}
}

// Signer identity comes from the certificate that actually signed, even
// when another certificate carrying an email address is embedded first.
func TestVerify_IdentityIsActualSigner(t *testing.T) {
	nb, na := validWindow()
	decoy, _ := makeSelfSigned(t, "Decoy", "decoy@example.com", nb, na)
	signer, signerKey := makeSelfSigned(t, "Real Signer", "real@example.com", nb, na)

	p7 := signContent(t, []byte("hello"), signer, signerKey, decoy)
	// Guard the premise: the decoy really is embedded before the signer.
	if len(p7.Certificates) < 2 || len(p7.Certificates[0].EmailAddresses) == 0 ||
		p7.Certificates[0].EmailAddresses[0] != "decoy@example.com" {
		t.Skipf("embedded cert order differs: %+v", p7.Certificates)
	}
	res := newTestVerifier(x509.NewCertPool()).verifyPKCS7(p7)
	if res.SignerEmail != "real@example.com" || res.SignerName != "Real Signer" {
		t.Fatalf("identity = %q/%q, want real@example.com/Real Signer", res.SignerEmail, res.SignerName)
	}
	if res.Status != StatusSelfSigned {
		t.Fatalf("status = %q, want %q", res.Status, StatusSelfSigned)
	}
}

// Tampered content fails cryptographic verification.
func TestVerify_TamperedContentInvalid(t *testing.T) {
	nb, na := validWindow()
	cert, key := makeSelfSigned(t, "Self", "self@example.com", nb, na)
	p7 := signContent(t, []byte("hello"), cert, key)
	p7.Content = []byte("tampered")
	res := newTestVerifier(x509.NewCertPool()).verifyPKCS7(p7)
	if res.Status != StatusInvalid {
		t.Fatalf("status = %q, want %q", res.Status, StatusInvalid)
	}
}

// The cached sender cert is the actual signer's cert, keyed by the actual
// signer's email — never a decoy cert or a mismatched email. A signature
// that fails cryptographic verification caches nothing.
func TestVerify_CachesActualSignerCertOnly(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store := NewStore(db.DB, zerolog.Nop())
	v := NewVerifier(store, zerolog.Nop())
	v.roots = x509.NewCertPool()

	nb, na := validWindow()
	decoy, _ := makeSelfSigned(t, "Decoy", "decoy@example.com", nb, na)
	signer, signerKey := makeSelfSigned(t, "Real Signer", "real@example.com", nb, na)

	p7 := signContent(t, []byte("hello"), signer, signerKey, decoy)
	if res := v.verifyPKCS7(p7); res.Status != StatusSelfSigned {
		t.Fatalf("status = %q, want %q", res.Status, StatusSelfSigned)
	}

	cached, err := store.ListAllSenderCerts()
	if err != nil {
		t.Fatal(err)
	}
	if len(cached) != 1 {
		t.Fatalf("cached %d certs, want 1: %+v", len(cached), cached)
	}
	if cached[0].Email != "real@example.com" {
		t.Fatalf("cached under %q, want real@example.com", cached[0].Email)
	}
	pemStr, err := store.GetSenderCertPEM(cached[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	cachedCert, err := parseCertificateFromPEM(pemStr)
	if err != nil {
		t.Fatal(err)
	}
	if cachedCert.SerialNumber.Cmp(signer.SerialNumber) != 0 {
		t.Fatal("cached cert is not the actual signer cert")
	}

	// Invalid signature: nothing further is cached.
	p7bad := signContent(t, []byte("hello"), signer, signerKey)
	p7bad.Content = []byte("tampered")
	if res := v.verifyPKCS7(p7bad); res.Status != StatusInvalid {
		t.Fatalf("status = %q, want %q", res.Status, StatusInvalid)
	}
	cached, err = store.ListAllSenderCerts()
	if err != nil {
		t.Fatal(err)
	}
	if len(cached) != 1 {
		t.Fatalf("cached %d certs after invalid signature, want 1", len(cached))
	}
}
