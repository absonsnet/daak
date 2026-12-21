package pgp

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// NormalizeAddress canonicalises an email address for comparison and
// storage: surrounding space and any "Name <addr>" wrapper are
// stripped and the result is lower-cased. An empty result means no
// usable address was supplied.
func NormalizeAddress(addr string) string {
	addr = strings.TrimSpace(addr)
	if start := strings.LastIndex(addr, "<"); start >= 0 {
		if end := strings.Index(addr[start:], ">"); end >= 0 {
			addr = addr[start+1 : start+end]
		}
	}
	return strings.ToLower(strings.TrimSpace(addr))
}

// normalizeFingerprint canonicalises a key fingerprint for storage
// and comparison (upper-case hex, no spacing).
func normalizeFingerprint(fp string) string {
	fp = strings.ReplaceAll(fp, " ", "")
	return strings.ToUpper(strings.TrimSpace(fp))
}

// KeyMatchesAddress reports whether any of the key's user-ID
// addresses is addr. A key carrying no address, or an empty addr,
// never matches: the binding between key and address cannot be
// established, which callers must treat as a mismatch, not a pass.
func KeyMatchesAddress(keyEmails []string, addr string) bool {
	want := NormalizeAddress(addr)
	if want == "" {
		return false
	}
	for _, email := range keyEmails {
		if NormalizeAddress(email) == want {
			return true
		}
	}
	return false
}

// TrustKeyForAddress records the user's explicit decision to trust
// the key with this fingerprint for an address the key does not
// carry. The decision is scoped to exactly that (address,
// fingerprint) pair: it never widens to another address or another
// key, and it can be revoked with UntrustKeyForAddress.
func (s *Store) TrustKeyForAddress(email, fingerprint string) error {
	email = NormalizeAddress(email)
	fingerprint = normalizeFingerprint(fingerprint)
	if email == "" || !strings.Contains(email, "@") {
		return fmt.Errorf("a valid email address is required to trust a PGP key")
	}
	if fingerprint == "" {
		return fmt.Errorf("a key fingerprint is required to trust a PGP key")
	}
	_, err := s.db.Exec(`
		INSERT INTO pgp_address_trust (email, fingerprint, trusted_at)
		VALUES (?, ?, ?)
		ON CONFLICT(email, fingerprint) DO UPDATE SET trusted_at = excluded.trusted_at`,
		email, fingerprint, time.Now(),
	)
	return err
}

// UntrustKeyForAddress revokes a previous TrustKeyForAddress decision.
func (s *Store) UntrustKeyForAddress(email, fingerprint string) error {
	email = NormalizeAddress(email)
	fingerprint = normalizeFingerprint(fingerprint)
	if email == "" || fingerprint == "" {
		return fmt.Errorf("email address and key fingerprint are required")
	}
	_, err := s.db.Exec(
		"DELETE FROM pgp_address_trust WHERE email = ? AND fingerprint = ?",
		email, fingerprint,
	)
	return err
}

// IsKeyTrustedForAddress reports whether the user explicitly trusted
// this key for this address. The default is always not trusted, and
// an empty address or fingerprint is never trusted.
func (s *Store) IsKeyTrustedForAddress(email, fingerprint string) bool {
	email = NormalizeAddress(email)
	fingerprint = normalizeFingerprint(fingerprint)
	if email == "" || fingerprint == "" {
		return false
	}
	var n int
	err := s.db.QueryRow(
		"SELECT COUNT(*) FROM pgp_address_trust WHERE email = ? AND fingerprint = ?",
		email, fingerprint,
	).Scan(&n)
	return err == nil && n > 0
}

