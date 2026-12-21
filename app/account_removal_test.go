package app

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/absonsnet/daak/internal/account"
	"github.com/absonsnet/daak/internal/carddav"
	"github.com/absonsnet/daak/internal/credentials"
	"github.com/absonsnet/daak/internal/database"
	"github.com/absonsnet/daak/internal/logging"
	"github.com/absonsnet/daak/internal/oauth2"
	"github.com/absonsnet/daak/internal/pgp"
	"github.com/absonsnet/daak/internal/smime"
	gokeyring "github.com/zalando/go-keyring"
)

// removalHarness builds a minimal App against a temp DB with a mock
// OS keyring, so tests can assert on the actual keyring entries
// account removal must delete (and must not delete for other
// accounts). MockInit is process-global; each test re-initialises it
// for a clean store.
type removalHarness struct {
	t  *testing.T
	a  *App
	db *database.DB
}

func newRemovalHarness(t *testing.T) *removalHarness {
	t.Helper()
	gokeyring.MockInit()

	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	credStore, err := credentials.NewStore(db.DB, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !credStore.IsKeyringEnabled() {
		t.Fatal("mock keyring not enabled; keyring assertions would be meaningless")
	}
	log := logging.WithComponent("test")
	a := &App{
		db:           db,
		accountStore: account.NewStore(db),
		credStore:    credStore,
		carddavStore: carddav.NewStore(db.DB),
		pgpStore:     pgp.NewStore(db.DB, log),
		smimeStore:   smime.NewStore(db.DB, log),
	}
	return &removalHarness{t: t, a: a, db: db}
}

func (h *removalHarness) addAccount(id, email, parentID string) {
	h.t.Helper()
	if _, err := h.db.Exec(
		`INSERT INTO accounts (id, name, email, shared_mailbox_parent_id, imap_host, smtp_host, username, auth_type)
		 VALUES (?, 'Me', ?, NULLIF(?, ''), 'imap.example.com', 'smtp.example.com', ?, 'oauth2')`,
		id, email, parentID, email,
	); err != nil {
		h.t.Fatal(err)
	}
}

func (h *removalHarness) setMailTokens(id, provider, refresh string) {
	h.t.Helper()
	if err := h.a.credStore.SetOAuthTokens(id, &credentials.OAuthTokens{
		Provider:     provider,
		AccessToken:  "access-" + id,
		RefreshToken: refresh,
		ExpiresAt:    time.Now().Add(time.Hour),
		Scopes:       []string{"scope"},
	}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *removalHarness) setSlotTokens(id, slot, provider, refresh string) {
	h.t.Helper()
	if err := h.a.credStore.SetOAuthTokensForClientConfig(id, slot, &credentials.OAuthTokens{
		Provider:     provider,
		AccessToken:  "access-" + id + "-" + slot,
		RefreshToken: refresh,
		ExpiresAt:    time.Now().Add(time.Hour),
		Scopes:       []string{"scope"},
	}); err != nil {
		h.t.Fatal(err)
	}
}

// addPGPKey inserts a per-account PGP row and stores its private key.
func (h *removalHarness) addPGPKey(rowID, accountID, fingerprint string) {
	h.t.Helper()
	if _, err := h.db.Exec(
		`INSERT INTO pgp_keys (id, account_id, email, emails, key_id, fingerprint, user_id, algorithm, public_key_armored)
		 VALUES (?, ?, 'me@example.com', 'me@example.com', 'KEYID', ?, 'Me', 'ed25519', 'public')`,
		rowID, accountID, fingerprint,
	); err != nil {
		h.t.Fatal(err)
	}
	if err := h.a.credStore.SetPGPPrivateKey(rowID, []byte("private-"+rowID)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *removalHarness) addSMIMECert(certID, accountID, fingerprint string) {
	h.t.Helper()
	if _, err := h.db.Exec(
		`INSERT INTO smime_certificates (id, account_id, email, subject, issuer, serial_number, fingerprint, not_before, not_after, cert_chain_pem)
		 VALUES (?, ?, 'me@example.com', 'CN=Me', 'CN=CA', '01', ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'chain')`,
		certID, accountID, fingerprint,
	); err != nil {
		h.t.Fatal(err)
	}
	if err := h.a.credStore.SetSMIMEPrivateKey(certID, []byte("private-"+certID)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *removalHarness) addContactSource(sourceID, accountID string) {
	h.t.Helper()
	if _, err := h.db.Exec(
		`INSERT INTO contact_sources (id, name, type, url, username, account_id)
		 VALUES (?, 'Contacts', 'google', '', '', NULLIF(?, ''))`,
		sourceID, accountID,
	); err != nil {
		h.t.Fatal(err)
	}
	if err := h.a.credStore.SetCardDAVPassword(sourceID, "carddav-password-"+sourceID); err != nil {
		h.t.Fatal(err)
	}
	if err := h.a.credStore.SetContactSourceOAuthTokens(sourceID, &credentials.OAuthTokens{
		Provider:     "google-contacts",
		AccessToken:  "access-" + sourceID,
		RefreshToken: "refresh-" + sourceID,
		ExpiresAt:    time.Now().Add(time.Hour),
	}); err != nil {
		h.t.Fatal(err)
	}
}

func keyringHas(t *testing.T, key string) bool {
	t.Helper()
	_, err := gokeyring.Get("daak", key)
	if err == gokeyring.ErrNotFound {
		return false
	}
	if err != nil {
		t.Fatalf("keyring Get %q: %v", key, err)
	}
	return true
}

func (h *removalHarness) accountExists(id string) bool {
	h.t.Helper()
	acc, err := h.a.accountStore.Get(id)
	return err == nil && acc != nil
}

// Removing an account deletes its PGP/S/MIME private keys, extension
// slot tokens, linked contact-source secrets and credential entries,
// while another account's material — including the same PGP
// fingerprint under its own row — survives untouched. The second
// account shares the email and provider, so revocation is skipped
// (the grant is shared) and no network call is made.
func TestRemoveAccount_DeletesOnlyRemovedAccountsSecrets(t *testing.T) {
	h := newRemovalHarness(t)

	h.addAccount("acc-a", "me@gmail.com", "")
	h.addAccount("acc-b", "ME@gmail.com", "")
	for _, id := range []string{"acc-a", "acc-b"} {
		h.setMailTokens(id, "google", "refresh-mail-"+id)
		h.setSlotTokens(id, "google-calendar", "google-calendar", "refresh-cal-"+id)
		h.setSlotTokens(id, "google-contacts", "google-contacts", "refresh-contacts-"+id)
		if err := h.a.credStore.SetPassword(id, "password-"+id); err != nil {
			t.Fatal(err)
		}
		if err := h.a.credStore.SetSMTPPassword(id, "smtp-"+id); err != nil {
			t.Fatal(err)
		}
		// Same fingerprint on both accounts, one row each.
		h.addPGPKey("pgp-"+id, id, "FINGERPRINT1")
		h.addSMIMECert("smime-"+id, id, "SMIMEFP-"+id)
		h.addContactSource("src-"+id, id)
	}
	// Standalone contact source: not linked to either account.
	h.addContactSource("src-standalone", "")

	if err := h.a.RemoveAccount("acc-a"); err != nil {
		t.Fatalf("RemoveAccount: %v", err)
	}
	if h.accountExists("acc-a") {
		t.Fatal("acc-a still exists")
	}
	if !h.accountExists("acc-b") {
		t.Fatal("acc-b was removed too")
	}

	gone := []string{
		"acc-a", "acc-a:smtp",
		"acc-a:access_token", "acc-a:refresh_token",
		"acc-a:google-calendar:access_token", "acc-a:google-calendar:refresh_token",
		"acc-a:google-contacts:access_token", "acc-a:google-contacts:refresh_token",
		"pgp:pgp-acc-a:private_key",
		"smime:smime-acc-a:private_key",
		"carddav:src-acc-a",
		"contact_source:src-acc-a:access_token", "contact_source:src-acc-a:refresh_token",
	}
	for _, key := range gone {
		if keyringHas(t, key) {
			t.Errorf("keyring entry %q survived account removal", key)
		}
	}

	kept := []string{
		"acc-b", "acc-b:smtp",
		"acc-b:access_token", "acc-b:refresh_token",
		"acc-b:google-calendar:access_token", "acc-b:google-calendar:refresh_token",
		"acc-b:google-contacts:access_token", "acc-b:google-contacts:refresh_token",
		"pgp:pgp-acc-b:private_key",
		"smime:smime-acc-b:private_key",
		"carddav:src-acc-b",
		"contact_source:src-acc-b:access_token", "contact_source:src-acc-b:refresh_token",
		"carddav:src-standalone",
		"contact_source:src-standalone:access_token", "contact_source:src-standalone:refresh_token",
	}
	for _, key := range kept {
		if !keyringHas(t, key) {
			t.Errorf("keyring entry %q was deleted but belongs to a surviving account/source", key)
		}
	}

	// The surviving account's same-fingerprint PGP private key is
	// still readable through the credential store.
	got, err := h.a.credStore.GetPGPPrivateKey("pgp-acc-b")
	if err != nil || string(got) != "private-pgp-acc-b" {
		t.Errorf("GetPGPPrivateKey(acc-b) = %q, %v", got, err)
	}
	// No oauth_tokens rows remain for the removed account.
	var n int
	if err := h.db.DB.QueryRow(`SELECT COUNT(*) FROM oauth_tokens WHERE account_id = 'acc-a'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("oauth_tokens rows for acc-a = %d, %v; want 0", n, err)
	}
}

// Capture resolves Google grants (mail and extension slots) to
// Google's revocation endpoint with their refresh tokens, before
// anything is deleted.
func TestCaptureAccountSecrets_GoogleGrants(t *testing.T) {
	h := newRemovalHarness(t)
	h.addAccount("acc-g", "me@gmail.com", "")
	h.setMailTokens("acc-g", "google", "refresh-mail")
	h.setSlotTokens("acc-g", "google-calendar", "google-calendar", "refresh-cal")

	acc, err := h.a.accountStore.Get("acc-g")
	if err != nil {
		t.Fatal(err)
	}
	secrets := h.a.captureAccountSecrets(acc)
	if len(secrets.grants) != 2 {
		t.Fatalf("captured %d grants, want 2: %+v", len(secrets.grants), secrets.grants)
	}
	bySlot := map[string]capturedGrant{}
	for _, g := range secrets.grants {
		bySlot[g.slot] = g
		if g.revocationURL != oauth2.GoogleRevocationURL {
			t.Errorf("grant %s revocationURL = %q, want %q", g.slot, g.revocationURL, oauth2.GoogleRevocationURL)
		}
	}
	if bySlot["google-mail"].refreshToken != "refresh-mail" {
		t.Errorf("mail grant refresh = %q", bySlot["google-mail"].refreshToken)
	}
	if bySlot["google-calendar"].refreshToken != "refresh-cal" {
		t.Errorf("calendar grant refresh = %q", bySlot["google-calendar"].refreshToken)
	}
}

// A custom-OIDC account's grant is revoked at its stored revocation
// endpoint with the right refresh token and client credentials, and
// its secrets (including the custom provider record) are deleted.
func TestRemoveAccount_CustomProviderRevoked(t *testing.T) {
	h := newRemovalHarness(t)

	var gotForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		gotForm = r.PostForm
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	h.addAccount("acc-c", "me@example.com", "")
	h.setMailTokens("acc-c", "custom", "refresh-custom")
	if err := h.a.credStore.SetCustomOAuthProvider("acc-c", credentials.CustomOAuthProvider{
		AuthURL:            srv.URL + "/authorize",
		TokenURL:           srv.URL + "/token",
		RevocationEndpoint: srv.URL + "/revoke",
		ClientID:           "client-c",
		ClientSecret:       "secret-c",
	}); err != nil {
		t.Fatal(err)
	}
	h.addPGPKey("pgp-acc-c", "acc-c", "FINGERPRINTC")

	if err := h.a.RemoveAccount("acc-c"); err != nil {
		t.Fatalf("RemoveAccount: %v", err)
	}
	if gotForm.Get("token") != "refresh-custom" {
		t.Errorf("revocation token = %q, want refresh-custom", gotForm.Get("token"))
	}
	if gotForm.Get("client_id") != "client-c" || gotForm.Get("client_secret") != "secret-c" {
		t.Errorf("revocation client creds = %q/%q", gotForm.Get("client_id"), gotForm.Get("client_secret"))
	}
	if keyringHas(t, "oauth_custom_provider:acc-c") {
		t.Error("custom provider record survived removal")
	}
	if keyringHas(t, "pgp:pgp-acc-c:private_key") {
		t.Error("PGP private key survived removal")
	}
	if keyringHas(t, "acc-c:refresh_token") {
		t.Error("refresh token survived removal")
	}
}

// Removal completes and local secrets are deleted even when the
// revocation endpoint errors.
func TestRemoveAccount_RevocationFailureStillRemoves(t *testing.T) {
	h := newRemovalHarness(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	h.addAccount("acc-c", "me@example.com", "")
	h.setMailTokens("acc-c", "custom", "refresh-custom")
	if err := h.a.credStore.SetCustomOAuthProvider("acc-c", credentials.CustomOAuthProvider{
		AuthURL:            srv.URL + "/authorize",
		TokenURL:           srv.URL + "/token",
		RevocationEndpoint: srv.URL + "/revoke",
		ClientID:           "client-c",
	}); err != nil {
		t.Fatal(err)
	}
	h.addPGPKey("pgp-acc-c", "acc-c", "FINGERPRINTC")

	if err := h.a.RemoveAccount("acc-c"); err != nil {
		t.Fatalf("RemoveAccount with failing revocation endpoint: %v", err)
	}
	if h.accountExists("acc-c") {
		t.Fatal("account still exists after removal")
	}
	if keyringHas(t, "acc-c:refresh_token") || keyringHas(t, "pgp:pgp-acc-c:private_key") {
		t.Error("secrets survived removal despite revocation failure")
	}
}

// Removal completes within the revocation timeout even when the
// endpoint hangs.
func TestRemoveAccount_RevocationTimeoutStillRemoves(t *testing.T) {
	h := newRemovalHarness(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(7 * time.Second):
		}
	}))
	defer func() { srv.CloseClientConnections(); srv.Close() }()

	h.addAccount("acc-c", "me@example.com", "")
	h.setMailTokens("acc-c", "custom", "refresh-custom")
	if err := h.a.credStore.SetCustomOAuthProvider("acc-c", credentials.CustomOAuthProvider{
		AuthURL:            srv.URL + "/authorize",
		TokenURL:           srv.URL + "/token",
		RevocationEndpoint: srv.URL + "/revoke",
		ClientID:           "client-c",
	}); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	if err := h.a.RemoveAccount("acc-c"); err != nil {
		t.Fatalf("RemoveAccount with hanging revocation endpoint: %v", err)
	}
	if elapsed := time.Since(start); elapsed > oauth2.RevocationTimeout+5*time.Second {
		t.Errorf("removal took %v, want bounded by revocation timeout %v", elapsed, oauth2.RevocationTimeout)
	}
	if h.accountExists("acc-c") || keyringHas(t, "acc-c:refresh_token") {
		t.Error("account or its refresh token survived removal")
	}
}

// Removing only a shared mailbox deletes its stored copy of the
// tokens but leaves the primary account (and its grant material)
// untouched. Removing the primary then cascades to the shared
// mailbox.
func TestRemoveAccount_SharedMailbox(t *testing.T) {
	h := newRemovalHarness(t)
	h.addAccount("acc-p", "me@outlook.com", "")
	h.addAccount("acc-s", "shared@outlook.com", "acc-p")
	h.setMailTokens("acc-p", "microsoft", "refresh-primary")
	// Shared mailbox holds a copy of the primary's tokens.
	h.setMailTokens("acc-s", "microsoft", "refresh-primary")
	h.addPGPKey("pgp-acc-s", "acc-s", "FINGERPRINTS")

	if err := h.a.RemoveAccount("acc-s"); err != nil {
		t.Fatalf("RemoveAccount(shared): %v", err)
	}
	if h.accountExists("acc-s") {
		t.Fatal("shared mailbox still exists")
	}
	if !h.accountExists("acc-p") {
		t.Fatal("primary account was removed with the shared mailbox")
	}
	if keyringHas(t, "acc-s:refresh_token") || keyringHas(t, "pgp:pgp-acc-s:private_key") {
		t.Error("shared mailbox secrets survived its removal")
	}
	if !keyringHas(t, "acc-p:refresh_token") {
		t.Error("primary account refresh token deleted by shared mailbox removal")
	}

	// Cascade: removing the primary removes a re-added shared mailbox.
	h.addAccount("acc-s2", "shared@outlook.com", "acc-p")
	h.setMailTokens("acc-s2", "microsoft", "refresh-primary")
	if err := h.a.RemoveAccount("acc-p"); err != nil {
		t.Fatalf("RemoveAccount(primary): %v", err)
	}
	if h.accountExists("acc-p") || h.accountExists("acc-s2") {
		t.Fatal("primary or cascaded shared mailbox still exists")
	}
	if keyringHas(t, "acc-p:refresh_token") || keyringHas(t, "acc-s2:refresh_token") {
		t.Error("tokens survived primary removal cascade")
	}
}
