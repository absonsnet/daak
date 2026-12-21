package smime

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mozilla.org/pkcs7"
)

// makeRSACert returns a self-signed RSA certificate usable as a CMS key
// transport recipient.
func makeRSACert(t *testing.T) (*x509.Certificate, *rsa.PrivateKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:   big.NewInt(time.Now().UnixNano()),
		Subject:        pkix.Name{CommonName: "cms-recipient"},
		NotBefore:      time.Now().Add(-time.Hour),
		NotAfter:       time.Now().Add(time.Hour),
		KeyUsage:       x509.KeyUsageKeyEncipherment,
		EmailAddresses: []string{"self@example.test"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

// envelopedCipherOID digs the content-encryption algorithm OID out of DER
// EnvelopedData without relying on library internals.
func envelopedCipherOID(t *testing.T, der []byte) asn1.ObjectIdentifier {
	t.Helper()
	var ci struct {
		ContentType asn1.ObjectIdentifier
		Content     asn1.RawValue `asn1:"explicit,tag:0"`
	}
	if _, err := asn1.Unmarshal(der, &ci); err != nil {
		t.Fatalf("contentInfo: %v", err)
	}
	var ed struct {
		Version              int
		RecipientInfos       asn1.RawValue `asn1:"set"`
		EncryptedContentInfo struct {
			ContentType                asn1.ObjectIdentifier
			ContentEncryptionAlgorithm pkix.AlgorithmIdentifier
			EncryptedContent           asn1.RawValue `asn1:"tag:0,optional"`
		}
	}
	if _, err := asn1.Unmarshal(ci.Content.Bytes, &ed); err != nil {
		t.Fatalf("envelopedData: %v", err)
	}
	return ed.EncryptedContentInfo.ContentEncryptionAlgorithm.Algorithm
}

func decryptCMS(t *testing.T, der []byte, cert *x509.Certificate, key *rsa.PrivateKey) ([]byte, error) {
	t.Helper()
	p7, err := pkcs7.Parse(der)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return p7.Decrypt(cert, key)
}

// TestEncryptCMS_RoundTrip: both ciphers encrypt to the recipient and carry
// the OID they were asked for (upstream security item 21). New local drafts
// must be AES-256-GCM.
func TestEncryptCMS_RoundTrip(t *testing.T) {
	cert, key := makeRSACert(t)
	plain := []byte("draft body " + time.Now().String())
	cases := []struct {
		name string
		alg  int
		oid  asn1.ObjectIdentifier
	}{
		{"local draft GCM", localDraftCipher, pkcs7.OIDEncryptionAlgorithmAES256GCM},
		{"mail CBC", mailCipher, pkcs7.OIDEncryptionAlgorithmAES256CBC},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			der, err := encryptCMS(plain, []*x509.Certificate{cert}, tc.alg)
			if err != nil {
				t.Fatalf("encrypt: %v", err)
			}
			if got := envelopedCipherOID(t, der); !got.Equal(tc.oid) {
				t.Fatalf("cipher OID = %v, want %v", got, tc.oid)
			}
			out, err := decryptCMS(t, der, cert, key)
			if err != nil {
				t.Fatalf("decrypt: %v", err)
			}
			if !bytes.Equal(out, plain) {
				t.Fatalf("plaintext mismatch")
			}
		})
	}
}

// TestEncryptCMS_Tamper: a flipped ciphertext byte is caught by GCM — the
// integrity gap this item closes for locally stored drafts.
func TestEncryptCMS_Tamper(t *testing.T) {
	cert, key := makeRSACert(t)
	plain := bytes.Repeat([]byte("integrity matters. "), 20)

	gcm, err := encryptCMS(plain, []*x509.Certificate{cert}, localDraftCipher)
	if err != nil {
		t.Fatal(err)
	}
	mod := append([]byte(nil), gcm...)
	mod[len(mod)-5] ^= 0x01
	if _, err := decryptCMS(t, mod, cert, key); err == nil {
		t.Fatal("GCM accepted tampered ciphertext")
	}
}

// TestEncryptCMS_Concurrent: interleaved callers asking for different
// ciphers each get the cipher they asked for (run with -race).
func TestEncryptCMS_Concurrent(t *testing.T) {
	cert, key := makeRSACert(t)
	const n = 16
	type result struct {
		alg int
		der []byte
		err error
	}
	results := make([]result, 2*n)
	var wg sync.WaitGroup
	for i := 0; i < 2*n; i++ {
		alg := localDraftCipher
		if i%2 == 1 {
			alg = mailCipher
		}
		wg.Add(1)
		go func(i, alg int) {
			defer wg.Done()
			der, err := encryptCMS([]byte{byte(i)}, []*x509.Certificate{cert}, alg)
			results[i] = result{alg: alg, der: der, err: err}
		}(i, alg)
	}
	wg.Wait()
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("encrypt %d: %v", i, r.err)
		}
		want := pkcs7.OIDEncryptionAlgorithmAES256GCM
		if r.alg == mailCipher {
			want = pkcs7.OIDEncryptionAlgorithmAES256CBC
		}
		if got := envelopedCipherOID(t, r.der); !got.Equal(want) {
			t.Fatalf("call %d got cipher %v, want %v", i, got, want)
		}
		out, err := decryptCMS(t, r.der, cert, key)
		if err != nil || len(out) != 1 || out[0] != byte(i) {
			t.Fatalf("call %d decrypt = %v, %v", i, out, err)
		}
	}
}

