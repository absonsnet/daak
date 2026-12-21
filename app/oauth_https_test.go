package app

import (
	"context"
	"strings"
	"testing"

	"github.com/absonsnet/daak/internal/oauth2"
)

// Upstream Aerion v0.3.7 security item #17: the custom OAuth setup
// entry point (also the re-authorization path for a stored custom
// provider) refuses clear-text endpoints with a clear error and does
// not stash a pending provider for a rejected attempt.
func TestStartCustomOAuthFlowRejectsHTTPEndpoints(t *testing.T) {
	cases := []struct {
		name                       string
		authURL, tokenURL, userURL string
		wantIn                     string
	}{
		{"http auth", "http://auth.example.com/authorize", "https://auth.example.com/token", "", "authorization endpoint"},
		{"http token", "https://auth.example.com/authorize", "http://auth.example.com/token", "", "token endpoint"},
		{"http userinfo", "https://auth.example.com/authorize", "https://auth.example.com/token", "http://auth.example.com/userinfo", "userinfo endpoint"},
		{"malformed auth", "auth.example.com/authorize", "https://auth.example.com/token", "", "authorization endpoint"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &App{ctx: context.Background(), oauth2Manager: oauth2.NewManager()}
			err := a.StartCustomOAuthFlow(tc.authURL, tc.tokenURL, tc.userURL, nil, "client-id", "")
			if err == nil {
				t.Fatal("StartCustomOAuthFlow = nil error, want https rejection")
			}
			if !strings.Contains(err.Error(), tc.wantIn) || !strings.Contains(err.Error(), "https") {
				t.Errorf("error = %q, want it to name the %s and the https requirement", err.Error(), tc.wantIn)
			}
			if a.pendingCustomProvider != nil {
				t.Error("rejected flow stashed a pending custom provider")
			}
			if a.oauth2Manager.HasActiveSession() {
				t.Error("rejected flow left an active OAuth session")
			}
		})
	}
}

func TestDiscoverOAuthProviderRejectsHTTPIssuer(t *testing.T) {
	a := &App{ctx: context.Background(), oauth2Manager: oauth2.NewManager()}
	_, err := a.DiscoverOAuthProvider("http://auth.example.com")
	if err == nil {
		t.Fatal("DiscoverOAuthProvider(http issuer) = nil error, want https rejection")
	}
	if !strings.Contains(err.Error(), "issuer") || !strings.Contains(err.Error(), "https") {
		t.Errorf("error = %q, want it to name the issuer URL and the https requirement", err.Error())
	}
}
