// Package crypto provides encryption utilities for secure credential storage
package crypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/crypto/pbkdf2"
)

const (
	// keyFileName is the name of the file storing the encryption key
	keyFileName = "device.key"

	// saltSize is the size of the legacy salt in bytes
	saltSize = 32

	// keySize is the size of the encryption key in bytes (AES-256)
	keySize = 32

	// pbkdf2Iterations is the number of PBKDF2 iterations used by the
	// legacy key derivation (kept only to decrypt old values)
	pbkdf2Iterations = 100000
)

// keyFileMagic prefixes the current key-file format:
//
//	magic || random key                       (migration complete)
//	magic || random key || legacy salt ||
//	         legacy stored key                (migration pending)
//
// The pre-fix format had no magic: it was salt || derived key, where the
// key was derived from guessable machine metadata (hostname, username,
// uid). Anyone who learnt the salt could re-derive it. The current key
// is 32 bytes from crypto/rand and is not derivable from anything.
//
// While migration is pending the legacy salt and the key bytes the old
// file stored are retained so values encrypted under the old scheme can
// still be decrypted and re-encrypted (see Encryptor.Reencrypt). They
// sit in the same 0600 file as the new key, so retaining them adds no
// exposure beyond compromise of that file itself; CompleteLegacyMigration
// drops them once every stored value has been re-encrypted.
var keyFileMagic = []byte("DAAKKEY2")

// Encryptor provides AES-256-GCM encryption/decryption with a random
// per-install key. legacyKeys holds the pre-fix derived keys, kept only
// so values encrypted by the old scheme still decrypt until they are
// re-encrypted; Encrypt always uses the random key.
type Encryptor struct {
	key        []byte
	legacyKeys [][]byte
	keyPath    string
	// legacyPending is true while the key file still retains the legacy
	// salt and stored key, i.e. re-encryption has not been confirmed
	// complete by the caller.
	legacyPending bool
}

// NewEncryptor creates a new Encryptor using a random per-install key
// stored in the data directory.
//
// Upgrade path from the pre-fix scheme: if the key file still holds the
// old salt || derived-key format, a fresh random key is generated and
// the file is rewritten (atomically) in the pending-migration format
// before this function returns, so the new key is durable before any
// value is encrypted under it and a crash at any point leaves either
// the intact old file or a file holding both the new key and everything
// needed to decrypt old values. The caller must then re-encrypt stored
// values (Reencrypt) and call CompleteLegacyMigration.
func NewEncryptor(dataDir string) (*Encryptor, error) {
	keyPath := filepath.Join(dataDir, keyFileName)

	data, err := os.ReadFile(keyPath)
	switch {
	case err == nil:
		return loadKeyFile(keyPath, data)
	case errors.Is(err, fs.ErrNotExist):
		return createKeyFile(keyPath)
	default:
		return nil, fmt.Errorf("failed to read key file: %w", err)
	}
}

// loadKeyFile parses an existing key file in either the current or the
// pre-fix format.
func loadKeyFile(keyPath string, data []byte) (*Encryptor, error) {
	if bytes.HasPrefix(data, keyFileMagic) {
		rest := data[len(keyFileMagic):]
		switch len(rest) {
		case keySize:
			return &Encryptor{key: rest, keyPath: keyPath}, nil
		case keySize + saltSize + keySize:
			key := rest[:keySize]
			salt := rest[keySize : keySize+saltSize]
			stored := rest[keySize+saltSize:]
			return &Encryptor{
				key:           key,
				legacyKeys:    legacyKeyCandidates(salt, stored),
				keyPath:       keyPath,
				legacyPending: true,
			}, nil
		default:
			return nil, fmt.Errorf("key file %s is corrupt (unexpected length %d); refusing to overwrite it", keyPath, len(data))
		}
	}

	if len(data) == saltSize+keySize {
		// Pre-fix format: salt || derived key. Generate the random key
		// and rewrite the file in pending-migration format first, so a
		// crash cannot strand values encrypted under a key that was
		// never persisted, and old values stay decryptable throughout.
		salt := data[:saltSize]
		stored := data[saltSize:]
		key, err := randomKey()
		if err != nil {
			return nil, err
		}
		pending := make([]byte, 0, len(keyFileMagic)+keySize+saltSize+keySize)
		pending = append(pending, keyFileMagic...)
		pending = append(pending, key...)
		pending = append(pending, salt...)
		pending = append(pending, stored...)
		if err := writeKeyFileAtomically(keyPath, pending); err != nil {
			return nil, fmt.Errorf("failed to rewrite key file for migration: %w", err)
		}
		return &Encryptor{
			key:           key,
			legacyKeys:    legacyKeyCandidates(salt, stored),
			keyPath:       keyPath,
			legacyPending: true,
		}, nil
	}

	// An unrecognised file must never be silently overwritten: it may be
	// the only copy of the key material for stored credentials.
	return nil, fmt.Errorf("key file %s is corrupt (unexpected length %d); refusing to overwrite it", keyPath, len(data))
}

