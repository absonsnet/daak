package smime

import (
	"crypto/sha256"
	"database/sql"
	"encoding/pem"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Store manages S/MIME certificates in the database
type Store struct {
	db  *sql.DB
	log zerolog.Logger
}

// NewStore creates a new S/MIME certificate store
func NewStore(db *sql.DB, log zerolog.Logger) *Store {
	return &Store{
		db:  db,
		log: log,
	}
}

// SaveCertificate stores a user's S/MIME certificate
func (s *Store) SaveCertificate(cert *Certificate, certChainPEM string) error {
	if cert.ID == "" {
		cert.ID = uuid.New().String()
	}

	_, err := s.db.Exec(`
		INSERT INTO smime_certificates (id, account_id, email, subject, issuer, serial_number,
			fingerprint, not_before, not_after, cert_chain_pem, is_default, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(fingerprint) DO UPDATE SET
			account_id = excluded.account_id,
			is_default = excluded.is_default`,
		cert.ID, cert.AccountID, cert.Email, cert.Subject, cert.Issuer,
		cert.SerialNumber, cert.Fingerprint, cert.NotBefore, cert.NotAfter,
		certChainPEM, cert.IsDefault, time.Now(),
	)
	return err
}

// GetCertificate retrieves a certificate by ID, returning the cert and its PEM chain
func (s *Store) GetCertificate(id string) (*Certificate, string, error) {
	cert := &Certificate{}
	var certChainPEM string

	err := s.db.QueryRow(`
		SELECT id, account_id, email, subject, issuer, serial_number,
			fingerprint, not_before, not_after, cert_chain_pem, is_default, created_at
		FROM smime_certificates WHERE id = ?`, id,
	).Scan(
		&cert.ID, &cert.AccountID, &cert.Email, &cert.Subject, &cert.Issuer,
		&cert.SerialNumber, &cert.Fingerprint, &cert.NotBefore, &cert.NotAfter,
		&certChainPEM, &cert.IsDefault, &cert.CreatedAt,
	)
	if err != nil {
		return nil, "", err
	}

	cert.IsExpired = time.Now().After(cert.NotAfter)
	cert.IsSelfSigned = cert.Subject == cert.Issuer
	return cert, certChainPEM, nil
}

// ListCertificates returns all S/MIME certificates for an account
func (s *Store) ListCertificates(accountID string) ([]*Certificate, error) {
	rows, err := s.db.Query(`
		SELECT id, account_id, email, subject, issuer, serial_number,
			fingerprint, not_before, not_after, is_default, created_at
		FROM smime_certificates WHERE account_id = ?
		ORDER BY is_default DESC, created_at DESC`, accountID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var certs []*Certificate
	for rows.Next() {
		cert := &Certificate{}
		if err := rows.Scan(
			&cert.ID, &cert.AccountID, &cert.Email, &cert.Subject, &cert.Issuer,
			&cert.SerialNumber, &cert.Fingerprint, &cert.NotBefore, &cert.NotAfter,
			&cert.IsDefault, &cert.CreatedAt,
		); err != nil {
			return nil, err
		}
		cert.IsExpired = time.Now().After(cert.NotAfter)
		cert.IsSelfSigned = cert.Subject == cert.Issuer
		certs = append(certs, cert)
	}
	return certs, rows.Err()
}

// DeleteCertificate removes an S/MIME certificate by ID
func (s *Store) DeleteCertificate(id string) error {
	_, err := s.db.Exec("DELETE FROM smime_certificates WHERE id = ?", id)
	return err
}

// SetDefaultCertificate sets a certificate as the default for its account
func (s *Store) SetDefaultCertificate(accountID, certID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// Clear existing defaults for this account
	if _, err := tx.Exec(
		"UPDATE smime_certificates SET is_default = 0 WHERE account_id = ?", accountID,
	); err != nil {
		return err
	}

	// Set the new default
	if _, err := tx.Exec(
		"UPDATE smime_certificates SET is_default = 1 WHERE id = ? AND account_id = ?", certID, accountID,
	); err != nil {
		return err
	}

	// Update account's default cert ID
	if _, err := tx.Exec(
		"UPDATE accounts SET smime_default_cert_id = ? WHERE id = ?", certID, accountID,
	); err != nil {
		return err
	}

	return tx.Commit()
}

// GetCertificateByEmail returns the certificate matching a specific email for an account.
// Returns nil (not an error) if no matching certificate exists.
func (s *Store) GetCertificateByEmail(accountID, email string) (*Certificate, string, error) {
	cert := &Certificate{}
	var certChainPEM string

	err := s.db.QueryRow(`
		SELECT id, account_id, email, subject, issuer, serial_number,
			fingerprint, not_before, not_after, cert_chain_pem, is_default, created_at
		FROM smime_certificates
		WHERE account_id = ? AND LOWER(email) = LOWER(?)`, accountID, email,
	).Scan(
		&cert.ID, &cert.AccountID, &cert.Email, &cert.Subject, &cert.Issuer,
		&cert.SerialNumber, &cert.Fingerprint, &cert.NotBefore, &cert.NotAfter,
		&certChainPEM, &cert.IsDefault, &cert.CreatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}

	cert.IsExpired = time.Now().After(cert.NotAfter)
	cert.IsSelfSigned = cert.Subject == cert.Issuer
	return cert, certChainPEM, nil
}

// GetDefaultCertificate returns the default signing certificate for an account
func (s *Store) GetDefaultCertificate(accountID string) (*Certificate, string, error) {
	cert := &Certificate{}
	var certChainPEM string

	err := s.db.QueryRow(`
		SELECT id, account_id, email, subject, issuer, serial_number,
			fingerprint, not_before, not_after, cert_chain_pem, is_default, created_at
		FROM smime_certificates
		WHERE account_id = ? AND is_default = 1`, accountID,
	).Scan(
		&cert.ID, &cert.AccountID, &cert.Email, &cert.Subject, &cert.Issuer,
		&cert.SerialNumber, &cert.Fingerprint, &cert.NotBefore, &cert.NotAfter,
		&certChainPEM, &cert.IsDefault, &cert.CreatedAt,
	)
	if err != nil {
		return nil, "", err
	}

	cert.IsExpired = time.Now().After(cert.NotAfter)
	cert.IsSelfSigned = cert.Subject == cert.Issuer
	return cert, certChainPEM, nil
}

// senderCertificate resolves the certificate to sign or encrypt-to-self
// with for a sender identity: the identity-specific certificate when it
// is inside its validity window, else the account default when that is.
// It fails closed when neither is usable — no certificate configured, or
// every candidate expired or not yet valid — so callers never fall back
// to sending unsigned or unencrypted (upstream #539 item 5). Validity is
// read from the parsed leaf certificate, not the stored columns.
func (s *Store) senderCertificate(accountID, fromEmail string) (*Certificate, string, error) {
	type candidate struct {
		cert *Certificate
		pem  string
	}
	var candidates []candidate
	seen := map[string]bool{}
	add := func(cert *Certificate, certPEM string) {
		if cert != nil && !seen[cert.ID] {
			seen[cert.ID] = true
			candidates = append(candidates, candidate{cert, certPEM})
		}
	}
	if fromEmail != "" {
		cert, certPEM, err := s.GetCertificateByEmail(accountID, fromEmail)
		if err != nil {
			return nil, "", fmt.Errorf("failed to look up certificate for %s: %w", fromEmail, err)
		}
		add(cert, certPEM)
	}
	cert, certPEM, err := s.GetDefaultCertificate(accountID)
	if err != nil && err != sql.ErrNoRows {
		return nil, "", fmt.Errorf("failed to look up default certificate: %w", err)
	}
	add(cert, certPEM)

	if len(candidates) == 0 {
		return nil, "", fmt.Errorf("no S/MIME certificate is configured for this account")
	}
	now := time.Now()
	var firstErr error
	for _, c := range candidates {
		leaf, parseErr := parseCertificateFromPEM(c.pem)
		if parseErr != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("certificate for %s cannot be read: %w", c.cert.Email, parseErr)
			}
			continue
		}
		if validityErr := certificateValidityError(leaf, now); validityErr != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("certificate for %s: %w", c.cert.Email, validityErr)
			}
			continue
		}
		return c.cert, c.pem, nil
	}
	return nil, "", firstErr
}

