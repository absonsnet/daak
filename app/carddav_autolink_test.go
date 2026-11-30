package app

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/absonsnet/daak/internal/account"
	"github.com/absonsnet/daak/internal/carddav"
	"github.com/absonsnet/daak/internal/credentials"
	"github.com/absonsnet/daak/internal/database"
	"github.com/absonsnet/daak/internal/oauth2"
)

// autoLinkHarness builds a minimal App against a temp DB: just the stores
// AutoLinkAccountContactSource and CompleteOAuthAccountSetup touch. The
// syncer has no token getters, so the initial sync the link triggers
// fails fast in its background goroutine and only records a sync error —
// the tests assert on the source rows, never on sync state.
type autoLinkHarness struct {
	t  *testing.T
	a  *App
	db *database.DB
}

func newAutoLinkHarness(t *testing.T) *autoLinkHarness {
	t.Helper()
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
	carddavStore := carddav.NewStore(db.DB)
	a := &App{
		db:            db,
		accountStore:  account.NewStore(db),
		credStore:     credStore,
		carddavStore:  carddavStore,
		carddavSyncer: carddav.NewSyncer(carddavStore, credStore),
	}
	return &autoLinkHarness{t: t, a: a, db: db}
}

// addMailAccount inserts an account row plus (for OAuth accounts) mail
// tokens under the provider's mail client config, mirroring what the
// account-add flow persists.
func (h *autoLinkHarness) addMailAccount(id, email string, authType account.AuthType, provider string) {
	h.t.Helper()
	if _, err := h.db.Exec(`INSERT INTO accounts (id, name, email, imap_host, smtp_host, username, auth_type) VALUES (?, 'Me', ?, 'imap.example.com', 'smtp.example.com', ?, ?)`,
		id, email, email, string(authType)); err != nil {
		h.t.Fatal(err)
	}
	if authType == account.AuthOAuth2 {
		scopes := []string{"https://mail.google.com/"}
		if provider == "google" {
			scopes = append(scopes,
				"https://www.googleapis.com/auth/contacts.readonly",
				"https://www.googleapis.com/auth/contacts.other.readonly",
			)
		}
		if err := h.a.credStore.SetOAuthTokens(id, &credentials.OAuthTokens{
			Provider:     provider,
			AccessToken:  "tok-1",
			RefreshToken: "refresh-1",
			ExpiresAt:    time.Now().Add(2 * time.Hour),
			Scopes:       scopes,
		}); err != nil {
			h.t.Fatal(err)
		}
	}
}

// sourcesForAccount returns the contact sources linked to an account.
func (h *autoLinkHarness) sourcesForAccount(accountID string) int {
	h.t.Helper()
	sources, err := h.a.carddavStore.ListSources()
	if err != nil {
		h.t.Fatal(err)
	}
	n := 0
	for _, s := range sources {
		if s.AccountID != nil && *s.AccountID == accountID {
			n++
		}
	}
	return n
}

// hasContactsGrantRow reports whether any tokens were ever stored under a
// contacts-only client config for the account — i.e. whether auto-link
// requested a new (contacts) grant instead of reusing the mail grant.
func (h *autoLinkHarness) hasContactsGrantRow(accountID string) bool {
	h.t.Helper()
	var n int
	err := h.db.DB.QueryRow(
		`SELECT COUNT(*) FROM oauth_tokens WHERE account_id = ? AND client_config_id LIKE '%-contacts'`,
		accountID).Scan(&n)
	if err != nil {
		h.t.Fatal(err)
	}
	return n > 0
}

func TestAutoLinkAccountContactSource_Google(t *testing.T) {
	h := newAutoLinkHarness(t)
	h.addMailAccount("acc-google", "me@gmail.com", account.AuthOAuth2, "google")

	linked, err := h.a.AutoLinkAccountContactSource("acc-google", "Me")
	if err != nil {
		t.Fatalf("AutoLinkAccountContactSource returned error: %v", err)
	}
	if !linked {
		t.Fatal("expected first auto-link of a Google account to link")
	}

	source, err := h.a.carddavStore.GetSourceByAccountID("acc-google")
	if err != nil {
		t.Fatal(err)
	}
	if source == nil {
		t.Fatal("expected a contact source for the Google account")
	}
	if source.AccountID == nil || *source.AccountID != "acc-google" {
		t.Errorf("source AccountID = %v, want acc-google", source.AccountID)
	}
	if string(source.Type) != "google" {
		t.Errorf("source Type = %q, want google", source.Type)
	}
	if !source.Enabled {
		t.Error("auto-linked source is not Enabled")
	}
	if source.Writable {
		t.Error("auto-linked source is Writable: write access must stay a separate step")
	}
	if source.SyncInterval != 60 {
		t.Errorf("source SyncInterval = %d, want 60", source.SyncInterval)
	}

	// Second call: idempotent — no duplicate source.
	linked, err = h.a.AutoLinkAccountContactSource("acc-google", "Me")
	if err != nil {
		t.Fatalf("second AutoLinkAccountContactSource returned error: %v", err)
	}
	if linked {
		t.Error("second auto-link reported linked=true, want false (already linked)")
	}
	if n := h.sourcesForAccount("acc-google"); n != 1 {
		t.Errorf("sources for account = %d, want 1 (duplicate created)", n)
	}

	// The underlying link is idempotent too: the post-add hook panel
	// routes through it, so clicking "Set up contacts" after auto-link
	// must succeed with the existing source instead of erroring.
	again, err := h.a.LinkAccountContactSource("acc-google", "Me", 60)
	if err != nil {
		t.Fatalf("second LinkAccountContactSource returned error: %v", err)
	}
	if again == nil || again.ID != source.ID {
		t.Errorf("second LinkAccountContactSource returned %v, want existing source %s", again, source.ID)
	}
	if n := h.sourcesForAccount("acc-google"); n != 1 {
		t.Errorf("sources for account = %d, want 1 after re-link", n)
	}
}