// createKeyFile generates a fresh random key for a new install.
func createKeyFile(keyPath string) (*Encryptor, error) {
	key, err := randomKey()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0700); err != nil {
		return nil, fmt.Errorf("failed to create key directory: %w", err)
	}
	contents := make([]byte, 0, len(keyFileMagic)+keySize)
	contents = append(contents, keyFileMagic...)
	contents = append(contents, key...)
	if err := writeKeyFileAtomically(keyPath, contents); err != nil {
		return nil, fmt.Errorf("failed to write key file: %w", err)
	}
	return &Encryptor{key: key, keyPath: keyPath}, nil
}

func randomKey() ([]byte, error) {
	key := make([]byte, keySize)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("failed to generate encryption key: %w", err)
	}
	return key, nil
}

// legacyKeyCandidates returns every key an old value might have been
// encrypted under: the current-prefix derivation, the pre-rename
// derivation (see legacy.go), and the key bytes the old file stored.
// The stored bytes matter when the machine metadata has changed since
// the value was encrypted (new hostname or username), in which case
// re-derivation alone would fail even though the old file held the key.
func legacyKeyCandidates(salt, stored []byte) [][]byte {
	candidates := [][]byte{deriveKey(salt), legacyDeriveKey(salt)}
	for _, candidate := range candidates {
		if bytes.Equal(candidate, stored) {
			return candidates
		}
	}
	storedCopy := make([]byte, len(stored))
	copy(storedCopy, stored)
	return append(candidates, storedCopy)
}

// HasLegacyKey reports whether values encrypted under the pre-fix
// scheme may still exist and need re-encryption.
func (e *Encryptor) HasLegacyKey() bool {
	return e.legacyPending
}

// CompleteLegacyMigration drops the legacy salt and stored key from the
// key file. Call it only after every stored value has been re-encrypted
// under the random key and that update is durable; until then the
// legacy material must stay so a crash cannot lose credentials. After
// completion, values still encrypted under the old scheme (for example
// in an old database backup) can no longer be decrypted by this
// install, which is the point of the migration.
func (e *Encryptor) CompleteLegacyMigration() error {
	if !e.legacyPending {
		return nil
	}
	contents := make([]byte, 0, len(keyFileMagic)+keySize)
	contents = append(contents, keyFileMagic...)
	contents = append(contents, e.key...)
	if err := writeKeyFileAtomically(e.keyPath, contents); err != nil {
		return fmt.Errorf("failed to finalise key file after migration: %w", err)
	}
	e.legacyKeys = nil
	e.legacyPending = false
	return nil
}

// writeKeyFileAtomically writes the key file via a temporary file in the
// same directory, fsync, and rename, so a crash leaves either the old
// or the new contents, never a torn file. Permissions are 0600.
func writeKeyFileAtomically(keyPath string, contents []byte) error {
	dir := filepath.Dir(keyPath)
	tmp, err := os.CreateTemp(dir, ".device.key.tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(contents); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, keyPath); err != nil {
		return err
	}
	// Best-effort directory fsync so the rename itself is durable.
	// Unsupported on some platforms; the rename is still atomic there.
	if dirFile, err := os.Open(dir); err == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
	return nil
}