// CacheSenderCert stores or updates a sender's public certificate from a
// signed message, recording how much the certificate is trusted. Trust
// for a given certificate is monotonic: a certificate once recorded as
// trusted is never downgraded by a later sighting that could not
// re-validate its chain (for example a message omitting intermediates),
// while an unknown or untrusted certificate is upgraded when a later
// sighting validates. Only trusted certificates are used for encryption.
func (s *Store) CacheSenderCert(email, certPEM string, trust SenderCertTrust) error {
	// Parse the PEM to extract metadata
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil {
		return fmt.Errorf("failed to decode PEM certificate")
	}

	fingerprint := fmt.Sprintf("%x", sha256.Sum256(block.Bytes))

	// Parse the certificate for metadata
	cert, err := parseCertificateFromPEM(certPEM)
	if err != nil {
		return fmt.Errorf("failed to parse certificate: %w", err)
	}

	id := uuid.New().String()
	now := time.Now()

	if trust != TrustTrusted && trust != TrustUntrusted {
		trust = TrustUnknown
	}

	_, err = s.db.Exec(`
		INSERT INTO smime_sender_certs (id, email, subject, issuer, serial_number,
			fingerprint, not_before, not_after, cert_pem, trust_state, collected_at, last_seen_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(fingerprint) DO UPDATE SET
			last_seen_at = excluded.last_seen_at,
			trust_state = CASE
				WHEN smime_sender_certs.trust_state = 'trusted' OR excluded.trust_state = 'trusted'
					THEN 'trusted'
				WHEN excluded.trust_state = 'untrusted'
					THEN 'untrusted'
				ELSE smime_sender_certs.trust_state
			END`,
		id, email, cert.Subject.String(), cert.Issuer.String(),
		cert.SerialNumber.String(), fingerprint,
		cert.NotBefore, cert.NotAfter, certPEM, string(trust), now, now,
	)
	return err
}