// Old local-draft fixture: encrypted the pre-change way (pkcs7 v0.9,
// package-global set to AES-256-CBC, exactly as EncryptBytes did before
// item 21) for the certificate below. It must still decrypt after the
// move to GCM, or every existing local draft would be lost.
const oldCBCDraftKeyPEM = `-----BEGIN RSA PRIVATE KEY-----
MIIEowIBAAKCAQEAnW7BSqf86iPWTpG+dXcWYmdfpEoKoqMYGSDv+4+g1z9A6kXc
NxHlco3N9MwNFsmGJYp5ffKA2zCXBL7F3AcQFsKQBj+evvTCg5Dk+A4H5qb9AlaR
B8mrHw287ZPJma4R3Abj0oSKLKNauMd/BJ1amVPypIUYI/Su1gf+fO2SLkylbDO6
iJREBtoqcN8E5NkjL/imZHRpi1P7NSpcRtV78XNqoGe7xUqBvxzJKG6qqFcOgu26
1jSn8/D3f0Uygd5VS4vhkp5/ZxHIJeWmKy4cH2HC3R6FtJfsqwcoJ/IYVmJNofy/
7qM0VZY98SkUTCG+/vgeujnfbeFRnHqjSRUWBwIDAQABAoIBADEdM90UElGDU6DY
VAg2WjvhzxMkbDP32JVCUsvyr3VnTNupZr2hbijyN04G+JBi12BP1n4l0PBQtNRs
pbJyW6EWGrNwVphxKFu+MMh4LBvXfbgkhINe9W0vLoEZqXuxs+2mEp4C7k5lufBK
gIRSiMiryVdtFC5nb8Hi5ZBY11Fs56BgmZlh94yIhFXhdSg0P765TjJ05XEtfpwJ
h9QLvAGwI6J1aMjlpzdYwcqVY/RsjNqgYvFUSK6HNhqN06J6OOakJz7+UcZQGmE9
kxSHAu/f/ZHUDetOLR/G5p6L5UuWPUC4bIO7BBuM8ogmXEZHxSuFlvyd69+LUPng
KCYyWtkCgYEAzqj+O4P92IwSVCiXyZNuUU7nNZqRb0dhIClNhJriwbUODD3azkaJ
H/KrrvTG9X/KOiWhmj8cUNasGKQV+FzHFvgzw8MlwYHKuoGHk4OO2W0H6ewMipG6
xHw4WeM5d9zF8vr7k/A6yRS5hZ+n/voLoV/mpgsMg0Kv5DoF4vjfuv8CgYEAwwT9
8LwVVzumABw+gQiQgLFX5dOFO8MoUS61BVQxe4gAtSRzm2WR614rO6D7EpY8HXd1
CgMRYOB6/2BcFOJy9kS01I3Pamp0E6RBXtnBYyCzRHs59slv4uKsSuqk7uN7gDKG
X+KxKyUAh39Wy1NTTpGkcz3EvxX2EIT+a5qLzPkCgYAvcSIz/YAX50gJ4+u8jcjk
h42Sg7JhbmyAmpq+F2R4/ZyE+OozMoQmPmplVrIaB8UgBiWMKHLSqAWH/ptAkePu
hPo1NaaEPsyQdk3ucmQny9zmOZdDdGMA2leBYyV9O8SBnFaGxr5oDQbuAxHo+fQT
jtV/RsgPlg6VATD6wxFxdwKBgCjIPXZ/TpMsdR1myqdfLCDNdU0pe54wxJidhNt1
bNehbEx1L/vaNLacvbu9gWO0qSOcXIxYceTpbK9E7lyrslDPs2UTtsFRO67z1XvJ
W8ioCPUUM93o6A3xSwhro0wVpDj9193rYRNdrIupVHQ2m6A9kr9Ktn8jT47K0Q2d
hwi5AoGBALhHx37xXHp0yh5bX+7c/A2H155GyBEL24HAPpOQl43lTaddTbdJuMzq
Hzw40gx+06cXGtD59AlrO9wMfd8aOioBs7HBho+4AFvYSfE/DL2RTv6sMyM9RfKK
HpO2Pslc8ZCTdDYkPmzoaPeCHRE2P/OeMGjjrVRwF2v0TneWUrMe
-----END RSA PRIVATE KEY-----`

