package smime

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/absonsnet/daak/internal/credentials"
	"github.com/rs/zerolog"
)

// Encryptor handles S/MIME message encryption
type Encryptor struct {
	store     *Store
	credStore *credentials.Store
	log       zerolog.Logger
}

// NewEncryptor creates a new S/MIME encryptor
func NewEncryptor(store *Store, credStore *credentials.Store, log zerolog.Logger) *Encryptor {
	return &Encryptor{
		store:     store,
		credStore: credStore,
		log:       log,
	}
}

// EncryptBytes encrypts raw data using the sender's own S/MIME certificate (encrypt-to-self).
// Used for encrypting draft body data at rest.
// fromEmail selects the certificate matching the sender identity; falls back to the account default.
func (enc *Encryptor) EncryptBytes(accountID, fromEmail string, data []byte) ([]byte, error) {
	// Sender's own certificate (identity-specific, then default);
	// it must be inside its validity window or encryption fails
	// closed instead of encrypting to an expired certificate.
	_, certPEM, err := enc.store.senderCertificate(accountID, fromEmail)
	if err != nil {
		return nil, err
	}

	senderCert, err := parseCertificateFromPEM(certPEM)
	if err != nil {
		return nil, fmt.Errorf("failed to parse sender certificate: %w", err)
	}

	// Local draft blob: authenticated cipher, read only by Daak
	encrypted, err := encryptCMS(data, []*x509.Certificate{senderCert}, localDraftCipher)
	if err != nil {
		return nil, fmt.Errorf("failed to encrypt data: %w", err)
	}

	return encrypted, nil
}

// EncryptMessageToSelf encrypts an RFC 822 message using only the sender's own certificate.
// Used for encrypting draft messages before syncing to IMAP.
// fromEmail selects the certificate matching the sender identity; falls back to the account default.
func (enc *Encryptor) EncryptMessageToSelf(accountID, fromEmail string, rawMsg []byte) ([]byte, error) {
	// Sender's own certificate (identity-specific, then default);
	// it must be inside its validity window or encryption fails
	// closed instead of encrypting to an expired certificate.
	_, certPEM, err := enc.store.senderCertificate(accountID, fromEmail)
	if err != nil {
		return nil, err
	}

	senderCert, err := parseCertificateFromPEM(certPEM)
	if err != nil {
		return nil, fmt.Errorf("failed to parse sender certificate: %w", err)
	}

	// Split the raw message into headers and body
	headerEnd := bytes.Index(rawMsg, []byte("\r\n\r\n"))
	bodyStart := headerEnd + 4
	if headerEnd == -1 {
		headerEnd = bytes.Index(rawMsg, []byte("\n\n"))
		bodyStart = headerEnd + 2
	}
	if headerEnd == -1 {
		return nil, fmt.Errorf("failed to find header/body boundary")
	}

	originalHeaders := rawMsg[:headerEnd]
	messageBody := rawMsg[bodyStart:]

	// Build the inner content to encrypt (Content-Type + body)
	originalContentType := extractHeader(originalHeaders, "Content-Type")
	if originalContentType == "" {
		originalContentType = "text/plain; charset=utf-8"
	}
	originalCTE := extractHeader(originalHeaders, "Content-Transfer-Encoding")

	var innerContent bytes.Buffer
	innerContent.WriteString("Content-Type: " + originalContentType + "\r\n")
	if originalCTE != "" {
		innerContent.WriteString("Content-Transfer-Encoding: " + originalCTE + "\r\n")
	}
	innerContent.WriteString("\r\n")
	innerContent.Write(messageBody)

	// Encrypt to self only; interoperable cipher since the draft lives on IMAP
	encrypted, err := encryptCMS(innerContent.Bytes(), []*x509.Certificate{senderCert}, mailCipher)
	if err != nil {
		return nil, fmt.Errorf("failed to encrypt message: %w", err)
	}

	// Build the encrypted RFC 822 message
	var result bytes.Buffer

	// Write non-content headers from the original message
	writeFilteredHeaders(&result, originalHeaders)

	// Write the S/MIME encrypted Content-Type
	result.WriteString("Content-Type: application/pkcs7-mime;\r\n")
	result.WriteString("\tsmime-type=enveloped-data;\r\n")
	result.WriteString("\tname=\"smime.p7m\"\r\n")
	result.WriteString("Content-Transfer-Encoding: base64\r\n")
	result.WriteString("Content-Disposition: attachment; filename=\"smime.p7m\"\r\n")
	result.WriteString("\r\n")

	// Write base64-encoded encrypted data with 76-char line wrapping (RFC 2045)
	b64 := base64.StdEncoding.EncodeToString(encrypted)
	for i := 0; i < len(b64); i += 76 {
		end := i + 76
		if end > len(b64) {
			end = len(b64)
		}
		result.WriteString(b64[i:end] + "\r\n")
	}

	return result.Bytes(), nil
}

