package certificate

import "fmt"

// CertificateInfo holds display-friendly certificate details
type CertificateInfo struct {
	// Host is the server host that presented the certificate (or, for a
	// stored acceptance, the host it was accepted for). Trust is scoped to
	// this host; the frontend passes it back when the user accepts.
	Host        string   `json:"host,omitempty"`
	Subject     string   `json:"subject"`
	Issuer      string   `json:"issuer"`
	Fingerprint string   `json:"fingerprint"`
	NotBefore   string   `json:"notBefore"`
	NotAfter    string   `json:"notAfter"`
	DNSNames    []string `json:"dnsNames"`
	IsExpired   bool     `json:"isExpired"`
	ErrorReason string   `json:"errorReason"`
}

// Error is returned when a TLS certificate cannot be verified
type Error struct {
	Info   *CertificateInfo
	Reason string
}

func (e *Error) Error() string {
	return fmt.Sprintf("untrusted certificate: %s (fingerprint: %s)", e.Reason, e.Info.Fingerprint)
}
