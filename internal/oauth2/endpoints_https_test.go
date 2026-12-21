package oauth2

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Upstream Aerion v0.3.7 security item #17: custom OAuth endpoints must
// use https (http only for loopback), checked on setup, discovery and
// every token refresh. These tests pin every use site, not just the
// setup form: a pre-existing stored http config must fail clearly at
// use time instead of sending codes, refresh tokens, client secrets or
// bearer tokens in clear text.

type recordingTransport struct {
	calls   []string
	handler func(req *http.Request) (*http.Response, error)
}

func (rt *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.calls = append(rt.calls, req.URL.String())
	return rt.handler(req)
}

func jsonResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func TestStartAuthFlowRejectsHTTPNonLoopbackEndpoints(t *testing.T) {
	cases := []struct {
		name     string
		provider *ProviderConfig
		wantIn   string
	}{
		{"http auth", &ProviderConfig{Name: "custom", AuthURL: "http://auth.example.com/authorize", TokenURL: "https://auth.example.com/token", ClientID: "id"}, "authorization endpoint"},
		{"http token", &ProviderConfig{Name: "custom", AuthURL: "https://auth.example.com/authorize", TokenURL: "http://auth.example.com/token", ClientID: "id"}, "token endpoint"},
		{"http userinfo", &ProviderConfig{Name: "custom", AuthURL: "https://auth.example.com/authorize", TokenURL: "https://auth.example.com/token", UserinfoEndpoint: "http://auth.example.com/userinfo", ClientID: "id"}, "userinfo endpoint"},
		{"malformed auth", &ProviderConfig{Name: "custom", AuthURL: "auth.example.com/authorize", TokenURL: "https://auth.example.com/token", ClientID: "id"}, "authorization endpoint"},
		{"ftp token", &ProviderConfig{Name: "custom", AuthURL: "https://auth.example.com/authorize", TokenURL: "ftp://auth.example.com/token", ClientID: "id"}, "token endpoint"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager()
			_, err := m.StartAuthFlowWithProvider(context.Background(), tc.provider)
			if err == nil {
				t.Fatalf("StartAuthFlowWithProvider(%+v) = nil error, want https rejection", tc.provider)
			}
			if !strings.Contains(err.Error(), tc.wantIn) || !strings.Contains(err.Error(), "https") {
				t.Errorf("error = %q, want it to name the %s and the https requirement", err.Error(), tc.wantIn)
			}
			if m.HasActiveSession() {
				t.Error("rejected flow left an active session behind")
			}
		})
	}
}

func TestStartAuthFlowAcceptsHTTPSAndLoopbackHTTP(t *testing.T) {
	for _, auth := range []string{
		"https://auth.example.com/authorize",
		"http://localhost:8080/authorize",
		"http://127.0.0.1:8080/authorize",
		"http://127.0.0.2:8080/authorize",
		"http://[::1]:8080/authorize",
	} {
		m := NewManager()
		p := &ProviderConfig{Name: "custom", AuthURL: auth, TokenURL: "https://auth.example.com/token", ClientID: "id"}
		if _, err := m.StartAuthFlowWithProvider(context.Background(), p); err != nil {
			t.Errorf("StartAuthFlowWithProvider(auth=%q): %v, want accepted", auth, err)
		}
		m.CancelAuthFlow()
	}
}

func TestRefreshRejectsPreExistingHTTPTokenEndpoint(t *testing.T) {
	rt := &recordingTransport{handler: func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, http.StatusOK, `{"access_token":"a","expires_in":3600}`), nil
	}}
	m := NewManager()
	m.httpClient = &http.Client{Transport: rt}
	provider := CustomProviderConfig("https://auth.example.com/authorize", "http://auth.example.com/token", "", nil, "id", "secret")
	_, err := m.RefreshTokenWithProvider(provider, "refresh-token")
	if err == nil {
		t.Fatal("RefreshTokenWithProvider with http token endpoint = nil error, want https rejection")
	}
	if !strings.Contains(err.Error(), "token endpoint") || !strings.Contains(err.Error(), "https") {
		t.Errorf("error = %q, want it to name the token endpoint and the https requirement", err.Error())
	}
	if len(rt.calls) != 0 {
		t.Errorf("refresh token was sent to %v despite the http endpoint", rt.calls)
	}
}

func TestExchangeCodeRejectsHTTPTokenEndpoint(t *testing.T) {
	rt := &recordingTransport{handler: func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, http.StatusOK, `{"access_token":"a","expires_in":3600}`), nil
	}}
	m := NewManager()
	m.httpClient = &http.Client{Transport: rt}
	provider := CustomProviderConfig("https://auth.example.com/authorize", "http://auth.example.com/token", "", nil, "id", "secret")
	if _, err := m.exchangeCode(provider, "code", "verifier", 1234); err == nil {
		t.Fatal("exchangeCode with http token endpoint = nil error, want https rejection")
	}
	if len(rt.calls) != 0 {
		t.Errorf("authorization code was sent to %v despite the http endpoint", rt.calls)
	}
}

