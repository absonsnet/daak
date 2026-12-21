package certificate

import (
	"database/sql"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Store manages trusted certificates in the database and session memory.
//
// Trust is scoped to the host the certificate was accepted for: a
// certificate the user accepted for one server is never silently trusted
// for a different host, whether the acceptance is permanent (database) or
// for the current session only (memory). The same certificate may be
// accepted separately for several hosts; each acceptance is its own row /
// session entry.
type Store struct {
	db      *sql.DB
	mu      sync.RWMutex
	session map[sessionKey]bool // (host, fingerprint) -> trusted (session only)
}

type sessionKey struct {
	host        string // normalised host
	fingerprint string
}

// NewStore creates a new certificate trust store
func NewStore(db *sql.DB) *Store {
	return &Store{
		db:      db,
		session: make(map[sessionKey]bool),
	}
}

// NormalizeHost canonicalises a host name or IP literal so that the same
// server always maps to the same trust scope: surrounding space and a
// trailing dot are dropped, DNS names are lower-cased, brackets around an
// IPv6 literal and a trailing port are removed, and IP literals are put in
// their canonical form. An empty result means "no host" and never matches
// any acceptance.
func NormalizeHost(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	// Drop a port if one is present ("imap.example.com:993",
	// "[2001:db8::1]:993"). SplitHostPort fails for a bare host and for a
	// bare IPv6 literal, which is what we want.
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	host = strings.TrimSuffix(host, ".")
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return strings.ToLower(host)
}

// IsTrusted reports whether the certificate with the given fingerprint was
// accepted for this exact host (in the database or this session). An empty
// host is never trusted: without a host there is no scope to check against.
func (s *Store) IsTrusted(host, fingerprint string) bool {
	host = NormalizeHost(host)
	if host == "" || fingerprint == "" {
		return false
	}

	// Check session memory first (fast path)
	s.mu.RLock()
	if s.session[sessionKey{host: host, fingerprint: fingerprint}] {
		s.mu.RUnlock()
		return true
	}
	s.mu.RUnlock()

	// Check database. The host must match the host the certificate was
	// accepted for; rows recorded before host scoping carry the host that
	// was passed when the user accepted (see migration 59), and rows with
	// no recorded host match nothing, so those users are asked once more
	// rather than the old acceptance being widened to every host.
	var count int
	err := s.db.QueryRow(
		"SELECT COUNT(*) FROM trusted_certificates WHERE fingerprint = ? AND host = ?",
		fingerprint, host,
	).Scan(&count)
	if err != nil {
		return false
	}
	return count > 0
}

// AcceptPermanently stores a certificate acceptance for one host in the
// database. Accepting the same certificate for another host later adds a
// separate row; it does not move or widen this one.
func (s *Store) AcceptPermanently(host string, info *CertificateInfo) error {
	host = NormalizeHost(host)
	if host == "" {
		return fmt.Errorf("cannot accept a certificate without a server host")
	}
	id := uuid.New().String()
	_, err := s.db.Exec(
		`INSERT OR REPLACE INTO trusted_certificates (id, fingerprint, host, subject, issuer, not_before, not_after, accepted_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, info.Fingerprint, host, info.Subject, info.Issuer, info.NotBefore, info.NotAfter, time.Now(),
	)
	return err
}

// AcceptSession trusts a certificate fingerprint for one host in session
// memory only. An empty host records nothing.
func (s *Store) AcceptSession(host, fingerprint string) {
	host = NormalizeHost(host)
	if host == "" || fingerprint == "" {
		return
	}
	s.mu.Lock()
	s.session[sessionKey{host: host, fingerprint: fingerprint}] = true
	s.mu.Unlock()
}

// GetByHosts returns permanently trusted certificates for the given hosts
func (s *Store) GetByHosts(hosts []string) ([]*CertificateInfo, error) {
	seen := make(map[string]bool, len(hosts))
	normalised := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if h = NormalizeHost(h); h != "" && !seen[h] {
			seen[h] = true
			normalised = append(normalised, h)
		}
	}
	if len(normalised) == 0 {
		return nil, nil
	}

	// Build query with placeholders
	query := "SELECT fingerprint, host, subject, issuer, not_before, not_after FROM trusted_certificates WHERE host IN ("
	args := make([]interface{}, len(normalised))
	for i, h := range normalised {
		if i > 0 {
			query += ","
		}
		query += "?"
		args[i] = h
	}
	query += ") ORDER BY accepted_at DESC"

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var certs []*CertificateInfo
	for rows.Next() {
		var ci CertificateInfo
		if err := rows.Scan(&ci.Fingerprint, &ci.Host, &ci.Subject, &ci.Issuer, &ci.NotBefore, &ci.NotAfter); err != nil {
			return nil, err
		}
		certs = append(certs, &ci)
	}
	return certs, rows.Err()
}

// Remove deletes every acceptance of a certificate (all hosts, database and
// session). Revoking is deliberately not host-scoped: when the user removes
// a trusted certificate in settings, it stops being trusted everywhere.
func (s *Store) Remove(fingerprint string) error {
	_, err := s.db.Exec("DELETE FROM trusted_certificates WHERE fingerprint = ?", fingerprint)
	if err != nil {
		return err
	}

	// Also remove from session
	s.mu.Lock()
	for key := range s.session {
		if key.fingerprint == fingerprint {
			delete(s.session, key)
		}
	}
	s.mu.Unlock()

	return nil
}
