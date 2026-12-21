package pgp

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Store manages PGP keys in the database
type Store struct {
	db  *sql.DB
	log zerolog.Logger
}

// NewStore creates a new PGP key store
func NewStore(db *sql.DB, log zerolog.Logger) *Store {
	return &Store{
		db:  db,
		log: log,
	}
}

// SaveKey stores a user's PGP key for one account. The same key
// (fingerprint) may be attached to several accounts, each with its own
// row; re-importing it into an account that already has it refreshes
// that account's row in place and adopts the existing row's ID into
// key.ID, so callers storing the private key or setting the default
// address the row that actually exists. Leaving a freshly generated ID
// in place would orphan the private key under an ID no listing ever
// returns, and decryption would then fail with "credential not found"
// even though the key is listed (upstream aerion#360). Other accounts'
// rows are never touched. The stored private key itself is left
// untouched here; the caller overwrites it when the import carries one.
func (s *Store) SaveKey(key *Key, publicKeyArmored string) error {
	if key.ID == "" {
		key.ID = uuid.New().String()
	}
	emails := key.Emails
	if len(emails) == 0 && key.Email != "" {
		emails = []string{strings.ToLower(strings.TrimSpace(key.Email))}
	}

	// encrypted_private_key is deliberately absent from the update:
	// re-import must not wipe the stored private key before the caller
	// writes the freshly imported one. is_default only ever turns on
	// here, so re-importing the current default cannot clear it.
	err := s.db.QueryRow(`
		INSERT INTO pgp_keys (id, account_id, email, emails, key_id, fingerprint, user_id,
			algorithm, key_size, created_at_key, expires_at_key, public_key_armored,
			is_default, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, fingerprint) DO UPDATE SET
			email = excluded.email,
			emails = excluded.emails,
			key_id = excluded.key_id,
			user_id = excluded.user_id,
			algorithm = excluded.algorithm,
			key_size = excluded.key_size,
			created_at_key = excluded.created_at_key,
			expires_at_key = excluded.expires_at_key,
			public_key_armored = excluded.public_key_armored,
			is_default = MAX(is_default, excluded.is_default)
		RETURNING id`,
		key.ID, key.AccountID, key.Email, joinEmails(emails), key.KeyID, key.Fingerprint, key.UserID,
		key.Algorithm, key.KeySize, key.CreatedAtKey, key.ExpiresAtKey,
		publicKeyArmored, key.IsDefault, time.Now(),
	).Scan(&key.ID)
	return err
}

// GetKey retrieves a key by ID
func (s *Store) GetKey(id string) (*Key, string, error) {
	key := &Key{}
	var publicKeyArmored string
	var emails string
	var createdAtKey, expiresAtKey sql.NullTime
	err := s.db.QueryRow(`
		SELECT id, account_id, email, emails, key_id, fingerprint, user_id,
			algorithm, key_size, created_at_key, expires_at_key, public_key_armored,
			is_default, created_at
		FROM pgp_keys WHERE id = ?`, id,
	).Scan(
		&key.ID, &key.AccountID, &key.Email, &emails, &key.KeyID, &key.Fingerprint, &key.UserID,
		&key.Algorithm, &key.KeySize, &createdAtKey, &expiresAtKey,
		&publicKeyArmored, &key.IsDefault, &key.CreatedAt,
	)
	if err != nil {
		return nil, "", err
	}

	key.Emails = splitEmails(emails)
	if createdAtKey.Valid {
		key.CreatedAtKey = &createdAtKey.Time
	}
	if expiresAtKey.Valid {
		key.ExpiresAtKey = &expiresAtKey.Time
		key.IsExpired = time.Now().After(expiresAtKey.Time)
	}

	return key, publicKeyArmored, nil
}

