package crypto

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestNewEncryptor(t *testing.T) {
	dir := t.TempDir()
	enc, err := NewEncryptor(dir)
	if err != nil {
		t.Fatalf("NewEncryptor failed: %v", err)
	}
	if enc == nil {
		t.Fatal("expected non-nil encryptor")
	}
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	enc, err := NewEncryptor(t.TempDir())
	if err != nil {
		t.Fatalf("NewEncryptor failed: %v", err)
	}

	plaintext := "hello world"
	ciphertext, err := enc.Encrypt(plaintext)
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}
	if ciphertext == "" {
		t.Fatal("expected non-empty ciphertext")
	}
	if ciphertext == plaintext {
		t.Fatal("ciphertext should differ from plaintext")
	}

	decrypted, err := enc.Decrypt(ciphertext)
	if err != nil {
		t.Fatalf("Decrypt failed: %v", err)
	}
	if decrypted != plaintext {
		t.Fatalf("expected %q, got %q", plaintext, decrypted)
	}
}

func TestEncryptDecryptEmpty(t *testing.T) {
	enc, err := NewEncryptor(t.TempDir())
	if err != nil {
		t.Fatalf("NewEncryptor failed: %v", err)
	}

	ciphertext, err := enc.Encrypt("")
	if err != nil {
		t.Fatalf("Encrypt empty failed: %v", err)
	}
	if ciphertext != "" {
		t.Fatalf("expected empty ciphertext, got %q", ciphertext)
	}

	decrypted, err := enc.Decrypt("")
	if err != nil {
		t.Fatalf("Decrypt empty failed: %v", err)
	}
	if decrypted != "" {
		t.Fatalf("expected empty decrypted, got %q", decrypted)
	}
}

func TestDecryptInvalidBase64(t *testing.T) {
	enc, err := NewEncryptor(t.TempDir())
	if err != nil {
		t.Fatalf("NewEncryptor failed: %v", err)
	}

	_, err = enc.Decrypt("not-base64!!!")
	if err == nil {
		t.Fatal("expected error for invalid base64")
	}
}

func TestDecryptTamperedCiphertext(t *testing.T) {
	enc, err := NewEncryptor(t.TempDir())
	if err != nil {
		t.Fatalf("NewEncryptor failed: %v", err)
	}

	ciphertext, err := enc.Encrypt("secret data")
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}

	// Decode, tamper, re-encode
	data, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		t.Fatalf("base64 decode failed: %v", err)
	}
	// Flip a byte near the end (in the ciphertext portion, not the nonce)
	data[len(data)-1] ^= 0xFF
	tampered := base64.StdEncoding.EncodeToString(data)

	_, err = enc.Decrypt(tampered)
	if err == nil {
		t.Fatal("expected error for tampered ciphertext")
	}
}

func TestEncryptProducesDifferentCiphertexts(t *testing.T) {
	enc, err := NewEncryptor(t.TempDir())
	if err != nil {
		t.Fatalf("NewEncryptor failed: %v", err)
	}

	plaintext := "same input"
	ct1, err := enc.Encrypt(plaintext)
	if err != nil {
		t.Fatalf("first Encrypt failed: %v", err)
	}
	ct2, err := enc.Encrypt(plaintext)
	if err != nil {
		t.Fatalf("second Encrypt failed: %v", err)
	}

	if ct1 == ct2 {
		t.Fatal("expected different ciphertexts due to random nonce")
	}
}

// TestDecryptLegacyCiphertext simulates a pre-fix install whose value
// was encrypted under the pre-rename derivation: the key file holds a
// salt plus the derived key. NewEncryptor must still decrypt that
// value, encrypt new values under a random key that no derivation from
// the salt reproduces, support re-encryption, and drop the legacy
// material from the key file once migration completes.
func TestDecryptLegacyCiphertext(t *testing.T) {
	dir := t.TempDir()

	salt := make([]byte, saltSize)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		t.Fatal(err)
	}
	legacyKey := legacyDeriveKey(salt)
	keyData := make([]byte, saltSize+keySize)
	copy(keyData[:saltSize], salt)
	copy(keyData[saltSize:], legacyKey)
	if err := os.WriteFile(filepath.Join(dir, keyFileName), keyData, 0600); err != nil {
		t.Fatal(err)
	}

	// Encrypt a value the way the old build would have.
	legacyEnc := &Encryptor{key: legacyKey}
	oldCiphertext, err := legacyEnc.Encrypt("old secret")
	if err != nil {
		t.Fatalf("legacy Encrypt failed: %v", err)
	}

	enc, err := NewEncryptor(dir)
	if err != nil {
		t.Fatalf("NewEncryptor failed: %v", err)
	}
	if !enc.HasLegacyKey() {
		t.Error("expected legacy migration to be pending")
	}
	// The new key must not be derivable from the salt and machine data.
	if bytes.Equal(enc.key, deriveKey(salt)) || bytes.Equal(enc.key, legacyKey) {
		t.Error("new key is still derived from machine metadata")
	}
	decrypted, err := enc.Decrypt(oldCiphertext)
	if err != nil {
		t.Fatalf("Decrypt of legacy ciphertext failed: %v", err)
	}
	if decrypted != "old secret" {
		t.Fatalf("expected %q, got %q", "old secret", decrypted)
	}

	// Re-encryption moves the value onto the random key.
	reencrypted, changed, err := enc.Reencrypt(oldCiphertext)
	if err != nil {
		t.Fatalf("Reencrypt failed: %v", err)
	}
	if !changed {
		t.Error("expected Reencrypt to report a change")
	}
	if _, changed, err := enc.Reencrypt(reencrypted); err != nil || changed {
		t.Errorf("Reencrypt of migrated value: changed=%v err=%v, want no change", changed, err)
	}

	// New values encrypt under the random key and round-trip.
	newCiphertext, err := enc.Encrypt("new secret")
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}

	// Completing migration drops the salt and legacy key from disk;
	// migrated and new values still decrypt, the old ciphertext no
	// longer does, and a fresh load sees the same random key.
	if err := enc.CompleteLegacyMigration(); err != nil {
		t.Fatalf("CompleteLegacyMigration failed: %v", err)
	}
	stored, err := os.ReadFile(filepath.Join(dir, keyFileName))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, salt) {
		t.Error("key file still contains the legacy salt after migration")
	}
	if bytes.Contains(stored, legacyKey) {
		t.Error("key file still contains the legacy derived key after migration")
	}
	if _, err := enc.Decrypt(oldCiphertext); err == nil {
		t.Error("old ciphertext still decrypts after migration completed")
	}
	for _, ciphertext := range []string{reencrypted, newCiphertext} {
		decrypted, err := enc.Decrypt(ciphertext)
		if err != nil {
			t.Fatalf("Decrypt after migration failed: %v", err)
		}
		if decrypted != "old secret" && decrypted != "new secret" {
			t.Fatalf("unexpected plaintext %q", decrypted)
		}
	}

	reloaded, err := NewEncryptor(dir)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if reloaded.HasLegacyKey() {
		t.Error("legacy migration still pending after completion and reload")
	}
	if !bytes.Equal(reloaded.key, enc.key) {
		t.Error("random key changed across reload")
	}
}

