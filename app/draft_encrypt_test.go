package app

// Draft encryption must fail closed: when the composer asked for an
// encrypted draft and encrypt-to-self fails (missing certificate or
// key), the save must return an error and nothing may be persisted in
// plaintext — neither a new draft row nor an overwrite of the
// previously saved encrypted draft.

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/absonsnet/daak/internal/account"
	"github.com/absonsnet/daak/internal/credentials"
	"github.com/absonsnet/daak/internal/database"
	"github.com/absonsnet/daak/internal/draft"
	"github.com/absonsnet/daak/internal/folder"
	"github.com/absonsnet/daak/internal/logging"
	"github.com/absonsnet/daak/internal/pgp"
	"github.com/absonsnet/daak/internal/smime"
	"github.com/absonsnet/daak/internal/smtp"
)

type draftEncryptHarness struct {
	ops        *draftOps
	db         *database.DB
	draftStore *draft.Store
	smimeStore *smime.Store
	pgpStore   *pgp.Store
}

func newDraftEncryptHarness(t *testing.T) *draftEncryptHarness {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`INSERT INTO accounts (id, name, email, imap_host, smtp_host, username) VALUES ('acc-1', 'Me', 'me@example.com', 'imap.example.com', 'smtp.example.com', 'me@example.com')`); err != nil {
		t.Fatal(err)
	}
	log := logging.WithComponent("test")
	credStore, err := credentials.NewStore(db.DB, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	smimeStore := smime.NewStore(db.DB, log)
	pgpStore := pgp.NewStore(db.DB, log)
	draftStore := draft.NewStore(db)
	return &draftEncryptHarness{
		db:         db,
		draftStore: draftStore,
		smimeStore: smimeStore,
		pgpStore:   pgpStore,
		ops: &draftOps{
			accountStore:   account.NewStore(db),
			folderStore:    folder.NewStore(db),
			draftStore:     draftStore,
			smimeEncryptor: smime.NewEncryptor(smimeStore, credStore, log),
			pgpEncryptor:   pgp.NewEncryptor(pgpStore, credStore, log),
		},
	}
}

// save mirrors App.SaveDraft / ComposerApp.SaveDraft up to the local
// database write (the IMAP leg only runs after a successful local
// save, so a local failure means nothing reaches IMAP either).
func (h *draftEncryptHarness) save(t *testing.T, existing *draft.Draft, msg smtp.ComposeMessage) (*draft.Draft, error) {
	t.Helper()
	enc, err := h.ops.encryptDraftBody("acc-1", msg.From.Address, msg)
	if err != nil {
		return nil, err
	}
	return h.ops.saveDraftToDB("acc-1", existing, msg, enc)
}

func secretDraftMessage() smtp.ComposeMessage {
	return smtp.ComposeMessage{
		From:     smtp.Address{Name: "Me", Address: "me@example.com"},
		To:       []smtp.Address{{Name: "Ada", Address: "ada@example.com"}},
		Subject:  "secret subject",
		TextBody: "top secret body",
		HTMLBody: "<p>top secret body</p>",
	}
}

func (h *draftEncryptHarness) assertNoPlaintextAnywhere(t *testing.T) {
	t.Helper()
	drafts, err := h.draftStore.ListByAccount("acc-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range drafts {
		if strings.Contains(d.BodyText, "top secret") || strings.Contains(d.BodyHTML, "top secret") ||
			strings.Contains(string(d.AttachmentsData), "top secret") {
			t.Fatalf("draft %s persisted plaintext body: text=%q html=%q", d.ID, d.BodyText, d.BodyHTML)
		}
	}
}

