package smime

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"go.mozilla.org/pkcs7"
)

// Verifier handles S/MIME signature verification
type Verifier struct {
	store *Store
	log   zerolog.Logger
	roots *x509.CertPool // nil means system roots; tests inject their own
}

// NewVerifier creates a new S/MIME verifier
func NewVerifier(store *Store, log zerolog.Logger) *Verifier {
	return &Verifier{
		store: store,
		log:   log,
	}
}

// VerifyAndUnwrap detects S/MIME signed content, verifies the signature,
// caches the sender cert, and returns the verification result plus the
// unwrapped inner body (if any). If the message is not S/MIME signed or
// verification encounters a fatal parse error, it returns (nil, nil).
func (v *Verifier) VerifyAndUnwrap(raw []byte) (*SignatureResult, []byte) {
	// Parse the message to find Content-Type
	headerEnd := bytes.Index(raw, []byte("\r\n\r\n"))
	if headerEnd == -1 {
		headerEnd = bytes.Index(raw, []byte("\n\n"))
		if headerEnd == -1 {
			return nil, nil
		}
	}

	headers := raw[:headerEnd]
	ct := extractHeaderValue(headers, "Content-Type")
	if ct == "" {
		return nil, nil
	}

	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil {
		return nil, nil
	}

	// Handle multipart/signed with pkcs7-signature protocol
	if strings.EqualFold(mediaType, "multipart/signed") {
		protocol := params["protocol"]
		if !strings.EqualFold(protocol, "application/pkcs7-signature") &&
			!strings.EqualFold(protocol, "application/x-pkcs7-signature") {
			return nil, nil
		}
		return v.verifyMultipartSigned(raw, params)
	}

	// Handle application/pkcs7-mime (opaque signed)
	if strings.EqualFold(mediaType, "application/pkcs7-mime") ||
		strings.EqualFold(mediaType, "application/x-pkcs7-mime") {
		smimeType := params["smime-type"]
		if strings.EqualFold(smimeType, "signed-data") {
			return v.verifyOpaqueSigned(raw)
		}
	}

	return nil, nil
}

// verifyMultipartSigned handles clear-signed messages (multipart/signed)
func (v *Verifier) verifyMultipartSigned(raw []byte, params map[string]string) (*SignatureResult, []byte) {
	boundary := params["boundary"]
	if boundary == "" {
		return &SignatureResult{
			Status:       StatusInvalid,
			ErrorMessage: "missing boundary parameter",
		}, nil
	}

	// Find the body after headers
	headerEnd := bytes.Index(raw, []byte("\r\n\r\n"))
	bodyStart := headerEnd + 4
	if headerEnd == -1 {
		headerEnd = bytes.Index(raw, []byte("\n\n"))
		bodyStart = headerEnd + 2
	}
	if headerEnd == -1 {
		return &SignatureResult{
			Status:       StatusInvalid,
			ErrorMessage: "cannot find header/body boundary",
		}, nil
	}

	body := raw[bodyStart:]

	// RFC 2046 §5.1: Extract the raw bytes of the first body part.
	// For detached signature verification the signed content MUST be the
	// exact bytes between the opening boundary's trailing CRLF and the
	// CRLF that introduces the next boundary delimiter. We must NOT
	// re-parse the part headers because any re-serialization (e.g.
	// header reordering) would invalidate the signature.
	boundaryLine := []byte("--" + boundary)

	// Locate the opening boundary delimiter
	firstIdx := bytes.Index(body, boundaryLine)
	if firstIdx == -1 {
		return &SignatureResult{
			Status:       StatusInvalid,
			ErrorMessage: "cannot find opening boundary",
		}, nil
	}

	// Content starts right after the boundary line's CRLF
	contentStart := firstIdx + len(boundaryLine)
	if contentStart+2 <= len(body) && body[contentStart] == '\r' && body[contentStart+1] == '\n' {
		contentStart += 2
	} else if contentStart < len(body) && body[contentStart] == '\n' {
		contentStart++
	}

	// Find the next boundary delimiter. Per RFC 2046, the CRLF
	// preceding the delimiter line belongs to the boundary, not to the
	// encapsulated part.
	rest := body[contentStart:]
	delim := []byte("\r\n--" + boundary)
	endIdx := bytes.Index(rest, delim)
	if endIdx == -1 {
		// Try with bare LF
		delim = []byte("\n--" + boundary)
		endIdx = bytes.Index(rest, delim)
		if endIdx == -1 {
			return &SignatureResult{
				Status:       StatusInvalid,
				ErrorMessage: "cannot find closing boundary for signed part",
			}, nil
		}
	}

	signedContent := rest[:endIdx]

	// Extract the signature from the second part. We use
	// multipart.Reader here because the exact bytes of the signature
	// part are irrelevant — we only need the decoded PKCS#7 data.
	reader := multipart.NewReader(bytes.NewReader(body), boundary)

	// Skip the first part (NextPart consumes the previous part internally)
	if p, err := reader.NextPart(); err == nil {
		_, _ = io.Copy(io.Discard, p)
	}

	// Second part: the PKCS#7 detached signature
	sigPart, err := reader.NextPart()
	if err != nil {
		return &SignatureResult{
			Status:       StatusInvalid,
			ErrorMessage: fmt.Sprintf("failed to read signature part: %v", err),
		}, nil
	}
	sigBytes, err := io.ReadAll(sigPart)
	if err != nil {
		return &SignatureResult{
			Status:       StatusInvalid,
			ErrorMessage: fmt.Sprintf("failed to read signature bytes: %v", err),
		}, nil
	}

	// The signature part is typically base64-encoded per its
	// Content-Transfer-Encoding header.  Try parsing as raw DER first;
	// if that fails, base64-decode and retry.
	p7, err := pkcs7.Parse(sigBytes)
	if err != nil {
		// Strip whitespace/line breaks from base64 data
		cleaned := bytes.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, sigBytes)
		decoded, decErr := base64.StdEncoding.DecodeString(string(cleaned))
		if decErr != nil {
			return &SignatureResult{
				Status:       StatusInvalid,
				ErrorMessage: fmt.Sprintf("failed to parse PKCS#7 signature: %v", err),
			}, nil
		}
		p7, err = pkcs7.Parse(decoded)
		if err != nil {
			return &SignatureResult{
				Status:       StatusInvalid,
				ErrorMessage: fmt.Sprintf("failed to parse PKCS#7 signature after base64 decode: %v", err),
			}, nil
		}
	}

	// Attach the raw signed content for detached signature verification
	p7.Content = signedContent

	// Verify the signature
	result := v.verifyPKCS7(p7)

	return result, signedContent
}