// GetSenderCerts returns cached public certificates for an email address
func (s *Store) GetSenderCerts(email string) ([]*SenderCert, error) {
	rows, err := s.db.Query(`
		SELECT id, email, subject, issuer, serial_number, fingerprint,
			not_before, not_after, trust_state, collected_at, last_seen_at
		FROM smime_sender_certs WHERE email = ?
		ORDER BY last_seen_at DESC`, email,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var certs []*SenderCert
	for rows.Next() {
		cert := &SenderCert{}
		if err := rows.Scan(
			&cert.ID, &cert.Email, &cert.Subject, &cert.Issuer,
			&cert.SerialNumber, &cert.Fingerprint,
			&cert.NotBefore, &cert.NotAfter, &cert.TrustState,
			&cert.CollectedAt, &cert.LastSeenAt,
		); err != nil {
			return nil, err
		}
		certs = append(certs, cert)
	}
	return certs, rows.Err()
}

// ListAllSenderCerts returns all cached sender certificates
func (s *Store) ListAllSenderCerts() ([]*SenderCert, error) {
	rows, err := s.db.Query(`
		SELECT id, email, subject, issuer, serial_number, fingerprint,
			not_before, not_after, trust_state, collected_at, last_seen_at
		FROM smime_sender_certs
		ORDER BY last_seen_at DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var certs []*SenderCert
	for rows.Next() {
		cert := &SenderCert{}
		if err := rows.Scan(
			&cert.ID, &cert.Email, &cert.Subject, &cert.Issuer,
			&cert.SerialNumber, &cert.Fingerprint,
			&cert.NotBefore, &cert.NotAfter, &cert.TrustState,
			&cert.CollectedAt, &cert.LastSeenAt,
		); err != nil {
			return nil, err
		}
		certs = append(certs, cert)
	}
	return certs, rows.Err()
}

// DeleteSenderCert removes a cached sender certificate
func (s *Store) DeleteSenderCert(id string) error {
	_, err := s.db.Exec("DELETE FROM smime_sender_certs WHERE id = ?", id)
	return err
}

// GetSenderCertPEM returns the PEM-encoded certificate for a sender cert
func (s *Store) GetSenderCertPEM(id string) (string, error) {
	var certPEM string
	err := s.db.QueryRow("SELECT cert_pem FROM smime_sender_certs WHERE id = ?", id).Scan(&certPEM)
	return certPEM, err
}

// UpdateMessageSMIMEStatus stores the S/MIME verification result for a message
func (s *Store) UpdateMessageSMIMEStatus(messageID string, result *SignatureResult) error {
	_, err := s.db.Exec(`
		UPDATE messages SET smime_status = ?, smime_signer_email = ?, smime_signer_subject = ?
		WHERE id = ?`,
		string(result.Status), result.SignerEmail, result.SignerName, messageID,
	)
	return err
}

// GetSignPolicy returns the S/MIME signing policy for an account
func (s *Store) GetSignPolicy(accountID string) (string, error) {
	var policy string
	err := s.db.QueryRow(
		"SELECT smime_sign_policy FROM accounts WHERE id = ?", accountID,
	).Scan(&policy)
	return policy, err
}

// SetSignPolicy updates the S/MIME signing policy for an account
func (s *Store) SetSignPolicy(accountID, policy string) error {
	_, err := s.db.Exec(
		"UPDATE accounts SET smime_sign_policy = ? WHERE id = ?", policy, accountID,
	)
	return err
}

// GetEncryptPolicy returns the S/MIME encryption policy for an account
func (s *Store) GetEncryptPolicy(accountID string) (string, error) {
	var policy string
	err := s.db.QueryRow(
		"SELECT smime_encrypt_policy FROM accounts WHERE id = ?", accountID,
	).Scan(&policy)
	return policy, err
}

// SetEncryptPolicy updates the S/MIME encryption policy for an account
func (s *Store) SetEncryptPolicy(accountID, policy string) error {
	_, err := s.db.Exec(
		"UPDATE accounts SET smime_encrypt_policy = ? WHERE id = ?", policy, accountID,
	)
	return err
}

// GetSenderCertPEMs returns PEM-encoded certificates for multiple email
// addresses (batch lookup for encryption). Returns a map of
// email -> certPEM for emails that have a trusted certificate within
// its validity window. Untrusted and unknown-trust certificates are
// never returned: mail must not be encrypted to an unverified
// certificate by default. Callers that were asked to encrypt must fail
// for recipients missing from the map, never fall back to plaintext.
func (s *Store) GetSenderCertPEMs(emails []string) (map[string]string, error) {
	result := make(map[string]string)
	if len(emails) == 0 {
		return result, nil
	}

	now := time.Now()
	for _, email := range emails {
		rows, err := s.db.Query(`
			SELECT cert_pem, not_before, not_after FROM smime_sender_certs
			WHERE LOWER(email) = LOWER(?) AND trust_state = 'trusted'
			ORDER BY last_seen_at DESC`, email,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var certPEM string
			var notBefore, notAfter time.Time
			if err := rows.Scan(&certPEM, &notBefore, &notAfter); err != nil {
				rows.Close()
				return nil, err
			}
			if now.Before(notBefore) || now.After(notAfter) {
				continue // Skip certs outside their validity window
			}
			result[email] = certPEM
			break
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}

	return result, nil
}

// ImportSenderCertFromFile imports a recipient certificate from PEM/DER
// file content. Importing is an explicit trust decision by the user, so
// the certificate is recorded as trusted and may be used for
// encryption, including when the same certificate was previously
// collected from signed mail as untrusted.
func (s *Store) ImportSenderCertFromFile(email string, certData []byte) error {
	// Try PEM first
	block, _ := pem.Decode(certData)
	var derBytes []byte
	if block != nil {
		derBytes = block.Bytes
	} else {
		// Assume DER
		derBytes = certData
	}

	cert, err := parseCertificateFromDER(derBytes)
	if err != nil {
		return fmt.Errorf("failed to parse certificate: %w", err)
	}

	// Encode to PEM for storage
	certPEM := string(pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: cert.Raw,
	}))

	return s.CacheSenderCert(email, certPEM, TrustTrusted)
}

// ListCertificateIDs returns the row IDs of an account's S/MIME
// certificates. Account removal enumerates IDs this way — rather
// than via ListCertificates — so a row whose other columns fail to
// scan cannot strand its private key in the keyring.
func (s *Store) ListCertificateIDs(accountID string) ([]string, error) {
	rows, err := s.db.Query("SELECT id FROM smime_certificates WHERE account_id = ?", accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
