package app

// Send security must fail closed (upstream #539 item 5): when the
// user asked for signing or encryption — per-message toggle or an
// "always" account policy — and it cannot be done (no certificate or
// key, expired certificate or key, missing private key, missing
// recipient certificate or key), the send fails with a clear error
// and nothing is transmitted in plaintext. The composer/queue paths
// surface the failure before anything is queued, and a failure at
// dispatch keeps the draft and the Outbox row.

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/absonsnet/daak/internal/credentials"
	"github.com/absonsnet/daak/internal/logging"
	"github.com/absonsnet/daak/internal/pgp"
	"github.com/absonsnet/daak/internal/sendqueue"
	"github.com/absonsnet/daak/internal/smime"
	"github.com/absonsnet/daak/internal/smtp"
)

// wireSendSecurity gives the harness real signers/encryptors backed by
// a real credential store (the harness leaves them nil).
func wireSendSecurity(t *testing.T, h *sendQueueTestHarness) *credentials.Store {
	t.Helper()
	credStore, err := credentials.NewStore(h.db.DB, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	log := logging.WithComponent("test")
	ops := h.svc.ops
	ops.credStore = credStore
	ops.smimeSigner = smime.NewSigner(ops.smimeStore, credStore, log)
	ops.smimeEncryptor = smime.NewEncryptor(ops.smimeStore, credStore, log)
	ops.pgpSigner = pgp.NewSigner(ops.pgpStore, credStore, log)
	ops.pgpEncryptor = pgp.NewEncryptor(ops.pgpStore, credStore, log)
	return credStore
}

// installSendSMIMECert stores a self-signed certificate for email and,
// when withPrivateKey, its private key. Returns the certificate PEM.
func installSendSMIMECert(t *testing.T, h *sendQueueTestHarness, credStore *credentials.Store, email string, isDefault, withPrivateKey bool, notBefore, notAfter time.Time) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:   big.NewInt(time.Now().UnixNano()),
		Subject:        pkix.Name{CommonName: email},
		NotBefore:      notBefore,
		NotAfter:       notAfter,
		EmailAddresses: []string{email},
		KeyUsage:       x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	cert := &smime.Certificate{
		AccountID:    "acc-1",
		Email:        email,
		Subject:      email,
		Issuer:       email,
		SerialNumber: template.SerialNumber.String(),
		Fingerprint:  "fp-" + email + "-" + template.SerialNumber.String(),
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		IsDefault:    isDefault,
	}
	if err := h.svc.ops.smimeStore.SaveCertificate(cert, certPEM); err != nil {
		t.Fatal(err)
	}
	if withPrivateKey {
		privDER, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		privPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER})
		if err := credStore.SetSMIMEPrivateKey(cert.ID, privPEM); err != nil {
			t.Fatal(err)
		}
	}
	return certPEM
}

func validCertWindow() (time.Time, time.Time) {
	return time.Now().Add(-time.Hour), time.Now().Add(24 * time.Hour)
}

