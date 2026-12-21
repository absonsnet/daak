package credentials

import (
	"database/sql"
	"fmt"
)

// legacyCiphertextColumns lists every database column that can hold a
// value encrypted by the store's fallback encryptor. It was built by
// auditing every Encrypt call in this package:
//
//   - store.go: account IMAP/SMTP passwords, S/MIME and PGP private
//     keys, extension secrets, CardDAV passwords
//   - oauth.go: account and contact-source access/refresh tokens
//   - oauth_clientconfig.go: per-client-config tokens in oauth_tokens
//   - oauth_user_creds.go, oauth_custom_provider.go: the encrypted
//     column of their on-demand tables
//   - service_secrets.go: service API keys
//
// Anything added later that stores encryptor output in a new column
// must be added here, or its values would be stranded when the legacy
// key material is dropped after migration. Values in the OS keyring are
// plaintext secrets, not encryptor output, and are unaffected.
var legacyCiphertextColumns = []struct{ table, column string }{
	{"accounts", "encrypted_password"},
	{"accounts", "encrypted_smtp_password"},
	{"accounts", "encrypted_access_token"},
	{"accounts", "encrypted_refresh_token"},
	{"contact_sources", "encrypted_password"},
	{"contact_sources", "encrypted_access_token"},
	{"contact_sources", "encrypted_refresh_token"},
	{"oauth_tokens", "encrypted_access_token"},
	{"oauth_tokens", "encrypted_refresh_token"},
	{"smime_certificates", "encrypted_private_key"},
	{"pgp_keys", "encrypted_private_key"},
	{"extension_secrets", "encrypted_value"},
	{"service_secrets", "encrypted_value"},
	{"user_oauth_clients", "encrypted"},
	{"oauth_custom_providers", "encrypted"},
}

// migrateLegacyCiphertexts re-encrypts every fallback value that is
// still encrypted under the pre-fix derived key, then drops the legacy
// key material from the key file.
//
// Crash safety, in order:
//  1. NewEncryptor has already persisted the random key alongside the
//     legacy salt and stored key (atomically), so both schemes are
//     decryptable whatever happens next.
//  2. All re-encryption happens in a single database transaction. A
//     crash mid-transaction rolls back to the old ciphertexts, which
//     the retained legacy material still decrypts; the next start
//     retries.
//  3. Only after the transaction commits is the legacy material dropped
//     from the key file (atomically). A crash before that leaves the
//     pending format in place and the next start re-runs this function,
//     finds every value already on the random key, and finalises then.
//
// A value no known key can decrypt is left untouched and blocks step 3
// (but not the re-encryption of the other values), so a later start can
// retry instead of the value being stranded.
func (s *Store) migrateLegacyCiphertexts() error {
	if s.db == nil || !s.encryptor.HasLegacyKey() {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin legacy re-encryption: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	reencrypted := 0
	undecryptable := 0
	for _, target := range legacyCiphertextColumns {
		exists, err := tableColumnExists(tx, target.table, target.column)
		if err != nil {
			return err
		}
		if !exists {
			// On-demand tables (user_oauth_clients and friends) and
			// columns from later schema versions may be absent.
			continue
		}
		changed, failed, err := s.reencryptColumn(tx, target.table, target.column)
		if err != nil {
			return err
		}
		reencrypted += changed
		undecryptable += failed
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit legacy re-encryption: %w", err)
	}

	if undecryptable > 0 {
		s.log.Warn().
			Int("reencrypted", reencrypted).
			Int("undecryptable", undecryptable).
			Msg("Some stored credentials could not be decrypted with any known key; " +
				"they were left unchanged and the legacy key material is retained for a later retry")
		return nil
	}

	if err := s.encryptor.CompleteLegacyMigration(); err != nil {
		return err
	}
	s.log.Info().
		Int("reencrypted", reencrypted).
		Msg("Fallback credential encryption migrated to a random key")
	return nil
}

// reencryptColumn re-encrypts one column inside tx. Table and column
// come from the fixed legacyCiphertextColumns list, never from input.
func (s *Store) reencryptColumn(tx *sql.Tx, table, column string) (changed, undecryptable int, err error) {
	rows, err := tx.Query(
		"SELECT rowid, " + column + " FROM " + table +
			" WHERE " + column + " IS NOT NULL AND " + column + " != ''",
	)
	if err != nil {
		return 0, 0, fmt.Errorf("scan %s.%s for legacy ciphertext: %w", table, column, err)
	}
	type pending struct {
		rowid int64
		old   string
		new   string
	}
	var updates []pending
	for rows.Next() {
		var rowid int64
		var value string
		if err := rows.Scan(&rowid, &value); err != nil {
			_ = rows.Close()
			return 0, 0, fmt.Errorf("scan %s.%s row: %w", table, column, err)
		}
		reencrypted, didChange, err := s.encryptor.Reencrypt(value)
		if err != nil {
			undecryptable++
			s.log.Warn().Str("table", table).Str("column", column).
				Msg("Stored credential does not decrypt with any known key; leaving it unchanged")
			continue
		}
		if didChange {
			updates = append(updates, pending{rowid: rowid, old: value, new: reencrypted})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, 0, fmt.Errorf("iterate %s.%s: %w", table, column, err)
	}
	if err := rows.Close(); err != nil {
		return 0, 0, fmt.Errorf("close %s.%s scan: %w", table, column, err)
	}

	for _, update := range updates {
		// Guard on the old value so a concurrent change is never
		// overwritten with a re-encryption of stale plaintext.
		result, err := tx.Exec(
			"UPDATE "+table+" SET "+column+" = ? WHERE rowid = ? AND "+column+" = ?",
			update.new, update.rowid, update.old,
		)
		if err != nil {
			return 0, 0, fmt.Errorf("re-encrypt %s.%s row %d: %w", table, column, update.rowid, err)
		}
		if affected, err := result.RowsAffected(); err == nil && affected == 0 {
			return 0, 0, fmt.Errorf("re-encrypt %s.%s row %d: value changed during migration", table, column, update.rowid)
		}
		changed++
	}
	return changed, undecryptable, nil
}

func tableColumnExists(tx *sql.Tx, table, column string) (bool, error) {
	// Table comes from the fixed legacyCiphertextColumns list.
	rows, err := tx.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false, fmt.Errorf("inspect table %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid int
		var name, columnType string
		var notNull, pk int
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
			return false, fmt.Errorf("inspect table %s: %w", table, err)
		}
		if name == column {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("inspect table %s: %w", table, err)
	}
	return false, nil
}