// EncryptMessage encrypts an RFC 822 message for the given recipients using S/MIME.
// The sender's own certificate is included so they can decrypt their own sent mail.
// fromEmail selects the certificate matching the sender identity for encrypt-to-self.
// Returns the encrypted RFC 822 message.
func (enc *Encryptor) EncryptMessage(accountID, fromEmail string, recipientEmails []string, rawMsg []byte) ([]byte, error) {
	// Collect recipient certificates
	certPEMs, err := enc.store.GetSenderCertPEMs(recipientEmails)
	if err != nil {
		return nil, fmt.Errorf("failed to look up recipient certificates: %w", err)
	}

	// Check that all recipients have trusted certs. Encryption was
	// requested, so any recipient without one fails the send: mail is
	// never encrypted to an unverified certificate and never silently
	// sent unencrypted instead.
	var missing, untrustedOnly []string
	for _, email := range recipientEmails {
		if _, ok := certPEMs[email]; ok {
			continue
		}
		if cached, err := enc.store.GetSenderCerts(email); err == nil && len(cached) > 0 {
			untrustedOnly = append(untrustedOnly, email)
		} else {
			missing = append(missing, email)
		}
	}
	if len(untrustedOnly) > 0 && len(missing) > 0 {
		return nil, fmt.Errorf("no trusted certificate for: %v (only untrusted or expired certificates are cached); no certificate for: %v", untrustedOnly, missing)
	}
	if len(untrustedOnly) > 0 {
		return nil, fmt.Errorf("no trusted certificate for: %v (only untrusted or expired certificates are cached)", untrustedOnly)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("no certificate for: %v", missing)
	}

	// Parse all recipient x509 certs, rejecting any outside its
	// validity window: encrypting to an expired certificate would
	// send mail the recipient may no longer be able to decrypt.
	var recipientCerts []*x509.Certificate
	for _, email := range recipientEmails {
		cert, parseErr := parseCertificateFromPEM(certPEMs[email])
		if parseErr != nil {
			return nil, fmt.Errorf("failed to parse recipient certificate for %s: %w", email, parseErr)
		}
		if validityErr := certificateValidityError(cert, time.Now()); validityErr != nil {
			return nil, fmt.Errorf("recipient certificate for %s: %w", email, validityErr)
		}
		recipientCerts = append(recipientCerts, cert)
	}

	// Include sender's own certificate so they can decrypt their own
	// sent mail. It is required, not optional: without a usable
	// certificate of their own the sender could not read the Sent
	// copy, and the composer's encryption option is gated on having
	// one — fail closed rather than encrypt to recipients only.
	_, senderPEM, err := enc.store.senderCertificate(accountID, fromEmail)
	if err != nil {
		return nil, err
	}
	ownCert, parseErr := parseCertificateFromPEM(senderPEM)
	if parseErr != nil {
		return nil, fmt.Errorf("failed to parse sender certificate: %w", parseErr)
	}
	recipientCerts = append(recipientCerts, ownCert)

	// Split the raw message into headers and body
	headerEnd := bytes.Index(rawMsg, []byte("\r\n\r\n"))
	bodyStart := headerEnd + 4
	if headerEnd == -1 {
		headerEnd = bytes.Index(rawMsg, []byte("\n\n"))
		bodyStart = headerEnd + 2
	}
	if headerEnd == -1 {
		return nil, fmt.Errorf("failed to find header/body boundary")
	}

	originalHeaders := rawMsg[:headerEnd]
	messageBody := rawMsg[bodyStart:]

	// Build the inner content to encrypt (Content-Type + body)
	originalContentType := extractHeader(originalHeaders, "Content-Type")
	if originalContentType == "" {
		originalContentType = "text/plain; charset=utf-8"
	}
	originalCTE := extractHeader(originalHeaders, "Content-Transfer-Encoding")

	var innerContent bytes.Buffer
	innerContent.WriteString("Content-Type: " + originalContentType + "\r\n")
	if originalCTE != "" {
		innerContent.WriteString("Content-Transfer-Encoding: " + originalCTE + "\r\n")
	}
	innerContent.WriteString("\r\n")
	innerContent.Write(messageBody)

	// Interoperable cipher for mail other clients must decrypt
	encrypted, err := encryptCMS(innerContent.Bytes(), recipientCerts, mailCipher)
	if err != nil {
		return nil, fmt.Errorf("failed to encrypt message: %w", err)
	}

	// Build the encrypted RFC 822 message
	var result bytes.Buffer

	// Write non-content headers from the original message
	writeFilteredHeaders(&result, originalHeaders)

	// Write the S/MIME encrypted Content-Type
	result.WriteString("Content-Type: application/pkcs7-mime;\r\n")
	result.WriteString("\tsmime-type=enveloped-data;\r\n")
	result.WriteString("\tname=\"smime.p7m\"\r\n")
	result.WriteString("Content-Transfer-Encoding: base64\r\n")
	result.WriteString("Content-Disposition: attachment; filename=\"smime.p7m\"\r\n")
	result.WriteString("\r\n")

	// Write base64-encoded encrypted data with 76-char line wrapping (RFC 2045)
	b64 := base64.StdEncoding.EncodeToString(encrypted)
	for i := 0; i < len(b64); i += 76 {
		end := i + 76
		if end > len(b64) {
			end = len(b64)
		}
		result.WriteString(b64[i:end] + "\r\n")
	}

	return result.Bytes(), nil
}