// installSendPGPKey stores a PGP key for email and, when
// withPrivateKey, its private key. Returns the public armored key.
func installSendPGPKey(t *testing.T, h *sendQueueTestHarness, credStore *credentials.Store, email string, isDefault, withPrivateKey bool) string {
	t.Helper()
	entity, err := openpgp.NewEntity("Me", "test", email, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, ident := range entity.Identities {
		if ident.SelfSignature != nil {
			ident.SelfSignature.KeyLifetimeSecs = nil
		}
	}
	pubArmored, err := pgp.ArmorPublicKey(entity)
	if err != nil {
		t.Fatal(err)
	}
	key := pgp.ExtractKeyMetadata(entity)
	key.AccountID = "acc-1"
	key.IsDefault = isDefault
	if err := h.svc.ops.pgpStore.SaveKey(key, pubArmored); err != nil {
		t.Fatal(err)
	}
	if withPrivateKey {
		privArmored, err := pgp.ArmorPrivateKey(entity)
		if err != nil {
			t.Fatal(err)
		}
		if err := credStore.SetPGPPrivateKey(key.ID, []byte(privArmored)); err != nil {
			t.Fatal(err)
		}
	}
	return pubArmored
}

func directSend(t *testing.T, h *sendQueueTestHarness, msg smtp.ComposeMessage) error {
	t.Helper()
	_, err, _ := h.svc.ops.sendMessageWithHook(context.Background(), "acc-1", msg, nil, nil)
	return err
}

// Every per-message toggle, with no certificate or key at all, must
// fail the send instead of silently sending in plaintext.
func TestSendFailsWhenRequestedSecurityUnavailable(t *testing.T) {
	cases := []struct {
		name  string
		apply func(*smtp.ComposeMessage)
		want  string
	}{
		{"smime sign", func(m *smtp.ComposeMessage) { m.SignMessage = true }, "S/MIME signing"},
		{"smime encrypt", func(m *smtp.ComposeMessage) { m.EncryptMessage = true }, "S/MIME encryption"},
		{"pgp sign", func(m *smtp.ComposeMessage) { m.PGPSignMessage = true }, "PGP signing"},
		{"pgp encrypt", func(m *smtp.ComposeMessage) { m.PGPEncryptMessage = true }, "PGP encryption"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newSendQueueTestHarness(t)
			wireSendSecurity(t, h)
			msg := testComposeMessage()
			tc.apply(&msg)
			err := directSend(t, h, msg)
			if err == nil {
				t.Fatalf("send with %s requested but unavailable succeeded; sent %d", tc.name, len(h.sent))
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "not sent") {
				t.Fatalf("error %q does not clearly name %s failure", err, tc.want)
			}
			if len(h.sent) != 0 {
				t.Fatalf("sent %d plaintext messages, want 0", len(h.sent))
			}
		})
	}
}

// An "always" policy is a standing request: with no usable
// certificate or key the send must fail even when the per-message
// toggle is off.
func TestSendFailsWhenAlwaysPolicyUnavailable(t *testing.T) {
	cases := []struct {
		name string
		set  func(t *testing.T, h *sendQueueTestHarness)
		want string
	}{
		{"smime sign always", func(t *testing.T, h *sendQueueTestHarness) {
			if err := h.svc.ops.smimeStore.SetSignPolicy("acc-1", "always"); err != nil {
				t.Fatal(err)
			}
		}, "S/MIME signing"},
		{"smime encrypt always", func(t *testing.T, h *sendQueueTestHarness) {
			if err := h.svc.ops.smimeStore.SetEncryptPolicy("acc-1", "always"); err != nil {
				t.Fatal(err)
			}
		}, "S/MIME encryption"},
		{"pgp sign always", func(t *testing.T, h *sendQueueTestHarness) {
			if err := h.svc.ops.pgpStore.SetSignPolicy("acc-1", "always"); err != nil {
				t.Fatal(err)
			}
		}, "PGP signing"},
		{"pgp encrypt always", func(t *testing.T, h *sendQueueTestHarness) {
			if err := h.svc.ops.pgpStore.SetEncryptPolicy("acc-1", "always"); err != nil {
				t.Fatal(err)
			}
		}, "PGP encryption"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newSendQueueTestHarness(t)
			wireSendSecurity(t, h)
			tc.set(t, h)
			err := directSend(t, h, testComposeMessage())
			if err == nil {
				t.Fatalf("send under %s policy with no usable identity succeeded; sent %d", tc.name, len(h.sent))
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not name %s", err, tc.want)
			}
			if len(h.sent) != 0 {
				t.Fatalf("sent %d plaintext messages, want 0", len(h.sent))
			}
		})
	}
}