// verifyOpaqueSigned handles opaque signed messages (application/pkcs7-mime)
func (v *Verifier) verifyOpaqueSigned(raw []byte) (*SignatureResult, []byte) {
	// Find body after headers
	headerEnd := bytes.Index(raw, []byte("\r\n\r\n"))
	bodyStart := headerEnd + 4
	if headerEnd == -1 {
		headerEnd = bytes.Index(raw, []byte("\n\n"))
		bodyStart = headerEnd + 2
	}
	if headerEnd == -1 {
		return &SignatureResult{
			Status:       StatusInvalid,
			ErrorMessage: "cannot find header/body boundary",
		}, nil
	}

	body := raw[bodyStart:]

	// Try parsing as DER first; if that fails, base64-decode and retry
	p7, err := pkcs7.Parse(body)
	if err != nil {
		cleaned := bytes.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, body)
		decoded, decErr := base64.StdEncoding.DecodeString(string(cleaned))
		if decErr != nil {
			return &SignatureResult{
				Status:       StatusInvalid,
				ErrorMessage: fmt.Sprintf("failed to parse PKCS#7 data: %v", err),
			}, nil
		}
		p7, err = pkcs7.Parse(decoded)
		if err != nil {
			return &SignatureResult{
				Status:       StatusInvalid,
				ErrorMessage: fmt.Sprintf("failed to parse PKCS#7 data after base64 decode: %v", err),
			}, nil
		}
	}

	result := v.verifyPKCS7(p7)

	// For opaque signed, the inner content is embedded in p7.Content
	return result, p7.Content
}

