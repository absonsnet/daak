package certificate

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// systemCertPool loads the root pool used for CA verification. It is a
// variable so tests can substitute a pool holding a test CA.
var systemCertPool = x509.SystemCertPool

// BuildTLSConfig returns a tls.Config that verifies certificates for one
// fixed host against the system CA pool first, then the trusted
// certificate store (scoped to that host), and returns a structured
// *Error if the certificate is still untrusted. Used for IMAP and SMTP,
// where the host is known when the config is built. The host may be an IP
// literal: verification then checks the certificate's IP SANs.
func BuildTLSConfig(host string, store *Store) *tls.Config {
	return &tls.Config{
		// Go does not send an IP literal as SNI, but keeping it here lets
		// session resumption check the certificate against the IP.
		ServerName:         host,
		InsecureSkipVerify: true, // real verification happens in VerifyPeerCertificate
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return fmt.Errorf("no certificates presented")
			}
			chain := make([]*x509.Certificate, 0, len(rawCerts))
			for _, raw := range rawCerts {
				cert, err := x509.ParseCertificate(raw)
				if err != nil {
					if len(chain) == 0 {
						return fmt.Errorf("failed to parse certificate: %w", err)
					}
					continue
				}
				chain = append(chain, cert)
			}
			return verifyChain(store, chain, host)
		},
	}
}

// BuildTLSConfigDynamic is the host-agnostic variant of BuildTLSConfig: it
// verifies each connection against the server name negotiated for THAT
// connection (read from tls.ConnectionState in VerifyConnection), so a
// single *tls.Config can back a transport that talks to many hosts.
//
// Limitation: ConnectionState.ServerName is the SNI name, which Go leaves
// empty when the server is addressed by IP literal. With no name there is
// nothing to verify the certificate against and no host to scope stored
// trust to, so this config fails closed in that case rather than skipping
// the name check (an empty DNSName in x509 verification disables it,
// which would accept any CA-valid certificate for an IP-addressed
// server). Transports that may talk to IP-literal hosts must use
// ApplyDynamicTrust, which learns the dialled host and verifies against
// it, IP literals included. This config remains as the transport's
// TLSClientConfig for the proxied path, where the dial hook is not used
// and the SNI name is the target host name.
func BuildTLSConfigDynamic(store *Store) *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, // real verification happens in VerifyConnection
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return fmt.Errorf("no certificates presented")
			}
			if cs.ServerName == "" {
				info := ExtractCertInfo(cs.PeerCertificates[0].Raw,
					fmt.Errorf("cannot verify certificate without a server name"))
				return &Error{Info: info, Reason: info.ErrorReason}
			}
			return verifyChain(store, cs.PeerCertificates, cs.ServerName)
		},
	}
}

// ApplyDynamicTrust wires host-scoped certificate verification into an
// http.Transport that talks to many hosts (the shared CardDAV/CalDAV
// transport). It installs a DialTLSContext that captures the host being
// dialled -- an IP literal included -- and verifies the presented
// certificate against that exact host: system CAs first (checking DNS or
// IP SANs as appropriate), then certificates the user accepted for that
// host, else a structured *Error. BuildTLSConfigDynamic is also set as
// the TLSClientConfig for the proxied path, where net/http does not use
// the dial hook.
//
// Any DialContext already on the transport (timeouts, keep-alive) is kept
// and used for the underlying TCP connection.
func ApplyDynamicTrust(t *http.Transport, store *Store) {
	baseDial := t.DialContext
	if baseDial == nil {
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		baseDial = dialer.DialContext
	}
	t.TLSClientConfig = BuildTLSConfigDynamic(store)
	t.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			host = addr
		}
		rawConn, err := baseDial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		cfg := &tls.Config{
			// Go does not send an IP literal as SNI; for a DNS name this
			// is the SNI name. Either way the closure below verifies
			// against the dialled host, never against the SNI name, so
			// IP-literal servers get a real name check.
			ServerName:         host,
			InsecureSkipVerify: true, // real verification happens in VerifyConnection
			NextProtos:         []string{"h2", "http/1.1"},
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return fmt.Errorf("no certificates presented")
				}
				return verifyChain(store, cs.PeerCertificates, host)
			},
		}
		tlsConn := tls.Client(rawConn, cfg)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			rawConn.Close()
			return nil, err
		}
		return tlsConn, nil
	}
}