// An expired sender certificate/key is unusable: the send must fail,
// not go out unsigned/unencrypted (and not signed with the expired
// identity either).
func TestSendFailsWithExpiredIdentity(t *testing.T) {
	t.Run("expired smime certificate", func(t *testing.T) {
		h := newSendQueueTestHarness(t)
		credStore := wireSendSecurity(t, h)
		installSendSMIMECert(t, h, credStore, "me@example.com", true, true,
			time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour))
		msg := testComposeMessage()
		msg.SignMessage = true
		if err := directSend(t, h, msg); err == nil {
			t.Fatalf("send signed with expired certificate succeeded; sent %d", len(h.sent))
		}
		if len(h.sent) != 0 {
			t.Fatalf("sent %d messages, want 0", len(h.sent))
		}
	})
	t.Run("expired pgp key", func(t *testing.T) {
		h := newSendQueueTestHarness(t)
		credStore := wireSendSecurity(t, h)
		installSendPGPKey(t, h, credStore, "me@example.com", true, true)
		if _, err := h.db.Exec(`UPDATE pgp_keys SET expires_at_key = ?`, time.Now().Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		msg := testComposeMessage()
		msg.PGPSignMessage = true
		if err := directSend(t, h, msg); err == nil {
			t.Fatalf("send signed with expired key succeeded; sent %d", len(h.sent))
		}
		if len(h.sent) != 0 {
			t.Fatalf("sent %d messages, want 0", len(h.sent))
		}
	})
}

// A valid certificate that is not the account default but matches the
// sender identity must sign (the composer offers signing for that
// identity); it must not silently send unsigned.
func TestSendSignsWithIdentityCertificate(t *testing.T) {
	h := newSendQueueTestHarness(t)
	credStore := wireSendSecurity(t, h)
	nb, na := validCertWindow()
	installSendSMIMECert(t, h, credStore, "me@example.com", false, true, nb, na)
	msg := testComposeMessage()
	msg.SignMessage = true
	if err := directSend(t, h, msg); err != nil {
		t.Fatalf("identity-certificate send: %v", err)
	}
	if len(h.sent) != 1 || !strings.Contains(strings.ToLower(string(h.sent[0])), "pkcs7-signature") {
		t.Fatalf("sent %d messages without an S/MIME signature", len(h.sent))
	}
}

// Normal sends still work: plain, S/MIME signed, S/MIME encrypted,
// PGP signed, PGP encrypted.
func TestSendSecurityPositiveControls(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		h := newSendQueueTestHarness(t)
		wireSendSecurity(t, h)
		if err := directSend(t, h, testComposeMessage()); err != nil {
			t.Fatalf("plain send: %v", err)
		}
		if len(h.sent) != 1 {
			t.Fatalf("sent %d, want 1", len(h.sent))
		}
	})
	t.Run("smime sign and encrypt", func(t *testing.T) {
		h := newSendQueueTestHarness(t)
		credStore := wireSendSecurity(t, h)
		nb, na := validCertWindow()
		installSendSMIMECert(t, h, credStore, "me@example.com", true, true, nb, na)
		recipientPEM := installSendSMIMECert(t, h, credStore, "ada@example.com", false, false, nb, na)
		if err := h.svc.ops.smimeStore.CacheSenderCert("ada@example.com", recipientPEM, smime.TrustTrusted); err != nil {
			t.Fatal(err)
		}
		msg := testComposeMessage()
		msg.SignMessage = true
		msg.EncryptMessage = true
		if err := directSend(t, h, msg); err != nil {
			t.Fatalf("S/MIME sign+encrypt send: %v", err)
		}
		if len(h.sent) != 1 {
			t.Fatalf("sent %d, want 1", len(h.sent))
		}
		raw := strings.ToLower(string(h.sent[0]))
		if !strings.Contains(raw, "pkcs7-mime") || strings.Contains(raw, "hi there") {
			t.Fatalf("sent mail is not S/MIME encrypted:\n%s", h.sent[0])
		}
	})
	t.Run("pgp sign and encrypt", func(t *testing.T) {
		h := newSendQueueTestHarness(t)
		credStore := wireSendSecurity(t, h)
		installSendPGPKey(t, h, credStore, "me@example.com", true, true)
		recipientPub := installSendPGPKey(t, h, credStore, "ada@example.com", false, false)
		if err := h.svc.ops.pgpStore.CacheSenderKey("ada@example.com", recipientPub, "test"); err != nil {
			t.Fatal(err)
		}
		msg := testComposeMessage()
		msg.PGPSignMessage = true
		msg.PGPEncryptMessage = true
		if err := directSend(t, h, msg); err != nil {
			t.Fatalf("PGP sign+encrypt send: %v", err)
		}
		if len(h.sent) != 1 {
			t.Fatalf("sent %d, want 1", len(h.sent))
		}
		raw := strings.ToLower(string(h.sent[0]))
		if !strings.Contains(raw, "multipart/encrypted") || strings.Contains(raw, "hi there") {
			t.Fatalf("sent mail is not PGP encrypted:\n%s", h.sent[0])
		}
	})
	t.Run("pgp sign only", func(t *testing.T) {
		h := newSendQueueTestHarness(t)
		credStore := wireSendSecurity(t, h)
		installSendPGPKey(t, h, credStore, "me@example.com", true, true)
		msg := testComposeMessage()
		msg.PGPSignMessage = true
		if err := directSend(t, h, msg); err != nil {
			t.Fatalf("PGP sign send: %v", err)
		}
		if len(h.sent) != 1 || !strings.Contains(strings.ToLower(string(h.sent[0])), "pgp-signature") {
			t.Fatalf("sent %d messages without a PGP signature", len(h.sent))
		}
	})
}

