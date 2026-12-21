package credentials

import (
	"encoding/json"
	"strings"
	"testing"
)

// Upstream Aerion v0.3.7 security item #17: a new custom OAuth
// provider with clear-text endpoints must not be persisted, while a
// record stored before the policy is neither deleted nor hidden — it
// is refused at use time by the OAuth manager with a clear https
// error.

func TestSetCustomOAuthProviderRejectsHTTPEndpoints(t *testing.T) {
	store := openTestStore(t)
	cases := []CustomOAuthProvider{
		{AuthURL: "http://auth.example.com/authorize", TokenURL: "https://auth.example.com/token", ClientID: "id"},
		{AuthURL: "https://auth.example.com/authorize", TokenURL: "http://auth.example.com/token", ClientID: "id"},
		{AuthURL: "https://auth.example.com/authorize", TokenURL: "https://auth.example.com/token", UserinfoEndpoint: "http://auth.example.com/userinfo", ClientID: "id"},
		{AuthURL: "not-a-url", TokenURL: "https://auth.example.com/token", ClientID: "id"},
	}
	for _, cfg := range cases {
		err := store.SetCustomOAuthProvider("acc-https", cfg)
		if err == nil {
			t.Errorf("SetCustomOAuthProvider(%+v) = nil error, want https rejection", cfg)
			continue
		}
		if !strings.Contains(err.Error(), "https") {
			t.Errorf("SetCustomOAuthProvider(%+v) error = %q, want the https requirement named", cfg, err.Error())
		}
	}
	if _, ok, err := store.GetCustomOAuthProvider("acc-https"); err != nil || ok {
		t.Errorf("rejected provider was stored anyway: ok=%v err=%v", ok, err)
	}
}

func TestSetCustomOAuthProviderAcceptsHTTPSAndLoopback(t *testing.T) {
	store := openTestStore(t)
	for _, cfg := range []CustomOAuthProvider{
		{AuthURL: "https://auth.example.com/authorize", TokenURL: "https://auth.example.com/token", UserinfoEndpoint: "https://auth.example.com/userinfo", ClientID: "id"},
		{AuthURL: "http://localhost:8080/authorize", TokenURL: "http://127.0.0.1:8080/token", UserinfoEndpoint: "http://[::1]:8080/userinfo", ClientID: "id"},
	} {
		if err := store.SetCustomOAuthProvider("acc-https", cfg); err != nil {
			t.Errorf("SetCustomOAuthProvider(%+v): %v, want accepted", cfg, err)
		}
	}
}

func TestGetCustomOAuthProviderKeepsPreExistingHTTPRecord(t *testing.T) {
	store := openTestStore(t)

	// Simulate a record stored before the https policy: write the
	// encrypted row directly, bypassing the setter's validation.
	legacy := CustomOAuthProvider{
		AuthURL:  "http://auth.example.com/authorize",
		TokenURL: "http://auth.example.com/token",
		ClientID: "id",
	}
	payload, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ensureCustomProvidersTable(); err != nil {
		t.Fatal(err)
	}
	encrypted, err := store.encryptor.Encrypt(string(payload))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(
		`INSERT INTO oauth_custom_providers (account_id, encrypted) VALUES (?, ?)`,
		"acc-legacy", encrypted,
	); err != nil {
		t.Fatal(err)
	}

	got, ok, err := store.GetCustomOAuthProvider("acc-legacy")
	if err != nil || !ok {
		t.Fatalf("GetCustomOAuthProvider(pre-existing http record): ok=%v err=%v, want the record preserved", ok, err)
	}
	if got.AuthURL != legacy.AuthURL || got.TokenURL != legacy.TokenURL || got.ClientID != legacy.ClientID {
		t.Errorf("pre-existing record = %+v, want unchanged %+v", got, legacy)
	}
}