// TestFreshInstallsGetDifferentRandomKeys: two new installs must not
// share a key, and neither key may be the machine-derived one.
func TestFreshInstallsGetDifferentRandomKeys(t *testing.T) {
	first, err := NewEncryptor(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewEncryptor(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first.key, second.key) {
		t.Error("two fresh installs got the same key")
	}
	if first.HasLegacyKey() || second.HasLegacyKey() {
		t.Error("fresh install should not have a legacy key")
	}
}

// TestPendingMigrationSurvivesRestart simulates a crash after the key
// file was rewritten in pending format but before stored values were
// re-encrypted: the next load must still decrypt old values and keep
// the same random key.
func TestPendingMigrationSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	salt := make([]byte, saltSize)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		t.Fatal(err)
	}
	oldKey := deriveKey(salt)
	keyData := make([]byte, saltSize+keySize)
	copy(keyData[:saltSize], salt)
	copy(keyData[saltSize:], oldKey)
	if err := os.WriteFile(filepath.Join(dir, keyFileName), keyData, 0600); err != nil {
		t.Fatal(err)
	}
	oldEnc := &Encryptor{key: oldKey}
	oldCiphertext, err := oldEnc.Encrypt("stored password")
	if err != nil {
		t.Fatal(err)
	}

	first, err := NewEncryptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	// "Crash" here: no re-encryption, no completion.
	second, err := NewEncryptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !second.HasLegacyKey() {
		t.Error("pending migration lost across restart")
	}
	if !bytes.Equal(first.key, second.key) {
		t.Error("random key changed across restart during pending migration")
	}
	decrypted, err := second.Decrypt(oldCiphertext)
	if err != nil || decrypted != "stored password" {
		t.Errorf("Decrypt after restart = %q, %v", decrypted, err)
	}
}

// TestStoredKeyBytesDecryptAfterMachineChange: if the hostname or
// username changed since a value was encrypted, re-derivation fails but
// the key bytes stored in the old file still decrypt it.
func TestStoredKeyBytesDecryptAfterMachineChange(t *testing.T) {
	dir := t.TempDir()
	salt := make([]byte, saltSize)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		t.Fatal(err)
	}
	// A key no current derivation reproduces.
	storedKey := make([]byte, keySize)
	if _, err := io.ReadFull(rand.Reader, storedKey); err != nil {
		t.Fatal(err)
	}
	keyData := make([]byte, saltSize+keySize)
	copy(keyData[:saltSize], salt)
	copy(keyData[saltSize:], storedKey)
	if err := os.WriteFile(filepath.Join(dir, keyFileName), keyData, 0600); err != nil {
		t.Fatal(err)
	}
	oldEnc := &Encryptor{key: storedKey}
	oldCiphertext, err := oldEnc.Encrypt("password from old hostname")
	if err != nil {
		t.Fatal(err)
	}

	enc, err := NewEncryptor(dir)
	if err != nil {
		t.Fatal(err)
	}
	decrypted, err := enc.Decrypt(oldCiphertext)
	if err != nil || decrypted != "password from old hostname" {
		t.Errorf("Decrypt via stored key bytes = %q, %v", decrypted, err)
	}
}

// TestCorruptKeyFileIsNotOverwritten: an unrecognised key file must be
// reported, never silently replaced (it may hold the only key material
// for stored credentials).
func TestCorruptKeyFileIsNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, keyFileName)
	if err := os.WriteFile(path, []byte("not a key file"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewEncryptor(dir); err == nil {
		t.Fatal("expected error for corrupt key file")
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(stored) != "not a key file" {
		t.Error("corrupt key file was overwritten")
	}
}

// TestKeyFilePermissions: the random key file is owner-only.
func TestKeyFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions do not apply on Windows")
	}
	dir := t.TempDir()
	if _, err := NewEncryptor(dir); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, keyFileName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("key file permissions = %o, want 600", info.Mode().Perm())
	}
}