func TestAutoLinkAccountContactSource_MicrosoftSkipped(t *testing.T) {
	h := newAutoLinkHarness(t)
	h.addMailAccount("acc-ms", "me@outlook.com", account.AuthOAuth2, "microsoft")

	linked, err := h.a.AutoLinkAccountContactSource("acc-ms", "Me")
	if err != nil {
		t.Fatalf("AutoLinkAccountContactSource returned error: %v", err)
	}
	if linked {
		t.Error("Microsoft account was auto-linked: mail tokens cannot call Graph, the source could never sync")
	}
	if n := h.sourcesForAccount("acc-ms"); n != 0 {
		t.Errorf("sources for Microsoft account = %d, want 0", n)
	}
}

func TestAutoLinkAccountContactSource_NonOAuthSkipped(t *testing.T) {
	h := newAutoLinkHarness(t)
	h.addMailAccount("acc-imap", "me@example.org", account.AuthPassword, "")

	linked, err := h.a.AutoLinkAccountContactSource("acc-imap", "Me")
	if err != nil {
		t.Fatalf("AutoLinkAccountContactSource returned error: %v", err)
	}
	if linked {
		t.Error("password account was auto-linked, want no source")
	}
	if n := h.sourcesForAccount("acc-imap"); n != 0 {
		t.Errorf("sources for password account = %d, want 0", n)
	}
}

func TestAutoLinkAccountContactSource_NoContactsGrant(t *testing.T) {
	h := newAutoLinkHarness(t)
	h.addMailAccount("acc-google", "me@gmail.com", account.AuthOAuth2, "google")

	if _, err := h.a.AutoLinkAccountContactSource("acc-google", "Me"); err != nil {
		t.Fatal(err)
	}

	// Auto-link must reuse the mail grant: no tokens may appear under a
	// contacts client config, and the mail tokens' scopes must be
	// untouched (no write scope requested at account add).
	if h.hasContactsGrantRow("acc-google") {
		t.Error("auto-link stored tokens under a contacts client config: it must reuse the mail grant only")
	}
	tokens, err := h.a.credStore.GetOAuthTokens("acc-google")
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range tokens.Scopes {
		if scope == "https://www.googleapis.com/auth/contacts" {
			t.Error("mail tokens gained the contacts write scope through auto-link")
		}
	}
}

func TestCompleteOAuthAccountSetup_AutoLinksGoogleContacts(t *testing.T) {
	h := newAutoLinkHarness(t)
	h.a.pendingOAuthTokens = &oauth2.TokenResponse{
		AccessToken:  "at-1",
		RefreshToken: "rt-1",
		ExpiresIn:    3600,
	}
	h.a.pendingOAuthProvider = "google"
	h.a.pendingOAuthEmail = "me@gmail.com"

	acc, err := h.a.CompleteOAuthAccountSetup("google", "me@gmail.com", "Me", "Me", "#ffffff")
	if err != nil {
		t.Fatalf("CompleteOAuthAccountSetup returned error: %v", err)
	}

	source, err := h.a.carddavStore.GetSourceByAccountID(acc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if source == nil {
		t.Fatal("account add did not auto-link a contact source for the Google account")
	}
	if string(source.Type) != "google" {
		t.Errorf("source Type = %q, want google", source.Type)
	}
	if source.Writable {
		t.Error("auto-linked source is Writable: write access must stay a separate step")
	}
	if h.hasContactsGrantRow(acc.ID) {
		t.Error("account add stored tokens under a contacts client config")
	}
}

func TestCompleteOAuthAccountSetup_DoesNotAutoLinkMicrosoft(t *testing.T) {
	h := newAutoLinkHarness(t)
	h.a.pendingOAuthTokens = &oauth2.TokenResponse{
		AccessToken:  "at-1",
		RefreshToken: "rt-1",
		ExpiresIn:    3600,
	}
	h.a.pendingOAuthProvider = "microsoft"
	h.a.pendingOAuthEmail = "me@outlook.com"

	acc, err := h.a.CompleteOAuthAccountSetup("microsoft", "me@outlook.com", "Me", "Me", "#ffffff")
	if err != nil {
		t.Fatalf("CompleteOAuthAccountSetup returned error: %v", err)
	}
	if n := h.sourcesForAccount(acc.ID); n != 0 {
		t.Errorf("sources for Microsoft account = %d, want 0 (mail tokens cannot call Graph)", n)
	}
}