// verifyPKCS7 verifies a parsed PKCS#7 object and caches the signer cert.
//
// Two separate questions are answered:
//   - Is the signature cryptographically valid for the signer certificate
//     embedded in the message? (pkcs7.Verify — no trust implied.)
//   - Does that certificate chain to a system trust root? Only then is
//     the signature reported as trusted (StatusSigned). A valid signature
//     from a self-signed or otherwise untrusted certificate is reported
//     as such, never as verified.
func (v *Verifier) verifyPKCS7(p7 *pkcs7.PKCS7) *SignatureResult {
	signerCerts := resolveSignerCerts(p7)
	if len(signerCerts) == 0 {
		return &SignatureResult{
			Status:       StatusInvalid,
			ErrorMessage: "no signer certificate found",
		}
	}
	signerCert := signerCerts[0]
	signerEmail, signerName := signerIdentity(signerCert)

	// Cryptographic check only: pkcs7.Verify uses an empty trust store,
	// so it proves the signature matches the embedded signer cert and
	// says nothing about whether that cert should be trusted.
	if err := p7.Verify(); err != nil {
		// A signing time outside the cert validity window is reported by
		// pkcs7 as a verification error even though the signature itself
		// is sound. Let the expiry classification below describe it.
		if !strings.Contains(err.Error(), "outside of certificate validity") {
			return &SignatureResult{
				Status:       StatusInvalid,
				SignerEmail:  signerEmail,
				SignerName:   signerName,
				ErrorMessage: fmt.Sprintf("signature verification failed: %v", err),
			}
		}
	}

	// The signature is sound. Cache the actual signer certificate under
	// the actual signer identity, together with its trust state: the
	// certificate is trusted only if its own chain validates against
	// the trust roots. A self-signed or otherwise untrusted signer
	// cert is still collected (so it can be shown and later
	// re-validated), but recorded as untrusted and excluded from
	// encryption lookup. Caching also re-validates a previously
	// cached certificate of unknown or untrusted state.
	chainErr := v.verifySignerChains(p7, signerCerts)
	trust := TrustUntrusted
	if v.verifyCertChain(p7, signerCert) == nil {
		trust = TrustTrusted
	}
	v.cacheSenderCert(signerCert, signerEmail, trust)

	now := time.Now()
	for _, cert := range signerCerts {
		if now.After(cert.NotAfter) || now.Before(cert.NotBefore) {
			return &SignatureResult{
				Status:       StatusExpiredCert,
				SignerEmail:  signerEmail,
				SignerName:   signerName,
				ErrorMessage: "signer certificate has expired or is not yet valid",
			}
		}
	}

	if chainErr == nil {
		return &SignatureResult{
			Status:      StatusSigned,
			SignerEmail: signerEmail,
			SignerName:  signerName,
		}
	} else if isSelfSignedCert(signerCert) {
		return &SignatureResult{
			Status:       StatusSelfSigned,
			SignerEmail:  signerEmail,
			SignerName:   signerName,
			ErrorMessage: "self-signed certificate",
		}
	} else {
		return &SignatureResult{
			Status:       StatusUnknownSigner,
			SignerEmail:  signerEmail,
			SignerName:   signerName,
			ErrorMessage: fmt.Sprintf("signer certificate does not chain to a trusted root: %v", chainErr),
		}
	}
}

// resolveSignerCerts returns the embedded certificate for each signer in
// the PKCS#7 structure, matched by issuer and serial number — the same
// resolution pkcs7 itself uses to check the signature. Identity and
// trust decisions must be based on these certificates, not on whichever
// embedded certificate happens to carry an email address first.
func resolveSignerCerts(p7 *pkcs7.PKCS7) []*x509.Certificate {
	var certs []*x509.Certificate
	for _, signer := range p7.Signers {
		for _, cert := range p7.Certificates {
			if cert.SerialNumber.Cmp(signer.IssuerAndSerialNumber.SerialNumber) == 0 &&
				bytes.Equal(cert.RawIssuer, signer.IssuerAndSerialNumber.IssuerName.FullBytes) {
				certs = append(certs, cert)
				break
			}
		}
	}
	return certs
}

// signerIdentity extracts the email and common name from the signer cert.
func signerIdentity(cert *x509.Certificate) (email, name string) {
	if len(cert.EmailAddresses) > 0 {
		email = cert.EmailAddresses[0]
	}
	return email, cert.Subject.CommonName
}

// chainPools returns the trust roots and the intermediates embedded in
// the message, for chain validation.
func (v *Verifier) chainPools(p7 *pkcs7.PKCS7) (roots, intermediates *x509.CertPool) {
	roots = v.roots
	if roots == nil {
		var err error
		roots, err = x509.SystemCertPool()
		if err != nil {
			// Fail closed: with no roots available nothing is trusted.
			v.log.Warn().Err(err).Msg("Failed to load system certificate pool; treating S/MIME signer as untrusted")
			roots = x509.NewCertPool()
		}
	}

	intermediates = x509.NewCertPool()
	for _, cert := range p7.Certificates {
		intermediates.AddCert(cert)
	}
	return roots, intermediates
}

