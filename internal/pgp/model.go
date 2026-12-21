// Package pgp provides PGP/MIME signing, verification, encryption, and decryption for email messages
package pgp

import "time"

// SignatureStatus represents the PGP verification result
type SignatureStatus string

const (
	StatusNone       SignatureStatus = ""            // Not PGP
	StatusSigned     SignatureStatus = "signed"      // Valid signature, key carries the From address
	StatusInvalid    SignatureStatus = "invalid"     // Signature does not verify
	StatusUnknownKey SignatureStatus = "unknown_key" // Valid sig, no matching public key
	StatusExpiredKey SignatureStatus = "expired_key" // Valid sig, expired key
	StatusRevokedKey SignatureStatus = "revoked_key" // Valid sig, revoked key
	// StatusAddressMismatch: the signature is cryptographically valid
	// but the signing key does not carry the From address (or no From
	// is known to compare against), and the user has not trusted this
	// key for that address. Never shown as a clean verified signature.
	StatusAddressMismatch SignatureStatus = "address_mismatch"
	// StatusSignedTrustedMismatch: as above, but the user explicitly
	// trusted this key (by fingerprint) for the From address. Still a
	// distinct status, never plain "signed": the mismatch stays
	// visible, it just stops warning.
	StatusSignedTrustedMismatch SignatureStatus = "signed_trusted_mismatch"
)

// Key represents a user's imported PGP keypair
type Key struct {
	ID           string     `json:"id"`
	AccountID    string     `json:"accountId"`
	Email        string     `json:"email"`       // Address this row is filed under for its account
	Emails       []string   `json:"emails"`      // Every address in the key's user IDs, lower-cased and sorted
	KeyID        string     `json:"keyId"`       // 16-hex short key ID
	Fingerprint  string     `json:"fingerprint"` // 40-hex full fingerprint
	UserID       string     `json:"userId"`      // "Name <email>" from key
	Algorithm    string     `json:"algorithm"`
	KeySize      int        `json:"keySize"`
	CreatedAtKey *time.Time `json:"createdAtKey,omitempty"`
	ExpiresAtKey *time.Time `json:"expiresAtKey,omitempty"`
	IsDefault    bool       `json:"isDefault"`
	IsExpired    bool       `json:"isExpired"`  // Computed, not stored
	HasPrivate   bool       `json:"hasPrivate"` // Computed, not stored
	CreatedAt    time.Time  `json:"createdAt"`
}

// SenderKey represents a cached public key from a signed message sender or WKD lookup
type SenderKey struct {
	ID    string `json:"id"`
	Email string `json:"email"` // Address this row is filed under (queried/imported for)
	// Emails is every address in the key's own user IDs. When Email is
	// not among them the key belongs to a different address than the
	// one it is filed under (AddressMismatch) and it is only usable
	// for Email after the user trusts it for that address
	// (TrustedForAddress).
	Emails            []string   `json:"emails"`
	AddressMismatch   bool       `json:"addressMismatch"`
	TrustedForAddress bool       `json:"trustedForAddress"`
	KeyID             string     `json:"keyId"`
	Fingerprint       string     `json:"fingerprint"`
	UserID            string     `json:"userId"`
	Algorithm         string     `json:"algorithm"`
	KeySize           int        `json:"keySize"`
	CreatedAtKey      *time.Time `json:"createdAtKey,omitempty"`
	ExpiresAtKey      *time.Time `json:"expiresAtKey,omitempty"`
	Source            string     `json:"source"` // "message", "wkd", "manual"
	CollectedAt       time.Time  `json:"collectedAt"`
	LastSeenAt        time.Time  `json:"lastSeenAt"`
}

// SignatureResult holds the verification result for a message
type SignatureResult struct {
	Status SignatureStatus `json:"status"`
	// SignerEmail is the address the signing key carries that matches
	// From when one does, else the key's first (sorted) address.
	SignerEmail string `json:"signerEmail"`
	// SignerEmails is every address in the signing key's user IDs.
	SignerEmails []string `json:"signerEmails,omitempty"`
	SignerKeyID  string   `json:"signerKeyId"`
	// SignerFingerprint identifies the exact key, for trust decisions.
	SignerFingerprint string `json:"signerFingerprint,omitempty"`
	// FromEmail is the sender address the signer was checked against
	// (empty when none was known, which is itself a mismatch).
	FromEmail    string `json:"fromEmail,omitempty"`
	ErrorMessage string `json:"errorMessage,omitempty"`
}

// Recipient key statuses for encryption, per recipient address.
const (
	RecipientKeyOK              = "ok"               // Key carries the recipient address
	RecipientKeyMissing         = "missing"          // No usable key cached
	RecipientKeyAddressMismatch = "address_mismatch" // Key belongs to another address, not trusted for this one
	RecipientKeyTrustedMismatch = "trusted_mismatch" // Key belongs to another address, trusted for this one
	RecipientKeyExpired         = "expired"          // Only an expired key is cached
)

// RecipientKeyStatus describes the best cached PGP key for one
// recipient address and whether it may be used to encrypt to them.
type RecipientKeyStatus struct {
	Email       string   `json:"email"`
	Status      string   `json:"status"`
	KeyEmails   []string `json:"keyEmails,omitempty"` // Addresses in the key's user IDs
	KeyID       string   `json:"keyId,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	Trusted     bool     `json:"trusted,omitempty"` // Explicitly trusted for Email despite mismatch
}

// AddressTrust is one explicit user decision trusting a key, by
// fingerprint, for one address it does not carry.
type AddressTrust struct {
	Email       string    `json:"email"`
	Fingerprint string    `json:"fingerprint"`
	TrustedAt   time.Time `json:"trustedAt"`
}

// KeyServer represents an HKP key server entry
type KeyServer struct {
	ID         int    `json:"id"`
	URL        string `json:"url"`
	OrderIndex int    `json:"orderIndex"`
}

// ImportResult holds the result of a PGP key import
type ImportResult struct {
	Key         *Key `json:"key"`
	HasPrivate  bool `json:"hasPrivate"`
	SubkeyCount int  `json:"subkeyCount"`
}
