package database

import (
	"path/filepath"
	"testing"
)

// The S/MIME sender-cert trust migration must leave pre-existing cached
// certificates at trust 'unknown' — never silently trusted — so they are
// excluded from encryption until re-validated by a new signed message.
func TestMigration_SMIMESenderCertTrustDefaultsUnknown(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Recreate the pre-change state: every migration except the last
	// (the trust migration) recorded as applied, and smime_sender_certs
	// in its old shape with one legacy cached certificate.
	if _, err := db.Exec(`CREATE TABLE migrations (
		version INTEGER PRIMARY KEY,
		applied_at DATETIME DEFAULT CURRENT_TIMESTAMP
	)`); err != nil {
		t.Fatal(err)
	}
	prev := migrations[len(migrations)-2].Version
	if _, err := db.Exec("INSERT INTO migrations (version) VALUES (?)", prev); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE smime_sender_certs (
		id TEXT PRIMARY KEY,
		email TEXT NOT NULL,
		subject TEXT NOT NULL,
		issuer TEXT NOT NULL,
		serial_number TEXT NOT NULL,
		fingerprint TEXT NOT NULL UNIQUE,
		not_before DATETIME NOT NULL,
		not_after DATETIME NOT NULL,
		cert_pem TEXT NOT NULL,
		collected_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		last_seen_at DATETIME DEFAULT CURRENT_TIMESTAMP
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO smime_sender_certs
		(id, email, subject, issuer, serial_number, fingerprint, not_before, not_after, cert_pem)
		VALUES ('legacy-1', 'alice@example.com', 'CN=Alice', 'CN=Some CA', '42', 'abc123',
			'2026-01-01 00:00:00', '2027-01-01 00:00:00', '-----BEGIN CERTIFICATE-----')`); err != nil {
		t.Fatal(err)
	}

	if err := db.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var trust string
	if err := db.QueryRow(
		"SELECT trust_state FROM smime_sender_certs WHERE id = 'legacy-1'",
	).Scan(&trust); err != nil {
		t.Fatalf("read migrated trust_state: %v", err)
	}
	if trust != "unknown" {
		t.Fatalf("legacy cert trust_state = %q, want %q", trust, "unknown")
	}
}
