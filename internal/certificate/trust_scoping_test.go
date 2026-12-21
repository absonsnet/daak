package certificate

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestNormalizeHost(t *testing.T) {
	tests := []struct{ in, want string }{
		{"imap.example.com", "imap.example.com"},
		{"IMAP.Example.COM", "imap.example.com"},
		{"imap.example.com.", "imap.example.com"},
		{"  imap.example.com  ", "imap.example.com"},
		{"imap.example.com:993", "imap.example.com"},
		{"192.168.1.10", "192.168.1.10"},
		{"192.168.1.10:8443", "192.168.1.10"},
		{"[2001:0db8:0000:0000:0000:0000:0000:0001]", "2001:db8::1"},
		{"[2001:db8::1]:993", "2001:db8::1"},
		{"2001:db8::1", "2001:db8::1"},
		{"", ""},
		{"   ", ""},
	}
	for _, tt := range tests {
		if got := NormalizeHost(tt.in); got != tt.want {
			t.Errorf("NormalizeHost(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// A certificate accepted for host A must not be trusted for host B, in
// either the session map or the permanent store; accepting it for B as
// well is a separate acceptance.
func TestTrustScopedToHost(t *testing.T) {
	store := openTestStore(t)
	fp := "aabbccdd11223344aabbccdd11223344aabbccdd11223344aabbccdd11223344"
	info := &CertificateInfo{Fingerprint: fp, Subject: "s", Issuer: "i"}

	// Session acceptance for one host only.
	store.AcceptSession("imap.example.com", fp)
	if !store.IsTrusted("imap.example.com", fp) {
		t.Fatal("session-trusted cert not trusted for its own host")
	}
	if !store.IsTrusted("IMAP.example.com.", fp) {
		t.Fatal("host normalisation should match the same host")
	}
	if store.IsTrusted("smtp.example.com", fp) {
		t.Fatal("session acceptance leaked to a different host")
	}
	if store.IsTrusted("", fp) {
		t.Fatal("empty host must never be trusted")
	}

	// Permanent acceptance for one host only.
	if err := store.AcceptPermanently("dav.example.com", info); err != nil {
		t.Fatalf("AcceptPermanently: %v", err)
	}
	if !store.IsTrusted("dav.example.com", fp) {
		t.Fatal("permanently trusted cert not trusted for its own host")
	}
	if store.IsTrusted("other.example.com", fp) {
		t.Fatal("permanent acceptance leaked to a different host")
	}

	// The same certificate can be accepted separately for another host
	// without disturbing the first acceptance.
	if err := store.AcceptPermanently("other.example.com", info); err != nil {
		t.Fatalf("AcceptPermanently second host: %v", err)
	}
	if !store.IsTrusted("dav.example.com", fp) || !store.IsTrusted("other.example.com", fp) {
		t.Fatal("both host acceptances should hold")
	}

	certs, err := store.GetByHosts([]string{"DAV.example.com", "missing.example.com"})
	if err != nil {
		t.Fatalf("GetByHosts: %v", err)
	}
	if len(certs) != 1 || certs[0].Host != "dav.example.com" {
		t.Fatalf("GetByHosts = %+v, want one cert for dav.example.com", certs)
	}

	// Removing the certificate revokes it for every host and the session.
	if err := store.Remove(fp); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	for _, host := range []string{"imap.example.com", "dav.example.com", "other.example.com"} {
		if store.IsTrusted(host, fp) {
			t.Fatalf("cert still trusted for %s after Remove", host)
		}
	}
}

// Rows recorded before host scoping with no host must match nothing, so the
// user is asked once more instead of the acceptance applying everywhere.
func TestLegacyRowWithoutHostNotTrusted(t *testing.T) {
	store := openTestStore(t)
	fp := "0011223344556677001122334455667700112233445566770011223344556677"
	if _, err := store.db.Exec(
		`INSERT INTO trusted_certificates (id, fingerprint, host, subject, issuer) VALUES ('1', ?, '', 's', 'i')`, fp,
	); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	if store.IsTrusted("imap.example.com", fp) {
		t.Fatal("host-less legacy acceptance must not trust any host")
	}
	if err := store.AcceptPermanently("", &CertificateInfo{Fingerprint: fp}); err == nil {
		t.Fatal("AcceptPermanently with empty host should fail")
	}
	store.AcceptSession("", fp)
	if store.IsTrusted("imap.example.com", fp) {
		t.Fatal("session acceptance with empty host must record nothing")
	}
}

// The fixed-host config (IMAP/SMTP) honours the same scoping, and the
// structured error carries the presenting host for the dialog.
func TestBuildTLSConfigHostScoping(t *testing.T) {
	store := openTestStore(t)
	der := generateTestCert(t)
	store.AcceptSession("imap.example.com", Fingerprint(der))

	if err := BuildTLSConfig("imap.example.com", store).VerifyPeerCertificate([][]byte{der}, nil); err != nil {
		t.Fatalf("cert accepted for imap.example.com should pass there: %v", err)
	}
	err := BuildTLSConfig("evil.example.com", store).VerifyPeerCertificate([][]byte{der}, nil)
	if err == nil {
		t.Fatal("cert accepted for imap.example.com must not pass for evil.example.com")
	}
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("expected *Error, got %T: %v", err, err)
	}
	if ce.Info.Host != "evil.example.com" {
		t.Fatalf("error host = %q, want evil.example.com", ce.Info.Host)
	}
}

// --- DAV transport (ApplyDynamicTrust) against a real TLS server ---

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func makeTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1000),
		Subject:               pkix.Name{CommonName: "Daak Test CA"},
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
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{cert: cert, key: key, pool: pool}
}

// leaf returns a server certificate signed by the CA (or self-signed when
// ca is nil) valid for the given DNS names and IPs.
func (ca *testCA) leaf(t *testing.T, dnsNames []string, ips []net.IP) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "dav test server"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  ips,
	}
	parent, signer := tmpl, key
	if ca != nil {
		parent, signer = ca.cert, ca.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// startTLSServer serves "ok" over TLS on 127.0.0.1 with the given cert and
// returns the port.
func startTLSServer(t *testing.T, cert tls.Certificate) string {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func davClient(store *Store) *http.Client {
	tr := &http.Transport{}
	ApplyDynamicTrust(tr, store)
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

func get(t *testing.T, client *http.Client, url string) error {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Fatalf("body = %q, want ok", body)
	}
	return nil
}

// An IP-addressed DAV server must get a real name check: a CA-valid
// certificate for a different name or a different IP is rejected, and one
// with a matching IP SAN is accepted.
func TestDAVTransportIPLiteralVerification(t *testing.T) {
	ca := makeTestCA(t)
	origPool := systemCertPool
	systemCertPool = func() (*x509.CertPool, error) { return ca.pool, nil }
	t.Cleanup(func() { systemCertPool = origPool })

	store := openTestStore(t)
	client := davClient(store)

	// Matching IP SAN, CA-signed: passes.
	port := startTLSServer(t, ca.leaf(t, nil, []net.IP{net.ParseIP("127.0.0.1")}))
	if err := get(t, client, "https://127.0.0.1:"+port+"/"); err != nil {
		t.Fatalf("cert with matching IP SAN should pass: %v", err)
	}

	// CA-valid but for a different DNS name, no IP SAN: must fail (this is
	// the case the empty-SNI check used to wave through).
	port = startTLSServer(t, ca.leaf(t, []string{"other.example.com"}, nil))
	err := get(t, client, "https://127.0.0.1:"+port+"/")
	if err == nil {
		t.Fatal("CA-valid cert for a different name must not pass for an IP host")
	}
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("expected *Error, got %T: %v", err, err)
	}
	if ce.Info.Host != "127.0.0.1" {
		t.Fatalf("error host = %q, want 127.0.0.1", ce.Info.Host)
	}

	// CA-valid but for a different IP: must fail.
	port = startTLSServer(t, ca.leaf(t, nil, []net.IP{net.ParseIP("127.0.0.2")}))
	if err := get(t, client, "https://127.0.0.1:"+port+"/"); err == nil {
		t.Fatal("cert for a different IP must not pass")
	}
}

// Hostname DAV servers keep verifying as before, and a user-accepted
// (self-signed) certificate works for an IP host only when it was accepted
// for that IP.
func TestDAVTransportHostnameAndAcceptedCert(t *testing.T) {
	ca := makeTestCA(t)
	origPool := systemCertPool
	systemCertPool = func() (*x509.CertPool, error) { return ca.pool, nil }
	t.Cleanup(func() { systemCertPool = origPool })

	// Hostname path: dial is redirected to the test server, but the
	// transport still sees (and verifies against) the URL host name.
	store := openTestStore(t)
	port := startTLSServer(t, ca.leaf(t, []string{"dav.example.com"}, nil))
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, "127.0.0.1:"+port)
		},
	}
	ApplyDynamicTrust(tr, store)
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	if err := get(t, client, "https://dav.example.com:"+port+"/"); err != nil {
		t.Fatalf("CA-valid cert for the dialled host name should pass: %v", err)
	}
	if err := get(t, client, "https://wrong.example.com:"+port+"/"); err == nil {
		t.Fatal("cert for dav.example.com must not pass for wrong.example.com")
	}

	// Self-signed cert on an IP host: rejected until accepted for that IP;
	// acceptance for a different host does not help.
	var nilCA *testCA
	selfSigned := nilCA.leaf(t, nil, []net.IP{net.ParseIP("127.0.0.1")})
	port = startTLSServer(t, selfSigned)
	fp := Fingerprint(selfSigned.Certificate[0])

	ipClient := davClient(store)
	if err := get(t, ipClient, "https://127.0.0.1:"+port+"/"); err == nil {
		t.Fatal("unaccepted self-signed cert must not pass")
	}
	store.AcceptSession("dav.example.com", fp)
	if err := get(t, ipClient, "https://127.0.0.1:"+port+"/"); err == nil {
		t.Fatal("cert accepted for dav.example.com must not pass for 127.0.0.1")
	}
	store.AcceptSession("127.0.0.1", fp)
	if err := get(t, ipClient, "https://127.0.0.1:"+port+"/"); err != nil {
		t.Fatalf("cert accepted for 127.0.0.1 should pass there: %v", err)
	}
}
