package oauth2

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// GoogleRevocationURL is Google's RFC 7009 token revocation endpoint.
// Revoking a refresh token there revokes the whole grant for that
// user + client, including every access token issued from it.
const GoogleRevocationURL = "https://oauth2.googleapis.com/revoke"

// RevocationTimeout bounds a single best-effort revocation call made
// during account removal. Removal must never hang on a provider that
// is unreachable: the caller logs the failure and carries on deleting
// the locally stored secrets.
const RevocationTimeout = 5 * time.Second

// RevocationURLForProvider returns the RFC 7009 revocation endpoint for
// a shipped provider name (mail, contacts and calendar variants), or
// "" when the provider offers no way for an app to revoke its own
// grant. Microsoft's identity platform has no revocation endpoint:
// the only Microsoft-side option, Graph's revokeSignInSessions, signs
// the user out of every app and device, which removing one account
// from Daak must never do. Microsoft grants therefore end by deleting
// the stored tokens; the user can withdraw consent in their Microsoft
// account settings.
func RevocationURLForProvider(provider string) string {
	switch provider {
	case "google", "google-mail", "google-contacts", "google-calendar":
		return GoogleRevocationURL
	default:
		return ""
	}
}

// RevokeToken asks a provider's revocation endpoint to invalidate a
// refresh token (RFC 7009). Client credentials are sent when known:
// confidential clients must authenticate, public clients identify
// themselves with client_id alone. The endpoint must be https, except
// for loopback hosts (self-hosted providers under test, mirroring the
// discovery rule). A nil client uses a default client bounded by
// RevocationTimeout; ctx should carry its own deadline too.
func RevokeToken(ctx context.Context, client *http.Client, endpoint, refreshToken, clientID, clientSecret string) error {
	if endpoint == "" {
		return fmt.Errorf("oauth2: no revocation endpoint")
	}
	if refreshToken == "" {
		return fmt.Errorf("oauth2: no refresh token to revoke")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return fmt.Errorf("oauth2: invalid revocation endpoint %q", endpoint)
	}
	host := u.Hostname()
	isLoopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback) {
		return fmt.Errorf("oauth2: revocation endpoint must use https")
	}

	form := url.Values{}
	form.Set("token", refreshToken)
	form.Set("token_type_hint", "refresh_token")
	if clientID != "" {
		form.Set("client_id", clientID)
	}
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	// Never follow a redirect to a clear-text endpoint: the request
	// body carries the refresh token and possibly the client secret.
	// Same policy as every other OAuth endpoint request.
	if client == nil {
		client = &http.Client{Timeout: RevocationTimeout, CheckRedirect: checkOAuthRedirect}
	} else {
		clone := *client
		previous := clone.CheckRedirect
		clone.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if err := checkOAuthRedirect(req, via); err != nil {
				return err
			}
			if previous != nil {
				return previous(req, via)
			}
			return nil
		}
		client = &clone
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("oauth2: revocation request failed: %w", err)
	}
	defer resp.Body.Close()
	// Drain a bounded amount so the connection can be reused; the body
	// itself is never surfaced (it can echo provider internals).
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("oauth2: revocation endpoint returned %d", resp.StatusCode)
	}
	return nil
}

// DiscoverRevocationEndpoint best-effort resolves a custom provider's
// revocation endpoint from its discovery document. The issuer is not
// stored for custom accounts, so discovery is tried against the
// authorization endpoint's origin; the document is only trusted when
// its token endpoint matches the account's stored token endpoint, so
// a document served by some other service on the same host cannot
// redirect the refresh token to a third party. Returns "" when no
// endpoint can be established.
func DiscoverRevocationEndpoint(ctx context.Context, authURL, tokenURL string) string {
	u, err := url.Parse(authURL)
	if err != nil || u.Host == "" {
		return ""
	}
	origin := u.Scheme + "://" + u.Host
	doc, err := DiscoverOIDC(ctx, origin)
	if err != nil {
		return ""
	}
	if doc.RevocationEndpoint == "" || doc.TokenEndpoint != tokenURL {
		return ""
	}
	return doc.RevocationEndpoint
}