// ListKeys returns all PGP keys for an account
func (s *Store) ListKeys(accountID string) ([]*Key, error) {
	rows, err := s.db.Query(`
		SELECT id, account_id, email, emails, key_id, fingerprint, user_id,
			algorithm, key_size, created_at_key, expires_at_key,
			is_default, created_at
		FROM pgp_keys WHERE account_id = ?
		ORDER BY is_default DESC, created_at DESC`, accountID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var keys []*Key
	for rows.Next() {
		key := &Key{}
		var emails string
		var createdAtKey, expiresAtKey sql.NullTime

		if err := rows.Scan(
			&key.ID, &key.AccountID, &key.Email, &emails, &key.KeyID, &key.Fingerprint, &key.UserID,
			&key.Algorithm, &key.KeySize, &createdAtKey, &expiresAtKey,
			&key.IsDefault, &key.CreatedAt,
		); err != nil {
			return nil, err
		}

		key.Emails = splitEmails(emails)
		if createdAtKey.Valid {
			key.CreatedAtKey = &createdAtKey.Time
		}
		if expiresAtKey.Valid {
			key.ExpiresAtKey = &expiresAtKey.Time
			key.IsExpired = time.Now().After(expiresAtKey.Time)
		}

		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// DeleteKey removes a PGP key by ID
func (s *Store) DeleteKey(id string) error {
	_, err := s.db.Exec("DELETE FROM pgp_keys WHERE id = ?", id)
	return err
}

// SetDefaultKey sets a key as the default for its account
func (s *Store) SetDefaultKey(accountID, keyID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// Clear existing defaults for this account
	if _, err := tx.Exec(
		"UPDATE pgp_keys SET is_default = 0 WHERE account_id = ?", accountID,
	); err != nil {
		return err
	}

	// Set the new default
	if _, err := tx.Exec(
		"UPDATE pgp_keys SET is_default = 1 WHERE id = ? AND account_id = ?", keyID, accountID,
	); err != nil {
		return err
	}

	// Update account's default key ID
	if _, err := tx.Exec(
		"UPDATE accounts SET pgp_default_key_id = ? WHERE id = ?", keyID, accountID,
	); err != nil {
		return err
	}

	return tx.Commit()
}

// GetKeyByEmail returns the key matching a specific email for an account.
// Returns nil (not an error) if no matching key exists.
func (s *Store) GetKeyByEmail(accountID, email string) (*Key, string, error) {
	key := &Key{}
	var publicKeyArmored string
	var emails string
	var createdAtKey, expiresAtKey sql.NullTime
	err := s.db.QueryRow(`
		SELECT id, account_id, email, emails, key_id, fingerprint, user_id,
			algorithm, key_size, created_at_key, expires_at_key, public_key_armored,
			is_default, created_at
		FROM pgp_keys
		WHERE account_id = ?
		  AND (LOWER(email) = LOWER(?)
		       OR instr(',' || emails || ',', ',' || LOWER(?) || ',') > 0)
		ORDER BY (LOWER(email) = LOWER(?)) DESC, is_default DESC, created_at DESC
		LIMIT 1`, accountID, email, email, email,
	).Scan(
		&key.ID, &key.AccountID, &key.Email, &emails, &key.KeyID, &key.Fingerprint, &key.UserID,
		&key.Algorithm, &key.KeySize, &createdAtKey, &expiresAtKey,
		&publicKeyArmored, &key.IsDefault, &key.CreatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}

	key.Emails = splitEmails(emails)
	if createdAtKey.Valid {
		key.CreatedAtKey = &createdAtKey.Time
	}
	if expiresAtKey.Valid {
		key.ExpiresAtKey = &expiresAtKey.Time
		key.IsExpired = time.Now().After(expiresAtKey.Time)
	}

	return key, publicKeyArmored, nil
}

// GetDefaultKey returns the default signing key for an account
func (s *Store) GetDefaultKey(accountID string) (*Key, string, error) {
	key := &Key{}
	var publicKeyArmored string
	var emails string
	var createdAtKey, expiresAtKey sql.NullTime
	err := s.db.QueryRow(`
		SELECT id, account_id, email, emails, key_id, fingerprint, user_id,
			algorithm, key_size, created_at_key, expires_at_key, public_key_armored,
			is_default, created_at
		FROM pgp_keys
		WHERE account_id = ? AND is_default = 1`, accountID,
	).Scan(
		&key.ID, &key.AccountID, &key.Email, &emails, &key.KeyID, &key.Fingerprint, &key.UserID,
		&key.Algorithm, &key.KeySize, &createdAtKey, &expiresAtKey,
		&publicKeyArmored, &key.IsDefault, &key.CreatedAt,
	)
	if err != nil {
		return nil, "", err
	}

	key.Emails = splitEmails(emails)
	if createdAtKey.Valid {
		key.CreatedAtKey = &createdAtKey.Time
	}
	if expiresAtKey.Valid {
		key.ExpiresAtKey = &expiresAtKey.Time
		key.IsExpired = time.Now().After(expiresAtKey.Time)
	}

	return key, publicKeyArmored, nil
}

// senderKey resolves the key to sign or encrypt-to-self with for a
// sender identity: the identity-specific key when it is usable, else
// the account default when that is. It fails closed when neither is
// usable — no key configured, or every candidate expired or revoked —
// so callers never fall back to sending unsigned or unencrypted
// (upstream #539 item 5). Both the stored expiry and the parsed key
// itself are checked.
func (s *Store) senderKey(accountID, fromEmail string) (*Key, string, error) {
	type candidate struct {
		key     *Key
		armored string
	}
	var candidates []candidate
	seen := map[string]bool{}
	add := func(key *Key, armored string) {
		if key != nil && !seen[key.ID] {
			seen[key.ID] = true
			candidates = append(candidates, candidate{key, armored})
		}
	}
	if fromEmail != "" {
		key, armored, err := s.GetKeyByEmail(accountID, fromEmail)
		if err != nil {
			return nil, "", fmt.Errorf("failed to look up PGP key for %s: %w", fromEmail, err)
		}
		add(key, armored)
	}
	key, armored, err := s.GetDefaultKey(accountID)
	if err != nil && err != sql.ErrNoRows {
		return nil, "", fmt.Errorf("failed to look up default PGP key: %w", err)
	}
	add(key, armored)

	if len(candidates) == 0 {
		return nil, "", fmt.Errorf("no PGP key is configured for this account")
	}
	var firstErr error
	for _, c := range candidates {
		if c.key.IsExpired {
			if firstErr == nil {
				firstErr = fmt.Errorf("PGP key for %s has expired", c.key.Email)
			}
			continue
		}
		entities, parseErr := ParseArmoredKey(c.armored)
		if parseErr != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("PGP key for %s cannot be read: %w", c.key.Email, parseErr)
			}
			continue
		}
		if usabilityErr := entityUsabilityError(entities[0]); usabilityErr != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("PGP key for %s: %w", c.key.Email, usabilityErr)
			}
			continue
		}
		return c.key, c.armored, nil
	}
	return nil, "", firstErr
}