// ListAddressTrusts returns every recorded trust decision, newest
// first, so settings can show and revoke them.
func (s *Store) ListAddressTrusts() ([]AddressTrust, error) {
	rows, err := s.db.Query(`
		SELECT email, fingerprint, trusted_at FROM pgp_address_trust
		ORDER BY trusted_at DESC, email`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	trusts := []AddressTrust{}
	for rows.Next() {
		var trust AddressTrust
		if err := rows.Scan(&trust.Email, &trust.Fingerprint, &trust.TrustedAt); err != nil {
			return nil, err
		}
		trusts = append(trusts, trust)
	}
	return trusts, rows.Err()
}

// recipientKeyCandidate is one cached key filed under a recipient
// address, with the addresses the key itself carries.
type recipientKeyCandidate struct {
	armored     string
	keyEmails   []string
	keyID       string
	fingerprint string
	expired     bool
}

// recipientKeyCandidates returns every cached key filed under email,
// most recently seen first. The key's own addresses are read from the
// stored key material, never from the filing address, so a key cached
// before address checking existed is still judged by what it carries.
func (s *Store) recipientKeyCandidates(email string) ([]recipientKeyCandidate, error) {
	rows, err := s.db.Query(`
		SELECT public_key_armored, fingerprint, key_id, expires_at_key
		FROM pgp_sender_keys WHERE LOWER(email) = ?
		ORDER BY last_seen_at DESC`, NormalizeAddress(email))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	now := time.Now()
	var candidates []recipientKeyCandidate
	for rows.Next() {
		var candidate recipientKeyCandidate
		var expiresAtKey sql.NullTime
		if err := rows.Scan(&candidate.armored, &candidate.fingerprint, &candidate.keyID, &expiresAtKey); err != nil {
			return nil, err
		}
		candidate.fingerprint = normalizeFingerprint(candidate.fingerprint)
		candidate.expired = expiresAtKey.Valid && now.After(expiresAtKey.Time)
		if entities, parseErr := ParseArmoredKey(candidate.armored); parseErr == nil && len(entities) > 0 {
			candidate.keyEmails = KeyEmails(entities[0])
			if candidate.fingerprint == "" {
				candidate.fingerprint = KeyFingerprint(entities[0])
			}
		}
		candidates = append(candidates, candidate)
	}
	return candidates, rows.Err()
}

// bestRecipientKey picks the key to use (or report) for a recipient:
// a non-expired key carrying the address beats a trusted mismatched
// key, which beats an untrusted mismatched key, which beats an
// expired one. The returned status says which case applies; only
// RecipientKeyOK and RecipientKeyTrustedMismatch may be encrypted to.
func (s *Store) bestRecipientKey(email string) (RecipientKeyStatus, string, error) {
	status := RecipientKeyStatus{Email: email, Status: RecipientKeyMissing}
	candidates, err := s.recipientKeyCandidates(email)
	if err != nil {
		return status, "", err
	}

	rank := func(candidate recipientKeyCandidate) (int, string, bool) {
		matched := KeyMatchesAddress(candidate.keyEmails, email)
		trusted := !matched && s.IsKeyTrustedForAddress(email, candidate.fingerprint)
		switch {
		case candidate.expired:
			return 3, RecipientKeyExpired, trusted
		case matched:
			return 0, RecipientKeyOK, false
		case trusted:
			return 1, RecipientKeyTrustedMismatch, true
		default:
			return 2, RecipientKeyAddressMismatch, false
		}
	}

	bestRank := -1
	bestArmored := ""
	for _, candidate := range candidates {
		candidateRank, candidateStatus, trusted := rank(candidate)
		if bestRank == -1 || candidateRank < bestRank {
			bestRank = candidateRank
			bestArmored = candidate.armored
			status.Status = candidateStatus
			status.KeyEmails = candidate.keyEmails
			status.KeyID = candidate.keyID
			status.Fingerprint = candidate.fingerprint
			status.Trusted = trusted
		}
	}
	return status, bestArmored, nil
}

// RecipientKeyStatuses reports, per recipient address, whether a
// cached PGP key may be used to encrypt to them and, when it may
// not, why (missing, expired, or belonging to a different address
// the user has not trusted for this recipient).
func (s *Store) RecipientKeyStatuses(emails []string) ([]RecipientKeyStatus, error) {
	statuses := make([]RecipientKeyStatus, 0, len(emails))
	for _, email := range emails {
		status, _, err := s.bestRecipientKey(email)
		if err != nil {
			return nil, err
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}
