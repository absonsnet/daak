package oauth2

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Endpoint transport policy (upstream Aerion v0.3.7 security item #17):
// OAuth endpoints must use https, with plain http allowed only on
// loopback hosts for local development. Authorization codes, refresh
// tokens, client secrets and bearer tokens all travel to these
// endpoints, so a clear-text endpoint anywhere on the path exposes the
// account. The check runs at setup (app.StartCustomOAuthFlow), on
// discovery (DiscoverOIDC, including the endpoints inside the returned
// document), when a custom provider is stored, and again at every use
// site (auth flow start, code exchange, token refresh, userinfo, JWKS)
// so a configuration stored before this policy existed fails with a
// clear error at use time instead of silently sending credentials in
// clear text. Stored configuration is never deleted by this check.

// ValidateOAuthEndpoint checks one endpoint URL against the transport
// policy. label names the endpoint in the error (for example "token
// endpoint") so the user can tell which configured value to fix.
func ValidateOAuthEndpoint(label, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("custom OAuth %s is missing: it must be an https URL (http is allowed only for localhost)", label)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("custom OAuth %s %q is not a valid URL: it must be an https URL (http is allowed only for localhost)", label, raw)
	}
	if u.User != nil {
		return fmt.Errorf("custom OAuth %s %q must not contain a user name or password: it must be an https URL (http is allowed only for localhost)", label, redactedEndpoint(u))
	}
	if u.Fragment != "" {
		return fmt.Errorf("custom OAuth %s %q must not contain a fragment: it must be an https URL (http is allowed only for localhost)", label, redactedEndpoint(u))
	}
	if port := u.Port(); port != "" {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return fmt.Errorf("custom OAuth %s %q has an invalid port: it must be an https URL (http is allowed only for localhost)", label, redactedEndpoint(u))
		}
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if IsLoopbackHost(u.Hostname()) {
			return nil
		}
	}
	return fmt.Errorf("custom OAuth %s %q must use https (http is allowed only for localhost)", label, redactedEndpoint(u))
}

// redactedEndpoint renders scheme, host and path only, so an error
// message naming the endpoint cannot echo a query string the user may
// have pasted credentials into.
func redactedEndpoint(u *url.URL) string {
	return u.Scheme + "://" + u.Host + u.EscapedPath()
}

// IsLoopbackHost reports whether host is a loopback host: the name
// "localhost", any 127.0.0.0/8 address, or ::1. Other names are never
// resolved here — a name that merely resolves to a loopback address
// today could resolve elsewhere tomorrow, so only the literal forms
// qualify.
func IsLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ValidateProviderEndpoints checks every endpoint a provider config
// carries: authorization and token (required), userinfo and JWKS
// (when set). Shipped providers are https by construction, so this is
// a no-op for them and a hard gate for custom providers.
func ValidateProviderEndpoints(p ProviderConfig) error {
	if err := ValidateOAuthEndpoint("authorization endpoint", p.AuthURL); err != nil {
		return err
	}
	if err := ValidateOAuthEndpoint("token endpoint", p.TokenURL); err != nil {
		return err
	}
	if strings.TrimSpace(p.UserinfoEndpoint) != "" {
		if err := ValidateOAuthEndpoint("userinfo endpoint", p.UserinfoEndpoint); err != nil {
			return err
		}
	}
	if strings.TrimSpace(p.JWKSURL) != "" {
		if err := ValidateOAuthEndpoint("JWKS endpoint", p.JWKSURL); err != nil {
			return err
		}
	}
	return nil
}

// ValidateCustomOAuthEndpoints checks the endpoint triple a custom
// ("bring your own app") provider is configured with. Userinfo is
// optional; authorization and token are not.
func ValidateCustomOAuthEndpoints(authURL, tokenURL, userinfoURL string) error {
	return ValidateProviderEndpoints(ProviderConfig{
		AuthURL:          authURL,
		TokenURL:         tokenURL,
		UserinfoEndpoint: userinfoURL,
	})
}

// checkOAuthRedirect is the http.Client redirect policy for OAuth
// endpoint requests: a redirect may not downgrade the request to a
// clear-text endpoint, otherwise an https endpoint could bounce the
// refresh token or bearer token to plain http. The redirect cap
// mirrors net/http's default.
func checkOAuthRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after 10 redirects")
	}
	return ValidateOAuthEndpoint("redirect target", req.URL.String())
}
