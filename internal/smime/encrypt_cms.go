package smime

import (
	"crypto/rsa"
	"crypto/x509"
	"fmt"
	"sync"

	"go.mozilla.org/pkcs7"
)

// Content ciphers for CMS EnvelopedData (upstream security item 21).
const (
	// localDraftCipher protects draft bodies stored in Daak's own database.
	// Only Daak's decryptor ever reads these blobs, so the library's GCM
	// encoding (GCM inside plain EnvelopedData rather than RFC 5083
	// AuthEnvelopedData) is fine here and buys integrity protection that
	// CBC lacks. Decryption takes the cipher from the blob, so drafts
	// written with CBC before this change stay readable.
	localDraftCipher = pkcs7.EncryptionAlgorithmAES256GCM

	// mailCipher is used for outgoing mail and for drafts synced to IMAP,
	// which other clients may open. AES-256-CBC is the interoperable
	// choice; standard AES-GCM for S/MIME needs AuthEnvelopedData, which
	// the pkcs7 library cannot build or parse.
	mailCipher = pkcs7.EncryptionAlgorithmAES256CBC
)

// encryptMu serialises every pkcs7.Encrypt call. The library selects the
// content cipher through the package-global ContentEncryptionAlgorithm and
// reads it during the call, so set-then-encrypt must be atomic now that two
// sites want different ciphers.
var encryptMu sync.Mutex

// encryptCMS encrypts content to the given recipient certificates with the
// requested content cipher and returns DER EnvelopedData.
func encryptCMS(content []byte, recipients []*x509.Certificate, alg int) ([]byte, error) {
	// The pkcs7 library only supports RSA key transport and panics on
	// any other recipient key type (for example an ECDSA certificate).
	// Refuse cleanly instead of crashing the send path.
	for _, recipient := range recipients {
		if _, ok := recipient.PublicKey.(*rsa.PublicKey); !ok {
			return nil, fmt.Errorf("unsupported recipient certificate key type %T: only RSA certificates can be used for S/MIME encryption", recipient.PublicKey)
		}
	}
	encryptMu.Lock()
	defer encryptMu.Unlock()
	pkcs7.ContentEncryptionAlgorithm = alg
	return pkcs7.Encrypt(content, recipients)
}