const oldCBCDraftCertPEM = `-----BEGIN CERTIFICATE-----
MIIC5TCCAc2gAwIBAgIDBnkyMA0GCSqGSIb3DQEBCwUAMBwxGjAYBgNVBAMTEW9s
ZC1kcmFmdC1maXh0dXJlMB4XDTI2MDEwMTAwMDAwMFoXDTM2MDEwMTAwMDAwMFow
HDEaMBgGA1UEAxMRb2xkLWRyYWZ0LWZpeHR1cmUwggEiMA0GCSqGSIb3DQEBAQUA
A4IBDwAwggEKAoIBAQCdbsFKp/zqI9ZOkb51dxZiZ1+kSgqioxgZIO/7j6DXP0Dq
Rdw3EeVyjc30zA0WyYYlinl98oDbMJcEvsXcBxAWwpAGP56+9MKDkOT4Dgfmpv0C
VpEHyasfDbztk8mZrhHcBuPShIoso1q4x38EnVqZU/KkhRgj9K7WB/587ZIuTKVs
M7qIlEQG2ipw3wTk2SMv+KZkdGmLU/s1KlxG1Xvxc2qgZ7vFSoG/HMkobqqoVw6C
7brWNKfz8Pd/RTKB3lVLi+GSnn9nEcgl5aYrLhwfYcLdHoW0l+yrBygn8hhWYk2h
/L/uozRVlj3xKRRMIb7++B66Od9t4VGceqNJFRYHAgMBAAGjMDAuMA4GA1UdDwEB
/wQEAwIFIDAcBgNVHREEFTATgRFzZWxmQGV4YW1wbGUudGVzdDANBgkqhkiG9w0B
AQsFAAOCAQEATg/YPaS0IQITxKkR1VKj+6z0rhPlN7DSkAjH6GDj3DfskphQ+vvP
+momsbM2t0foxdANf6EZ2BRUa3FPl+0X+HgfWvv3AgbFpi/YE2pxanPjg2XOmOju
YUvSHXRNQvMEN3XkxtjzhS/+/+x+sId2NNgtL5uFFAEXEYOHqeyyF0pyafjaew5c
1883/YFdBd/UXSj8kK/wv3Y14n5aY2zPME9ZV1Rzwhu7vVmD/CHlndwhzAdXiUVT
Gtcc17UwEwHqBPPSkaR8qCy9q0XkPsp8r0l9IE4s/ozF8brQP3f/lT77vAyprI7K
MrWToZ2hrD1s13Tu/eG7Hx/wtN/l8O91ng==
-----END CERTIFICATE-----`

const oldCBCDraftDERBase64 = `MIIBtwYJKoZIhvcNAQcDoIIBqDCCAaQCAQAxggE9MIIBOQIBADAjMBwxGjAYBgNVBAMTEW9sZC1k
cmFmdC1maXh0dXJlAgMGeTIwCwYJKoZIhvcNAQEBBIIBAIA+a44L/ui8tVTpbD7r6H0RdvdRpreV
F3c34C/t9t+TIn+J2Cqok+DkoGwgz6PwRgZ0ICziRmTpKlRSlmO9jaDZyfjVArmr7qbYtbonTMpw
xCf3pCABlwTUAaRGuWkiLfqKX9PLNkd/YFwDc5niIdLGm5mpXKr9JMNL5CjFYww+NouSnUkY5J9a
rob8guAmMgjXb5dpRGDvSKqnGSO7qfK9b32uLafhilr3CYwk/4SPidX8cLJyQOzLrIcfcDqr04uI
+gjFa8f4PvLaosyFaHqRhA5Y1KfPNwztAXzKwImIbEwrCFPvzY1qWvbgRSk0AAUiPiiOFGYX4NDR
LXmb7WQwXgYJKoZIhvcNAQcBMB0GCWCGSAFlAwQBKgQQVgRPAuy1PAJzBJc9eMKlAaAyBDBRVH2g
lIrOxw/Bbui+tk6bOIu20ysOsQHSx3ENAI3Xj+hXqXKZ97g5IvBMglwkDng=`

const oldCBCDraftPlaintext = "local draft body written before the GCM change"

func TestDecryptOldCBCLocalDraft(t *testing.T) {
	keyBlock, _ := pem.Decode([]byte(oldCBCDraftKeyPEM))
	if keyBlock == nil {
		t.Fatal("fixture key PEM did not decode")
	}
	key, err := x509.ParsePKCS1PrivateKey(keyBlock.Bytes)
	if err != nil {
		t.Fatalf("fixture key: %v", err)
	}
	certBlock, _ := pem.Decode([]byte(oldCBCDraftCertPEM))
	if certBlock == nil {
		t.Fatal("fixture cert PEM did not decode")
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		t.Fatalf("fixture cert: %v", err)
	}
	der, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(oldCBCDraftDERBase64, "\n", ""))
	if err != nil {
		t.Fatalf("fixture DER: %v", err)
	}
	if got := envelopedCipherOID(t, der); !got.Equal(pkcs7.OIDEncryptionAlgorithmAES256CBC) {
		t.Fatalf("fixture cipher OID = %v, want AES-256-CBC (fixture is not the old way)", got)
	}
	out, err := decryptCMS(t, der, cert, key)
	if err != nil {
		t.Fatalf("old CBC draft no longer decrypts: %v", err)
	}
	if string(out) != oldCBCDraftPlaintext {
		t.Fatalf("plaintext = %q, want %q", out, oldCBCDraftPlaintext)
	}
}