// Encryption requested but a recipient has no certificate/key: fail,
// never send plaintext to that recipient.
func TestSendFailsWhenRecipientKeyMissing(t *testing.T) {
	t.Run("smime", func(t *testing.T) {
		h := newSendQueueTestHarness(t)
		credStore := wireSendSecurity(t, h)
		nb, na := validCertWindow()
		installSendSMIMECert(t, h, credStore, "me@example.com", true, true, nb, na)
		msg := testComposeMessage()
		msg.EncryptMessage = true
		err := directSend(t, h, msg)
		if err == nil || !strings.Contains(err.Error(), "ada@example.com") {
			t.Fatalf("err = %v, want failure naming the recipient without a certificate", err)
		}
		if len(h.sent) != 0 {
			t.Fatalf("sent %d plaintext messages, want 0", len(h.sent))
		}
	})
	t.Run("pgp", func(t *testing.T) {
		h := newSendQueueTestHarness(t)
		credStore := wireSendSecurity(t, h)
		installSendPGPKey(t, h, credStore, "me@example.com", true, true)
		msg := testComposeMessage()
		msg.PGPEncryptMessage = true
		err := directSend(t, h, msg)
		if err == nil || !strings.Contains(err.Error(), "ada@example.com") {
			t.Fatalf("err = %v, want failure naming the recipient without a key", err)
		}
		if len(h.sent) != 0 {
			t.Fatalf("sent %d plaintext messages, want 0", len(h.sent))
		}
	})
}

// QueueSend must reject an impossible sign/encrypt request before
// queueing anything, so the composer stays open with its content and
// no plaintext snapshot is queued to send.
func TestQueueSendRejectsImpossibleSecurity(t *testing.T) {
	cases := []struct {
		name  string
		apply func(*smtp.ComposeMessage)
	}{
		{"smime sign no certificate", func(m *smtp.ComposeMessage) { m.SignMessage = true }},
		{"smime encrypt no certificate", func(m *smtp.ComposeMessage) { m.EncryptMessage = true }},
		{"pgp sign no key", func(m *smtp.ComposeMessage) { m.PGPSignMessage = true }},
		{"pgp encrypt no key", func(m *smtp.ComposeMessage) { m.PGPEncryptMessage = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newSendQueueTestHarness(t)
			wireSendSecurity(t, h)
			msg := testComposeMessage()
			tc.apply(&msg)
			if _, err := h.svc.QueueSend("acc-1", msg, ""); err == nil {
				t.Fatal("QueueSend accepted an impossible security request")
			}
			items, err := h.svc.ListSendQueue()
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 0 {
				t.Fatalf("queued %d items, want 0", len(items))
			}
			drafts, err := h.draftStore.ListByAccount("acc-1")
			if err != nil {
				t.Fatal(err)
			}
			if len(drafts) != 0 {
				t.Fatalf("saved %d drafts for a rejected send, want 0 (composer keeps the content)", len(drafts))
			}
			if len(h.sent) != 0 {
				t.Fatalf("sent %d messages, want 0", len(h.sent))
			}
		})
	}
}

