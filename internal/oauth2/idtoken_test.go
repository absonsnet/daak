package oauth2

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Local JWKS test rig for ID-token validation (item #16): a generated
// RSA key served as a JWKS document, and tokens signed with it (or
// deliberately mis-signed / mis-claimed).
type idTokenTestRig struct {
	key      *rsa.PrivateKey
	otherKey *rsa.PrivateKey
	jwksURL  string
	issuer   string
	provider ProviderConfig
}

func newIDTokenTestRig(t *testing.T) *idTokenTestRig {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate other key: %v", err)
	}
	jwks := map[string]any{"keys": []map[string]any{{
		"kty": "RSA",
		"kid": "test-key-1",
		"use": "sig",
		"n":   base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes()),
	}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jwks)
	}))
	t.Cleanup(srv.Close)

	rig := &idTokenTestRig{key: key, otherKey: other, jwksURL: srv.URL, issuer: "https://issuer.example.com"}
	rig.provider = ProviderConfig{
		Name:     "test-provider",
		TokenURL: "https://issuer.example.com/token",
		ClientID: "test-client-id",
		Issuers:  []string{rig.issuer},
		JWKSURL:  srv.URL,
	}
	return rig
}

func (r *idTokenTestRig) claims() map[string]any {
	now := time.Now()
	return map[string]any{
		"iss":            r.issuer,
		"sub":            "user-123",
		"aud":            "test-client-id",
		"exp":            now.Add(time.Hour).Unix(),
		"iat":            now.Unix(),
		"nonce":          "test-nonce",
		"email":          "user@example.com",
		"email_verified": true,
	}
}

func signIDToken(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	header, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": "test-key-1", "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestValidateIDToken(t *testing.T) {
	rig := newIDTokenTestRig(t)
	m := NewManager()
	ctx := context.Background()

	t.Run("valid token accepted", func(t *testing.T) {
		claims, err := m.validateIDToken(ctx, rig.provider, signIDToken(t, rig.key, rig.claims()), "test-nonce")
		if err != nil {
			t.Fatalf("validateIDToken: %v", err)
		}
		if claims.Email != "user@example.com" {
			t.Errorf("email = %q, want user@example.com", claims.Email)
		}
	})

	reject := []struct {
		name   string
		mutate func(c map[string]any)
		key    *rsa.PrivateKey
		nonce  string
	}{
		{"bad signature", nil, rig.otherKey, "test-nonce"},
		{"wrong audience", func(c map[string]any) { c["aud"] = "someone-elses-client" }, nil, "test-nonce"},
		{"wrong issuer", func(c map[string]any) { c["iss"] = "https://evil.example.com" }, nil, "test-nonce"},
		{"expired", func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() }, nil, "test-nonce"},
		{"unverified email", func(c map[string]any) { c["email_verified"] = false }, nil, "test-nonce"},
		{"wrong nonce", nil, nil, "different-nonce"},
		{"missing nonce claim", func(c map[string]any) { delete(c, "nonce") }, nil, "test-nonce"},
	}
	for _, tc := range reject {
		t.Run(tc.name+" rejected", func(t *testing.T) {
			claims := rig.claims()
			if tc.mutate != nil {
				tc.mutate(claims)
			}
			key := tc.key
			if key == nil {
				key = rig.key
			}
			_, err := m.validateIDToken(ctx, rig.provider, signIDToken(t, key, claims), tc.nonce)
			if err == nil {
				t.Fatalf("validateIDToken accepted a token with %s", tc.name)
			}
			if errors.Is(err, errIDTokenKeysUnavailable) {
				t.Fatalf("%s: error = %v, want a hard rejection, not keys-unavailable", tc.name, err)
			}
		})
	}

	t.Run("audience array containing client accepted", func(t *testing.T) {
		claims := rig.claims()
		claims["aud"] = []string{"other", "test-client-id"}
		if _, err := m.validateIDToken(ctx, rig.provider, signIDToken(t, rig.key, claims), "test-nonce"); err != nil {
			t.Fatalf("validateIDToken: %v", err)
		}
	})

	t.Run("microsoft tenant issuer and stable subject", func(t *testing.T) {
		provider := rig.provider
		provider.Issuers = []string{"https://login.microsoftonline.com/{tid}/v2.0"}
		claims := rig.claims()
		claims["iss"] = "https://login.microsoftonline.com/tenant-1/v2.0"
		claims["tid"] = "tenant-1"
		claims["oid"] = "object-1"
		delete(claims, "email_verified") // Microsoft omits it
		got, err := m.validateIDToken(ctx, provider, signIDToken(t, rig.key, claims), "test-nonce")
		if err != nil {
			t.Fatalf("validateIDToken: %v", err)
		}
		if got.stableSubject() != "tenant-1:object-1" {
			t.Errorf("stableSubject = %q, want tenant-1:object-1", got.stableSubject())
		}
		// Issuer naming a different tenant than the tid claim: reject.
		claims["iss"] = "https://login.microsoftonline.com/tenant-2/v2.0"
		if _, err := m.validateIDToken(ctx, provider, signIDToken(t, rig.key, claims), "test-nonce"); err == nil {
			t.Fatal("validateIDToken accepted issuer/tid mismatch")
		}
	})

	t.Run("alg none rejected", func(t *testing.T) {
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
		payload, _ := json.Marshal(rig.claims())
		token := header + "." + base64.RawURLEncoding.EncodeToString(payload) + "."
		if _, err := m.validateIDToken(ctx, rig.provider, token, "test-nonce"); err == nil {
			t.Fatal("validateIDToken accepted alg=none token")
		}
	})
}