func TestUserinfoRejectsHTTPEndpoint(t *testing.T) {
	rt := &recordingTransport{handler: func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, http.StatusOK, `{"email":"me@example.com"}`), nil
	}}
	m := NewManager()
	m.httpClient = &http.Client{Transport: rt}
	provider := CustomProviderConfig("https://auth.example.com/authorize", "https://auth.example.com/token", "http://auth.example.com/userinfo", nil, "id", "")
	_, err := m.getUserEmail(context.Background(), provider, &TokenResponse{AccessToken: "tok"}, "")
	if err == nil {
		t.Fatal("getUserEmail with http userinfo endpoint = nil error, want https rejection")
	}
	if !strings.Contains(err.Error(), "userinfo endpoint") || !strings.Contains(err.Error(), "https") {
		t.Errorf("error = %q, want it to name the userinfo endpoint and the https requirement", err.Error())
	}
	if len(rt.calls) != 0 {
		t.Errorf("bearer token was sent to %v despite the http endpoint", rt.calls)
	}
}

func TestFetchJWKSRejectsHTTPEndpoint(t *testing.T) {
	rt := &recordingTransport{handler: func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, http.StatusOK, `{"keys":[]}`), nil
	}}
	m := NewManager()
	m.httpClient = &http.Client{Transport: rt}
	if _, err := m.fetchJWKS(context.Background(), "http://auth.example.com/jwks"); err == nil {
		t.Fatal("fetchJWKS with http endpoint = nil error, want https rejection")
	}
	if len(rt.calls) != 0 {
		t.Errorf("JWKS was fetched from %v despite the http endpoint", rt.calls)
	}
}

func TestRefreshRejectsRedirectDowngradeToHTTP(t *testing.T) {
	rt := &recordingTransport{handler: func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "token.example.com" {
			resp := jsonResponse(req, http.StatusFound, "")
			resp.Header.Set("Location", "http://evil.example.com/token")
			return resp, nil
		}
		return jsonResponse(req, http.StatusOK, `{"access_token":"a","expires_in":3600}`), nil
	}}
	m := NewManager()
	m.httpClient.Transport = rt
	provider := CustomProviderConfig("https://auth.example.com/authorize", "https://token.example.com/token", "", nil, "id", "secret")
	_, err := m.RefreshTokenWithProvider(provider, "refresh-token")
	if err == nil {
		t.Fatal("refresh following an https-to-http redirect = nil error, want rejection")
	}
	for _, call := range rt.calls {
		if strings.HasPrefix(call, "http://evil.example.com") {
			t.Errorf("refresh token followed the downgrade redirect to %s", call)
		}
	}
}

func TestDiscoverOIDCRejectsHTTPEndpointsInDocument(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"issuer": "https://auth.example.com",
			"authorization_endpoint": "http://auth.example.com/authorize",
			"token_endpoint": "https://auth.example.com/token",
			"userinfo_endpoint": "https://auth.example.com/userinfo",
			"jwks_uri": "https://auth.example.com/jwks"
		}`))
	}))
	defer srv.Close()
	_, err := DiscoverOIDC(context.Background(), srv.URL)
	if err == nil {
		t.Fatal("DiscoverOIDC returning an http authorization endpoint = nil error, want https rejection")
	}
	if !strings.Contains(err.Error(), "authorization endpoint") || !strings.Contains(err.Error(), "https") {
		t.Errorf("error = %q, want it to name the authorization endpoint and the https requirement", err.Error())
	}
}

func TestDiscoverOIDCRejectsHTTPJWKSInDocument(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"issuer": "https://auth.example.com",
			"authorization_endpoint": "https://auth.example.com/authorize",
			"token_endpoint": "https://auth.example.com/token",
			"jwks_uri": "http://auth.example.com/jwks"
		}`))
	}))
	defer srv.Close()
	if _, err := DiscoverOIDC(context.Background(), srv.URL); err == nil {
		t.Fatal("DiscoverOIDC returning an http jwks_uri = nil error, want https rejection")
	}
}

func TestValidateOAuthEndpointPolicy(t *testing.T) {
	accept := []string{
		"https://auth.example.com/authorize",
		"https://auth.example.com:8443/authorize?x=1",
		"http://localhost/authorize",
		"http://LOCALHOST:8080/authorize",
		"http://localhost.:8080/authorize",
		"http://127.0.0.1/authorize",
		"http://127.255.0.9:8080/authorize",
		"http://[::1]:8080/authorize",
	}
	for _, raw := range accept {
		if err := ValidateOAuthEndpoint("token endpoint", raw); err != nil {
			t.Errorf("ValidateOAuthEndpoint(%q) = %v, want accepted", raw, err)
		}
	}
	reject := []string{
		"",
		"   ",
		"auth.example.com/authorize",
		"//auth.example.com/authorize",
		"http://auth.example.com/authorize",
		"http://192.168.1.10/authorize",
		"http://10.0.0.5/authorize",
		"http://[::2]/authorize",
		"http://0.0.0.0/authorize",
		"http://localhost.evil.example.com/authorize",
		"ftp://auth.example.com/authorize",
		"javascript:alert(1)",
		"https://user:pass@auth.example.com/authorize",
		"https://auth.example.com/authorize#fragment",
		"https://auth.example.com:99999/authorize",
		"https://",
		"://auth.example.com/authorize",
	}
	for _, raw := range reject {
		err := ValidateOAuthEndpoint("token endpoint", raw)
		if err == nil {
			t.Errorf("ValidateOAuthEndpoint(%q) = nil, want rejection", raw)
			continue
		}
		if !strings.Contains(err.Error(), "token endpoint") || !strings.Contains(err.Error(), "https") {
			t.Errorf("ValidateOAuthEndpoint(%q) error = %q, want it to name the endpoint and https", raw, err.Error())
		}
		if strings.Contains(err.Error(), ":pass@") {
			t.Errorf("ValidateOAuthEndpoint(%q) error leaks the URL password: %q", raw, err.Error())
		}
	}
}