func TestDraftSMIMEEncryptionFailureSavesNothing(t *testing.T) {
	h := newDraftEncryptHarness(t)
	msg := secretDraftMessage()
	msg.EncryptMessage = true // no certificate in store: encryption must fail

	if _, err := h.save(t, nil, msg); err == nil {
		t.Fatal("save with failing S/MIME encryption returned no error")
	} else if !strings.Contains(err.Error(), "draft encryption failed") {
		t.Fatalf("error does not identify draft encryption failure: %v", err)
	}
	drafts, err := h.draftStore.ListByAccount("acc-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(drafts) != 0 {
		t.Fatalf("expected no draft rows after failed encrypted save, got %d", len(drafts))
	}
	h.assertNoPlaintextAnywhere(t)
}

func TestDraftPGPEncryptionFailureSavesNothing(t *testing.T) {
	h := newDraftEncryptHarness(t)
	msg := secretDraftMessage()
	msg.PGPEncryptMessage = true // no key in store: encryption must fail

	if _, err := h.save(t, nil, msg); err == nil {
		t.Fatal("save with failing PGP encryption returned no error")
	} else if !strings.Contains(err.Error(), "draft encryption failed") {
		t.Fatalf("error does not identify draft encryption failure: %v", err)
	}
	drafts, err := h.draftStore.ListByAccount("acc-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(drafts) != 0 {
		t.Fatalf("expected no draft rows after failed encrypted save, got %d", len(drafts))
	}
	h.assertNoPlaintextAnywhere(t)
}

func TestDraftEncryptionFailureKeepsPreviousEncryptedDraft(t *testing.T) {
	h := newDraftEncryptHarness(t)
	h.installSMIMECert(t)

	msg := secretDraftMessage()
	msg.EncryptMessage = true
	saved, err := h.save(t, nil, msg)
	if err != nil {
		t.Fatalf("initial encrypted save: %v", err)
	}
	if !saved.Encrypted || len(saved.EncryptedBody) == 0 || saved.BodyText != "" {
		t.Fatalf("initial save not stored encrypted: %+v", saved)
	}
	originalCiphertext := append([]byte(nil), saved.EncryptedBody...)

	// The certificate disappears (removed/expired store state) and the
	// user keeps typing: the next autosave must fail without touching
	// the stored encrypted draft.
	if _, err := h.db.Exec(`DELETE FROM smime_certificates`); err != nil {
		t.Fatal(err)
	}
	existing, err := h.draftStore.Get(saved.ID)
	if err != nil || existing == nil {
		t.Fatalf("reload draft: %v", err)
	}
	msg.TextBody = "top secret body, edited"
	msg.HTMLBody = "<p>top secret body, edited</p>"
	if _, err := h.save(t, existing, msg); err == nil {
		t.Fatal("save with failing encryption returned no error")
	}

	after, err := h.draftStore.Get(saved.ID)
	if err != nil || after == nil {
		t.Fatalf("draft missing after failed save: %v", err)
	}
	if !after.Encrypted || string(after.EncryptedBody) != string(originalCiphertext) {
		t.Fatal("previously saved encrypted draft was overwritten by failed save")
	}
	h.assertNoPlaintextAnywhere(t)
}

func TestDraftEncryptedSaveStillWorks(t *testing.T) {
	h := newDraftEncryptHarness(t)
	h.installSMIMECert(t)
	h.installPGPKey(t)

	msg := secretDraftMessage()
	msg.EncryptMessage = true
	saved, err := h.save(t, nil, msg)
	if err != nil {
		t.Fatalf("S/MIME encrypted save: %v", err)
	}
	if !saved.Encrypted || len(saved.EncryptedBody) == 0 || saved.BodyText != "" || saved.BodyHTML != "" {
		t.Fatalf("S/MIME draft not stored encrypted: %+v", saved)
	}
	if strings.Contains(string(saved.EncryptedBody), "top secret") {
		t.Fatal("S/MIME ciphertext contains plaintext")
	}

	msg = secretDraftMessage()
	msg.PGPEncryptMessage = true
	saved, err = h.save(t, nil, msg)
	if err != nil {
		t.Fatalf("PGP encrypted save: %v", err)
	}
	if !saved.PGPEncrypted || len(saved.PGPEncryptedBody) == 0 || saved.BodyText != "" || saved.BodyHTML != "" {
		t.Fatalf("PGP draft not stored encrypted: %+v", saved)
	}
	if strings.Contains(string(saved.PGPEncryptedBody), "top secret") {
		t.Fatal("PGP ciphertext contains plaintext")
	}
	h.assertNoPlaintextAnywhere(t)
}