// A certificate whose private key is missing is unusable: QueueSend's
// trial must reject it in the composer, not after the undo window.
func TestQueueSendRejectsMissingPrivateKey(t *testing.T) {
	h := newSendQueueTestHarness(t)
	credStore := wireSendSecurity(t, h)
	nb, na := validCertWindow()
	installSendSMIMECert(t, h, credStore, "me@example.com", true, false, nb, na)
	msg := testComposeMessage()
	msg.SignMessage = true
	if _, err := h.svc.QueueSend("acc-1", msg, ""); err == nil {
		t.Fatal("QueueSend accepted signing with a missing private key")
	}
	items, err := h.svc.ListSendQueue()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 || len(h.sent) != 0 {
		t.Fatalf("queued %d / sent %d, want 0/0", len(items), len(h.sent))
	}
}

// If the key becomes unusable during the undo window, dispatch must
// fail closed: nothing sent, the Outbox row records the failure, and
// the draft survives for the user to fix and retry.
func TestQueuedDispatchFailsClosedWhenKeyRemoved(t *testing.T) {
	h := newSendQueueTestHarness(t)
	credStore := wireSendSecurity(t, h)
	installSendPGPKey(t, h, credStore, "me@example.com", true, true)
	msg := testComposeMessage()
	msg.PGPSignMessage = true
	res, err := h.svc.QueueSend("acc-1", msg, "")
	if err != nil {
		t.Fatalf("QueueSend with usable key: %v", err)
	}
	if _, err := h.db.Exec(`DELETE FROM pgp_keys`); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(6 * time.Second)
	if n, err := h.svc.dispatchDue(h.now); err != nil || n != 0 {
		t.Fatalf("dispatchDue = %d, %v, want 0 sent", n, err)
	}
	if len(h.sent) != 0 {
		t.Fatalf("sent %d unsigned messages, want 0", len(h.sent))
	}
	item := h.mustItem(t, res.QueueID)
	if item.LastError == "" || !strings.Contains(item.LastError, "PGP signing") {
		t.Fatalf("Outbox row error %q does not name the signing failure", item.LastError)
	}
	if item.Status != sendqueue.StatusFailed {
		t.Fatalf("Outbox row status %q, want failed (configuration error, manual Retry)", item.Status)
	}
	d, err := h.draftStore.Get(res.DraftID)
	if err != nil || d == nil {
		t.Fatalf("draft lost after failed dispatch: %v", err)
	}
}

// The detached composer shares QueueSend/sendMessage: its queue path
// must reject impossible security the same way, before queueing.
func TestDetachedComposerQueueSendRejectsImpossibleSecurity(t *testing.T) {
	h := newSendQueueTestHarness(t)
	wireSendSecurity(t, h)
	c := &ComposerApp{sendQueue: h.svc}
	msg := testComposeMessage()
	msg.EncryptMessage = true
	if _, err := c.QueueSend("acc-1", msg, ""); err == nil {
		t.Fatal("detached QueueSend accepted encryption with no certificate")
	}
	items, err := h.svc.ListSendQueue()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 || len(h.sent) != 0 {
		t.Fatalf("queued %d / sent %d, want 0/0", len(items), len(h.sent))
	}
}

// Mail Merge signing adapter: no usable identity is an error, never a
// silent unsigned row; a usable PGP key signs.
func TestMailMergeSignerFailsWithoutIdentity(t *testing.T) {
	h := newSendQueueTestHarness(t)
	credStore := wireSendSecurity(t, h)
	signer := &mailMergeMessageSigner{ops: h.svc.ops}
	probe := testComposeMessage()
	raw, err := probe.ToRFC822()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := signer.SignMessage("acc-1", "me@example.com", raw); err == nil {
		t.Fatal("mail merge signing with no identity succeeded")
	}
	installSendPGPKey(t, h, credStore, "me@example.com", true, true)
	signed, kind, err := signer.SignMessage("acc-1", "me@example.com", raw)
	if err != nil {
		t.Fatalf("mail merge PGP signing: %v", err)
	}
	if kind != "pgp" || !strings.Contains(strings.ToLower(string(signed)), "pgp-signature") {
		t.Fatalf("kind %q, signed mail has no PGP signature", kind)
	}
}