// CacheSenderKey stores or updates a public key filed under email:
// the address it was looked up, imported, or seen signing for. The
// key may carry different addresses in its user IDs; that is recorded
// faithfully (the row is filed under email regardless) and judged at
// use time -- encryption and signature display compare the key's own
// addresses against the recipient/From and require an explicit trust
// decision on mismatch. The same key may be filed under several
// addresses, one row each; re-caching refreshes that row only.
func (s *Store) CacheSenderKey(email, armoredPublicKey, source string) error {
	entities, err := ParseArmoredKey(armoredPublicKey)
	if err != nil {
		return fmt.Errorf("failed to parse public key: %w", err)
	}

	entity := entities[0]
	meta := ExtractKeyMetadata(entity)

	id := uuid.New().String()
	now := time.Now()

	_, err = s.db.Exec(`
		INSERT INTO pgp_sender_keys (id, email, key_id, fingerprint, user_id,
			algorithm, key_size, created_at_key, expires_at_key, public_key_armored,
			source, collected_at, last_seen_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(email, fingerprint) DO UPDATE SET
			key_id = excluded.key_id,
			user_id = excluded.user_id,
			algorithm = excluded.algorithm,
			key_size = excluded.key_size,
			created_at_key = excluded.created_at_key,
			expires_at_key = excluded.expires_at_key,
			public_key_armored = excluded.public_key_armored,
			last_seen_at = excluded.last_seen_at`,
		id, NormalizeAddress(email), meta.KeyID, normalizeFingerprint(meta.Fingerprint), meta.UserID,
		meta.Algorithm, meta.KeySize, meta.CreatedAtKey, meta.ExpiresAtKey,
		armoredPublicKey, source, now, now,
	)
	return err
}