// getUserEmail must not fall back to userinfo (or trust the claim) when
// a present ID token fails validation; it may fall back when there is
// no ID token, and must record the stable subject only from a valid
// token.
func TestGetUserEmailIDTokenValidation(t *testing.T) {
	rig := newIDTokenTestRig(t)
	m := NewManager()
	ctx := context.Background()

	userinfo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"email":"userinfo@example.com"}`)
	}))
	defer userinfo.Close()
	provider := rig.provider
	provider.UserinfoEndpoint = userinfo.URL

	t.Run("invalid token is a hard rejection, no userinfo fallback", func(t *testing.T) {
		claims := rig.claims()
		claims["email"] = "attacker@example.com"
		tokens := &TokenResponse{AccessToken: "a", IDToken: signIDToken(t, rig.otherKey, claims)}
		_, err := m.getUserEmail(ctx, provider, tokens, "test-nonce")
		if !errors.Is(err, errIDTokenRejected) {
			t.Fatalf("getUserEmail error = %v, want errIDTokenRejected", err)
		}
		if tokens.StableSubject != "" {
			t.Errorf("StableSubject = %q from an invalid token, want empty", tokens.StableSubject)
		}
	})

	t.Run("valid token email wins and stable subject recorded", func(t *testing.T) {
		claims := rig.claims()
		claims["tid"] = "tenant-1"
		claims["oid"] = "object-1"
		tokens := &TokenResponse{AccessToken: "a", IDToken: signIDToken(t, rig.key, claims)}
		email, err := m.getUserEmail(ctx, provider, tokens, "test-nonce")
		if err != nil {
			t.Fatalf("getUserEmail: %v", err)
		}
		if email != "user@example.com" {
			t.Errorf("email = %q, want user@example.com", email)
		}
		if tokens.StableSubject != "tenant-1:object-1" {
			t.Errorf("StableSubject = %q, want tenant-1:object-1", tokens.StableSubject)
		}
	})

	t.Run("no ID token falls back to userinfo", func(t *testing.T) {
		tokens := &TokenResponse{AccessToken: "a"}
		email, err := m.getUserEmail(ctx, provider, tokens, "")
		if err != nil {
			t.Fatalf("getUserEmail: %v", err)
		}
		if email != "userinfo@example.com" {
			t.Errorf("email = %q, want userinfo@example.com", email)
		}
	})

	t.Run("keys unavailable falls back to userinfo without trusting claims", func(t *testing.T) {
		dead := provider
		dead.JWKSURL = "http://127.0.0.1:1/jwks"
		claims := rig.claims()
		claims["email"] = "untrusted@example.com"
		tokens := &TokenResponse{AccessToken: "a", IDToken: signIDToken(t, rig.key, claims)}
		email, err := m.getUserEmail(ctx, dead, tokens, "test-nonce")
		if err != nil {
			t.Fatalf("getUserEmail: %v", err)
		}
		if email != "userinfo@example.com" {
			t.Errorf("email = %q, want userinfo@example.com (claim must not be trusted)", email)
		}
	})
}