// A certificate that is not valid yet is as unusable as an expired
// one: the send must fail, not sign with it.
func TestSendFailsWithNotYetValidCertificate(t *testing.T) {
	h := newSendQueueTestHarness(t)
	credStore := wireSendSecurity(t, h)
	installSendSMIMECert(t, h, credStore, "me@example.com", true, true,
		time.Now().Add(time.Hour), time.Now().Add(48*time.Hour))
	msg := testComposeMessage()
	msg.SignMessage = true
	err := directSend(t, h, msg)
	if err == nil || !strings.Contains(err.Error(), "not valid until") {
		t.Fatalf("err = %v, want not-yet-valid failure", err)
	}
	if len(h.sent) != 0 {
		t.Fatalf("sent %d messages, want 0", len(h.sent))
	}
}

// Encryption needs a usable certificate/key of the sender's own as
// well as the recipients': with only a recipient certificate cached,
// the send fails instead of encrypting to the recipient alone (the
// sender could not read their own Sent copy).
func TestSendEncryptFailsWithoutSenderIdentity(t *testing.T) {
	t.Run("smime", func(t *testing.T) {
		h := newSendQueueTestHarness(t)
		credStore := wireSendSecurity(t, h)
		nb, na := validCertWindow()
		recipientPEM := installSendSMIMECert(t, h, credStore, "ada@example.com", false, false, nb, na)
		// Remove the account certificate row again: only the cached
		// recipient certificate remains.
		if _, err := h.db.Exec(`DELETE FROM smime_certificates`); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.ops.smimeStore.CacheSenderCert("ada@example.com", recipientPEM, smime.TrustTrusted); err != nil {
			t.Fatal(err)
		}
		msg := testComposeMessage()
		msg.EncryptMessage = true
		if err := directSend(t, h, msg); err == nil {
			t.Fatal("S/MIME encrypt with no sender certificate succeeded")
		}
		if len(h.sent) != 0 {
			t.Fatalf("sent %d messages, want 0", len(h.sent))
		}
	})
	t.Run("pgp", func(t *testing.T) {
		h := newSendQueueTestHarness(t)
		credStore := wireSendSecurity(t, h)
		recipientPub := installSendPGPKey(t, h, credStore, "ada@example.com", false, false)
		if _, err := h.db.Exec(`DELETE FROM pgp_keys`); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.ops.pgpStore.CacheSenderKey("ada@example.com", recipientPub, "test"); err != nil {
			t.Fatal(err)
		}
		msg := testComposeMessage()
		msg.PGPEncryptMessage = true
		if err := directSend(t, h, msg); err == nil {
			t.Fatal("PGP encrypt with no sender key succeeded")
		}
		if len(h.sent) != 0 {
			t.Fatalf("sent %d messages, want 0", len(h.sent))
		}
	})
}

// Mail Merge: an "always" sign policy defaults signing on even when
// no usable identity exists, so the dialog carries the request into
// the run and the pre-flight blocks it — it must not default off and
// send unsigned.
func TestMailMergeDefaultSignWhenAlwaysButUnavailable(t *testing.T) {
	h := newSendQueueTestHarness(t)
	wireSendSecurity(t, h)
	signer := &mailMergeMessageSigner{ops: h.svc.ops}
	if signer.DefaultSign("acc-1", "me@example.com") {
		t.Fatal("DefaultSign true with no always policy")
	}
	if err := h.svc.ops.pgpStore.SetSignPolicy("acc-1", "always"); err != nil {
		t.Fatal(err)
	}
	if !signer.DefaultSign("acc-1", "me@example.com") {
		t.Fatal("DefaultSign false under PGP always policy with no usable key")
	}
	if kind := signer.SigningKind("acc-1", "me@example.com"); kind != "" {
		t.Fatalf("SigningKind = %q, want unavailable", kind)
	}
}