// verifyCertChain checks that one certificate chains to a trust root,
// using the other embedded certificates as intermediates.
func (v *Verifier) verifyCertChain(p7 *pkcs7.PKCS7, cert *x509.Certificate) error {
	roots, intermediates := v.chainPools(p7)
	_, err := cert.Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection},
	})
	return err
}

// verifySignerChains checks that every signer certificate chains to a
// trust root, using the other embedded certificates as intermediates.
func (v *Verifier) verifySignerChains(p7 *pkcs7.PKCS7, signerCerts []*x509.Certificate) error {
	roots, intermediates := v.chainPools(p7)
	for _, cert := range signerCerts {
		if _, err := cert.Verify(x509.VerifyOptions{
			Roots:         roots,
			Intermediates: intermediates,
			KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection},
		}); err != nil {
			return err
		}
	}
	return nil
}

// isSelfSignedCert reports whether the certificate is genuinely
// self-signed (issuer equals subject and the signature checks out
// against its own key), as opposed to merely claiming to be.
func isSelfSignedCert(cert *x509.Certificate) bool {
	// CheckSignatureFrom would also demand CA basic constraints, which
	// self-signed end-entity S/MIME certs often lack; check the
	// signature directly instead.
	return bytes.Equal(cert.RawIssuer, cert.RawSubject) &&
		cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) == nil
}

// cacheSenderCert stores the signer's certificate for future reference,
// keyed by the signer's own email address, with its trust state.
func (v *Verifier) cacheSenderCert(cert *x509.Certificate, email string, trust SenderCertTrust) {
	if v.store == nil || email == "" || cert == nil {
		return
	}

	certPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: cert.Raw,
	})

	if err := v.store.CacheSenderCert(email, string(certPEM), trust); err != nil {
		v.log.Warn().Err(err).Str("email", email).Msg("Failed to cache sender certificate")
	}
}

// extractHeaderValue extracts a header value from raw headers (case-insensitive)
func extractHeaderValue(headers []byte, name string) string {
	lines := strings.Split(string(headers), "\n")
	lowerName := strings.ToLower(name)

	for i, line := range lines {
		line = strings.TrimRight(line, "\r")
		colonIdx := strings.Index(line, ":")
		if colonIdx == -1 {
			continue
		}

		headerName := strings.ToLower(strings.TrimSpace(line[:colonIdx]))
		if headerName != lowerName {
			continue
		}

		value := strings.TrimSpace(line[colonIdx+1:])

		// Handle multi-line headers (continuation lines start with whitespace)
		for j := i + 1; j < len(lines); j++ {
			nextLine := strings.TrimRight(lines[j], "\r")
			if len(nextLine) == 0 {
				break
			}
			if nextLine[0] == ' ' || nextLine[0] == '\t' {
				value += " " + strings.TrimSpace(nextLine)
			} else {
				break
			}
		}

		return value
	}
	return ""
}

// IsSMIMEEncrypted checks if a Content-Type header indicates S/MIME encrypted content
func IsSMIMEEncrypted(contentType string) bool {
	if contentType == "" {
		return false
	}

	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}

	if strings.EqualFold(mediaType, "application/pkcs7-mime") ||
		strings.EqualFold(mediaType, "application/x-pkcs7-mime") {
		smimeType := params["smime-type"]
		return strings.EqualFold(smimeType, "enveloped-data")
	}

	return false
}

// IsSMIMESigned checks if a Content-Type header indicates S/MIME signed content
func IsSMIMESigned(contentType string) bool {
	if contentType == "" {
		return false
	}

	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}

	// multipart/signed with pkcs7 protocol
	if strings.EqualFold(mediaType, "multipart/signed") {
		protocol := params["protocol"]
		return strings.EqualFold(protocol, "application/pkcs7-signature") ||
			strings.EqualFold(protocol, "application/x-pkcs7-signature")
	}

	// application/pkcs7-mime with signed-data type
	if strings.EqualFold(mediaType, "application/pkcs7-mime") ||
		strings.EqualFold(mediaType, "application/x-pkcs7-mime") {
		smimeType := params["smime-type"]
		return strings.EqualFold(smimeType, "signed-data")
	}

	return false
}