func TestDraftUnencryptedSaveStillWorksWithoutKeys(t *testing.T) {
	h := newDraftEncryptHarness(t)
	msg := secretDraftMessage() // encryption not requested

	saved, err := h.save(t, nil, msg)
	if err != nil {
		t.Fatalf("unencrypted save: %v", err)
	}
	if saved.Encrypted || saved.PGPEncrypted || saved.BodyText != "top secret body" {
		t.Fatalf("unencrypted draft stored wrongly: %+v", saved)
	}
}

func (h *draftEncryptHarness) installSMIMECert(t *testing.T) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:   big.NewInt(1),
		Subject:        pkix.Name{CommonName: "me@example.com"},
		NotBefore:      time.Now().Add(-time.Hour),
		NotAfter:       time.Now().Add(24 * time.Hour),
		EmailAddresses: []string{"me@example.com"},
		KeyUsage:       x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	cert := &smime.Certificate{
		AccountID:    "acc-1",
		Email:        "me@example.com",
		Subject:      "me@example.com",
		Issuer:       "me@example.com",
		SerialNumber: "1",
		Fingerprint:  "test-fingerprint",
		NotBefore:    template.NotBefore,
		NotAfter:     template.NotAfter,
		IsDefault:    true,
	}
	if err := h.smimeStore.SaveCertificate(cert, certPEM); err != nil {
		t.Fatal(err)
	}
}

func (h *draftEncryptHarness) installPGPKey(t *testing.T) {
	t.Helper()
	entity, err := openpgp.NewEntity("Me", "", "me@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	// NewEntity's default config expires the key immediately; clear
	// the lifetime so the fixture is a usable key, as an imported
	// real key would be.
	for _, ident := range entity.Identities {
		if ident.SelfSignature != nil {
			ident.SelfSignature.KeyLifetimeSecs = nil
		}
	}
	key := pgp.ExtractKeyMetadata(entity)
	key.AccountID = "acc-1"
	key.IsDefault = true
	pub, err := pgp.ArmorPublicKey(entity)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.pgpStore.SaveKey(key, pub); err != nil {
		t.Fatal(err)
	}
}

func TestDraftSyncToIMAPRefusesPlaintextWhenEncryptionRequested(t *testing.T) {
	h := newDraftEncryptHarness(t)
	// A stored draft that is not encrypted (e.g. saved before encryption
	// was switched on) must never be appended to IMAP Drafts in
	// plaintext once the message asks for encryption. The harness has
	// no IMAP pool, so reaching the connection step would panic: the
	// guard must refuse before that.
	msg := secretDraftMessage()
	saved, err := h.save(t, nil, msg)
	if err != nil {
		t.Fatalf("unencrypted save: %v", err)
	}
	msg.EncryptMessage = true
	var emittedStatus draft.SyncStatus
	var emittedError string
	folder := h.ops.syncToIMAP(t.Context(), saved, msg, func(status draft.SyncStatus, _ uint32, syncError string) {
		emittedStatus = status
		emittedError = syncError
	})
	if folder != nil {
		t.Fatal("syncToIMAP returned a folder for a refused plaintext sync")
	}
	if emittedStatus != draft.SyncStatusFailed || !strings.Contains(emittedError, "draft encryption failed") {
		t.Fatalf("expected failed status with draft encryption error, got %q %q", emittedStatus, emittedError)
	}
	after, err := h.draftStore.Get(saved.ID)
	if err != nil || after == nil {
		t.Fatalf("reload draft: %v", err)
	}
	if after.SyncStatus != draft.SyncStatusFailed {
		t.Fatalf("expected draft marked sync-failed, got %q", after.SyncStatus)
	}
}
