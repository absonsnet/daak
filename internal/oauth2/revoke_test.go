package oauth2

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestRevokeToken_PostsRefreshToken(t *testing.T) {
	var gotForm url.Values
	var gotContentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentType = r.Header.Get("Content-Type")
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		gotForm = r.PostForm
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	err := RevokeToken(context.Background(), srv.Client(), srv.URL, "refresh-123", "client-1", "secret-1")
	if err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if gotContentType != "application/x-www-form-urlencoded" {
		t.Errorf("Content-Type = %q", gotContentType)
	}
	if got := gotForm.Get("token"); got != "refresh-123" {
		t.Errorf("token = %q, want refresh-123", got)
	}
	if got := gotForm.Get("token_type_hint"); got != "refresh_token" {
		t.Errorf("token_type_hint = %q, want refresh_token", got)
	}
	if got := gotForm.Get("client_id"); got != "client-1" {
		t.Errorf("client_id = %q, want client-1", got)
	}
	if got := gotForm.Get("client_secret"); got != "secret-1" {
		t.Errorf("client_secret = %q, want secret-1", got)
	}
}

func TestRevokeToken_ProviderError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()

	if err := RevokeToken(context.Background(), srv.Client(), srv.URL, "refresh-123", "", ""); err == nil {
		t.Fatal("RevokeToken with 500 response succeeded, want error")
	}
}

func TestRevokeToken_Timeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := RevokeToken(ctx, srv.Client(), srv.URL, "refresh-123", "", ""); err == nil {
		t.Fatal("RevokeToken against hanging endpoint succeeded, want timeout error")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("RevokeToken took %v, want it bounded by the context deadline", elapsed)
	}
}

func TestRevokeToken_RefusesPlainHTTPNonLoopback(t *testing.T) {
	err := RevokeToken(context.Background(), nil, "http://provider.example.com/revoke", "refresh-123", "", "")
	if err == nil {
		t.Fatal("RevokeToken over plain http to a public host succeeded, want refusal")
	}
}

func TestRevocationURLForProvider(t *testing.T) {
	for _, provider := range []string{"google", "google-mail", "google-contacts", "google-calendar"} {
		if got := RevocationURLForProvider(provider); got != GoogleRevocationURL {
			t.Errorf("RevocationURLForProvider(%q) = %q, want %q", provider, got, GoogleRevocationURL)
		}
	}
	// Microsoft has no per-app revocation endpoint; custom providers
	// resolve theirs from discovery, not from this table.
	for _, provider := range []string{"microsoft", "microsoft-mail", "microsoft-contacts", "microsoft-calendar", "custom", ""} {
		if got := RevocationURLForProvider(provider); got != "" {
			t.Errorf("RevocationURLForProvider(%q) = %q, want empty", provider, got)
		}
	}
	if GoogleProvider().RevocationURL != GoogleRevocationURL {
		t.Errorf("GoogleProvider().RevocationURL = %q, want %q", GoogleProvider().RevocationURL, GoogleRevocationURL)
	}
	if MicrosoftProvider().RevocationURL != "" {
		t.Errorf("MicrosoftProvider().RevocationURL = %q, want empty", MicrosoftProvider().RevocationURL)
	}
}

func TestDiscoverRevocationEndpoint(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"authorization_endpoint": "` + srv.URL + `/authorize",
			"token_endpoint": "` + srv.URL + `/token",
			"revocation_endpoint": "` + srv.URL + `/revoke",
			"issuer": "` + srv.URL + `"
		}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	if got := DiscoverRevocationEndpoint(ctx, srv.URL+"/authorize", srv.URL+"/token"); got != srv.URL+"/revoke" {
		t.Errorf("DiscoverRevocationEndpoint = %q, want %q", got, srv.URL+"/revoke")
	}
	// A discovery document whose token endpoint does not match the
	// account's stored one must not be trusted with the refresh token.
	if got := DiscoverRevocationEndpoint(ctx, srv.URL+"/authorize", "https://other.example.com/token"); got != "" {
		t.Errorf("DiscoverRevocationEndpoint with mismatched token endpoint = %q, want empty", got)
	}
}

// A revocation endpoint must not bounce the refresh token (and client
// secret) to a clear-text redirect target.
func TestRevokeToken_RefusesRedirectDowngrade(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://provider.example.com/revoke", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := RevokeToken(ctx, srv.Client(), srv.URL, "refresh-123", "client-1", "secret-1")
	if err == nil {
		t.Fatal("RevokeToken followed https->http redirect, want refusal")
	}
	if !strings.Contains(err.Error(), "https") {
		t.Fatalf("error = %v, want it to name the https requirement", err)
	}
}