// GetSenderKeys returns cached public keys for an email address
func (s *Store) GetSenderKeys(email string) ([]*SenderKey, error) {
	rows, err := s.db.Query(`
		SELECT id, email, key_id, fingerprint, user_id, algorithm, key_size,
			created_at_key, expires_at_key, source, collected_at, last_seen_at,
			public_key_armored
		FROM pgp_sender_keys WHERE LOWER(email) = ?
		ORDER BY last_seen_at DESC`, NormalizeAddress(email),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return s.scanSenderKeys(rows)
}

// ListAllSenderKeys returns all cached sender keys
func (s *Store) ListAllSenderKeys() ([]*SenderKey, error) {
	rows, err := s.db.Query(`
		SELECT id, email, key_id, fingerprint, user_id, algorithm, key_size,
			created_at_key, expires_at_key, source, collected_at, last_seen_at,
			public_key_armored
		FROM pgp_sender_keys
		ORDER BY last_seen_at DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return s.scanSenderKeys(rows)
}

func (s *Store) scanSenderKeys(rows *sql.Rows) ([]*SenderKey, error) {
	var keys []*SenderKey
	for rows.Next() {
		sk := &SenderKey{}
		var createdAtKey, expiresAtKey sql.NullTime
		var armored string

		if err := rows.Scan(
			&sk.ID, &sk.Email, &sk.KeyID, &sk.Fingerprint, &sk.UserID,
			&sk.Algorithm, &sk.KeySize, &createdAtKey, &expiresAtKey,
			&sk.Source, &sk.CollectedAt, &sk.LastSeenAt, &armored,
		); err != nil {
			return nil, err
		}

		if createdAtKey.Valid {
			sk.CreatedAtKey = &createdAtKey.Time
		}
		if expiresAtKey.Valid {
			sk.ExpiresAtKey = &expiresAtKey.Time
		}

		// The key's own addresses come from the stored key material,
		// not the filing address, so rows cached before address
		// checking existed are still judged by what the key carries.
		if entities, parseErr := ParseArmoredKey(armored); parseErr == nil && len(entities) > 0 {
			sk.Emails = KeyEmails(entities[0])
		}
		sk.AddressMismatch = !KeyMatchesAddress(sk.Emails, sk.Email)
		sk.TrustedForAddress = sk.AddressMismatch &&
			s.IsKeyTrustedForAddress(sk.Email, sk.Fingerprint)

		keys = append(keys, sk)
	}
	return keys, rows.Err()
}

// DeleteSenderKey removes a cached sender key and revokes any trust
// decision recorded for the address it was filed under, so re-adding
// the same key later does not silently regain trust.
func (s *Store) DeleteSenderKey(id string) error {
	var email, fingerprint string
	err := s.db.QueryRow(
		"SELECT email, fingerprint FROM pgp_sender_keys WHERE id = ?", id,
	).Scan(&email, &fingerprint)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if _, err := s.db.Exec("DELETE FROM pgp_sender_keys WHERE id = ?", id); err != nil {
		return err
	}
	if email != "" {
		_ = s.UntrustKeyForAddress(email, fingerprint)
	}
	return nil
}

// GetSenderKeyArmored returns the armored public key for a sender key
func (s *Store) GetSenderKeyArmored(id string) (string, error) {
	var armored string
	err := s.db.QueryRow("SELECT public_key_armored FROM pgp_sender_keys WHERE id = ?", id).Scan(&armored)
	return armored, err
}

// GetSenderKeyArmoreds returns armored public keys for multiple email
// addresses (batch lookup for encryption). Only keys that may be
// encrypted to are returned: non-expired keys carrying the address,
// or mismatched keys the user explicitly trusted for that address. A
// key belonging to a different address is never returned silently.
func (s *Store) GetSenderKeyArmoreds(emails []string) (map[string]string, error) {
	result := make(map[string]string)
	for _, email := range emails {
		status, armored, err := s.bestRecipientKey(email)
		if err != nil {
			return nil, err
		}
		if status.Status == RecipientKeyOK || status.Status == RecipientKeyTrustedMismatch {
			result[email] = armored
		}
	}
	return result, nil
}

// ImportSenderKeyFromFile imports a recipient's public key from file content
func (s *Store) ImportSenderKeyFromFile(email string, keyData []byte) error {
	armoredPublicKey, _, err := ImportPublicKey(keyData)
	if err != nil {
		return fmt.Errorf("failed to import key: %w", err)
	}

	return s.CacheSenderKey(email, armoredPublicKey, "manual")
}

// ListKeyServers returns all configured key servers ordered by order_index
func (s *Store) ListKeyServers() ([]KeyServer, error) {
	rows, err := s.db.Query(`
		SELECT id, url, order_index FROM pgp_keyservers
		ORDER BY order_index, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var servers []KeyServer
	for rows.Next() {
		var ks KeyServer
		if err := rows.Scan(&ks.ID, &ks.URL, &ks.OrderIndex); err != nil {
			return nil, err
		}
		servers = append(servers, ks)
	}
	return servers, rows.Err()
}

// AddKeyServer inserts a new key server with the next order_index
func (s *Store) AddKeyServer(url string) error {
	if !strings.HasPrefix(url, "https://") {
		return fmt.Errorf("key server URL must start with https://")
	}

	// Get the next order_index
	var maxIdx int
	err := s.db.QueryRow("SELECT COALESCE(MAX(order_index), -1) FROM pgp_keyservers").Scan(&maxIdx)
	if err != nil {
		return err
	}

	_, err = s.db.Exec(
		"INSERT INTO pgp_keyservers (url, order_index) VALUES (?, ?)",
		url, maxIdx+1,
	)
	return err
}

// RemoveKeyServer deletes a key server by ID
func (s *Store) RemoveKeyServer(id int) error {
	_, err := s.db.Exec("DELETE FROM pgp_keyservers WHERE id = ?", id)
	return err
}

// GetSignPolicy returns the PGP signing policy for an account
func (s *Store) GetSignPolicy(accountID string) (string, error) {
	var policy string
	err := s.db.QueryRow(
		"SELECT pgp_sign_policy FROM accounts WHERE id = ?", accountID,
	).Scan(&policy)
	return policy, err
}

// SetSignPolicy updates the PGP signing policy for an account
func (s *Store) SetSignPolicy(accountID, policy string) error {
	_, err := s.db.Exec(
		"UPDATE accounts SET pgp_sign_policy = ? WHERE id = ?", policy, accountID,
	)
	return err
}

// GetEncryptPolicy returns the PGP encryption policy for an account
func (s *Store) GetEncryptPolicy(accountID string) (string, error) {
	var policy string
	err := s.db.QueryRow(
		"SELECT pgp_encrypt_policy FROM accounts WHERE id = ?", accountID,
	).Scan(&policy)
	return policy, err
}

// SetEncryptPolicy updates the PGP encryption policy for an account
func (s *Store) SetEncryptPolicy(accountID, policy string) error {
	_, err := s.db.Exec(
		"UPDATE accounts SET pgp_encrypt_policy = ? WHERE id = ?", policy, accountID,
	)
	return err
}

// ListKeyIDs returns the row IDs of an account's PGP keys. Account
// removal enumerates IDs this way — rather than via ListKeys — so a
// row whose other columns fail to scan cannot strand its private
// key in the keyring.
func (s *Store) ListKeyIDs(accountID string) ([]string, error) {
	rows, err := s.db.Query("SELECT id FROM pgp_keys WHERE account_id = ?", accountID)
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