// deriveKey derives the pre-fix encryption key from salt and
// machine-specific data. Retained only to decrypt values encrypted
// before the random-key migration; never used for new encryption.
func deriveKey(salt []byte) []byte {
	return deriveKeyWithPrefix(salt, "daak")
}

// deriveKeyWithPrefix derives a legacy encryption key from salt,
// machine-specific data, and the given derivation prefix. The machine
// data (hostname, username, uid) is guessable, which is why this scheme
// was replaced; it remains only as a decryption path for old values.
func deriveKeyWithPrefix(salt []byte, prefix string) []byte {
	hostname, _ := os.Hostname()
	username := os.Getenv("USER")
	if username == "" {
		username = os.Getenv("USERNAME")
	}

	machineData := fmt.Sprintf("%s:%s:%s:%d", prefix, hostname, username, os.Getuid())

	return pbkdf2.Key([]byte(machineData), salt, pbkdf2Iterations, keySize, sha256.New)
}

// Encrypt encrypts plaintext using AES-256-GCM under the random key.
// Returns base64-encoded ciphertext (nonce prepended).
func (e *Encryptor) Encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	return encryptWithKey(e.key, plaintext)
}

func encryptWithKey(key []byte, plaintext string) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("failed to create cipher: %w", err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("failed to create GCM: %w", err)
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("failed to generate nonce: %w", err)
	}

	ciphertext := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

// Decrypt decrypts base64-encoded ciphertext (with prepended nonce).
// Values encrypted under the pre-fix scheme are decrypted with a legacy
// key when the random key fails, for as long as migration is pending.
func (e *Encryptor) Decrypt(ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}

	data, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", fmt.Errorf("failed to decode ciphertext: %w", err)
	}

	plaintext, err := decryptWithKey(data, e.key)
	if err == nil {
		return plaintext, nil
	}
	for _, legacyKey := range e.legacyKeys {
		if plaintext, legacyErr := decryptWithKey(data, legacyKey); legacyErr == nil {
			return plaintext, nil
		}
	}
	return "", fmt.Errorf("failed to decrypt: %w", err)
}

// Reencrypt returns ciphertext re-encrypted under the random key when it
// was encrypted under a legacy key. The second result reports whether
// the value changed: false means it already uses the random key (or is
// empty) and the returned string is the input unchanged. An error means
// no known key could decrypt the value; the caller must leave it
// untouched and must not complete the migration, so a later start can
// retry (for example after the original machine metadata is restored).
func (e *Encryptor) Reencrypt(ciphertext string) (string, bool, error) {
	if ciphertext == "" {
		return ciphertext, false, nil
	}

	data, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", false, fmt.Errorf("failed to decode ciphertext: %w", err)
	}
	if _, err := decryptWithKey(data, e.key); err == nil {
		return ciphertext, false, nil
	}
	for _, legacyKey := range e.legacyKeys {
		plaintext, legacyErr := decryptWithKey(data, legacyKey)
		if legacyErr != nil {
			continue
		}
		reencrypted, err := encryptWithKey(e.key, plaintext)
		if err != nil {
			return "", false, err
		}
		return reencrypted, true, nil
	}
	return "", false, fmt.Errorf("value does not decrypt with the current or any legacy key")
}

// decryptWithKey decrypts raw (already base64-decoded) ciphertext with
// the given key. The nonce is prepended to the ciphertext.
func decryptWithKey(data, key []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("failed to create cipher: %w", err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("failed to create GCM: %w", err)
	}

	nonceSize := gcm.NonceSize()
	if len(data) < nonceSize {
		return "", fmt.Errorf("ciphertext too short")
	}

	nonce, ciphertextBytes := data[:nonceSize], data[nonceSize:]

	plaintext, err := gcm.Open(nil, nonce, ciphertextBytes, nil)
	if err != nil {
		return "", fmt.Errorf("failed to decrypt: %w", err)
	}

	return string(plaintext), nil
}