// verifyChain is the single trust decision shared by every config above:
// system CA verification for this host first, then a user acceptance
// scoped to this host, else a structured *Error carrying the host so the
// frontend can offer acceptance for exactly that host.
func verifyChain(store *Store, chain []*x509.Certificate, host string) error {
	leaf := chain[0]

	systemErr := verifyWithSystemCAs(chain, host)
	if systemErr == nil {
		return nil // System CAs trust this cert for this host
	}

	fingerprint := Fingerprint(leaf.Raw)
	if store != nil && store.IsTrusted(host, fingerprint) {
		return nil // The user accepted this cert for this host
	}

	info := ExtractCertInfo(leaf.Raw, systemErr)
	info.Host = host
	return &Error{Info: info, Reason: info.ErrorReason}
}

// verifyWithSystemCAs verifies a certificate chain against the system CA
// pool for the given host. The host may be an IP literal, in which case
// x509 checks the certificate's IP SANs. It must never be called with an
// empty host: an empty DNSName disables the name check entirely.
func verifyWithSystemCAs(chain []*x509.Certificate, host string) error {
	if host == "" {
		return fmt.Errorf("cannot verify certificate without a server name")
	}
	roots, err := systemCertPool()
	if err != nil {
		return fmt.Errorf("failed to load system cert pool: %w", err)
	}
	intermediates := x509.NewCertPool()
	for _, c := range chain[1:] {
		intermediates.AddCert(c)
	}
	_, err = chain[0].Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
		DNSName:       host,
	})
	return err
}

// Fingerprint returns the SHA-256 fingerprint of a DER-encoded certificate
func Fingerprint(derCert []byte) string {
	hash := sha256.Sum256(derCert)
	return hex.EncodeToString(hash[:])
}

// FormatFingerprint formats a hex fingerprint with colon separators for display
func FormatFingerprint(fp string) string {
	var parts []string
	for i := 0; i < len(fp); i += 2 {
		end := i + 2
		if end > len(fp) {
			end = len(fp)
		}
		parts = append(parts, strings.ToUpper(fp[i:end]))
	}
	return strings.Join(parts, ":")
}

// ExtractCertInfo parses a DER-encoded certificate into display-friendly info
func ExtractCertInfo(rawCert []byte, verifyErr error) *CertificateInfo {
	cert, err := x509.ParseCertificate(rawCert)
	if err != nil {
		return &CertificateInfo{
			Fingerprint: Fingerprint(rawCert),
			ErrorReason: "failed to parse certificate",
		}
	}

	info := &CertificateInfo{
		Subject:     formatDN(cert.Subject.CommonName, cert.Subject.Organization),
		Issuer:      formatDN(cert.Issuer.CommonName, cert.Issuer.Organization),
		Fingerprint: Fingerprint(rawCert),
		NotBefore:   cert.NotBefore.Format(time.RFC3339),
		NotAfter:    cert.NotAfter.Format(time.RFC3339),
		DNSNames:    certNames(cert),
		IsExpired:   time.Now().After(cert.NotAfter),
		ErrorReason: classifyError(verifyErr),
	}

	return info
}

// formatDN formats a distinguished name for display
func formatDN(cn string, org []string) string {
	if cn == "" && len(org) == 0 {
		return "(unknown)"
	}
	if cn != "" && len(org) > 0 {
		return fmt.Sprintf("%s (%s)", cn, org[0])
	}
	if cn != "" {
		return cn
	}
	return org[0]
}

// classifyError returns a human-readable reason for the verification failure
func classifyError(err error) string {
	if err == nil {
		return "unknown error"
	}

	errStr := err.Error()
	switch {
	case strings.Contains(errStr, "signed by unknown authority"):
		return "self-signed or unknown certificate authority"
	case strings.Contains(errStr, "certificate has expired"):
		return "certificate has expired"
	case strings.Contains(errStr, "not valid"):
		return "certificate is not yet valid"
	case strings.Contains(errStr, "doesn't contain any IP SANs") ||
		strings.Contains(errStr, "cannot validate certificate") ||
		strings.Contains(errStr, "certificate is valid for"):
		return "certificate name mismatch"
	default:
		return errStr
	}
}

// certNames lists the names a certificate is valid for: DNS SANs followed
// by IP SANs, so an IP-addressed server's certificate shows its addresses
// in the acceptance dialog too.
func certNames(cert *x509.Certificate) []string {
	names := make([]string, 0, len(cert.DNSNames)+len(cert.IPAddresses))
	names = append(names, cert.DNSNames...)
	for _, ip := range cert.IPAddresses {
		names = append(names, ip.String())
	}
	return names
}
