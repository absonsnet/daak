package oauth2

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// OIDCDiscovery is the subset of an OpenID Connect / OAuth 2.0 Authorization Server
// Metadata document that Daak needs to build a custom ("bring your own app") flow.
// Field names use the document's snake_case keys (OIDC Discovery / RFC 8414).
type OIDCDiscovery struct {
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	RevocationEndpoint    string `json:"revocation_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
	Issuer                string `json:"issuer"`
	JWKSURI               string `json:"jwks_uri"`
}

// discoveryPaths are tried in order: OIDC Discovery first, then RFC 8414's OAuth
// Authorization Server Metadata. Most modern servers (Stalwart, corporate IdPs)
// publish the former.
var discoveryPaths = []string{
	"/.well-known/openid-configuration",
	"/.well-known/oauth-authorization-server",
}

// DiscoverOIDC fetches OAuth/OIDC server metadata for the given issuer URL and returns
// the endpoints Daak needs. The issuer must be https (loopback hosts are allowed for
// self-hosted testing), and so must every endpoint inside the returned document —
// an https issuer handing out clear-text authorization/token/userinfo/JWKS endpoints
// would otherwise defeat the transport policy at setup time (upstream Aerion v0.3.7
// security item #17). Returns an error if neither well-known path yields a document
// with both an authorization and a token endpoint.
func DiscoverOIDC(ctx context.Context, issuer string) (OIDCDiscovery, error) {
	base := strings.TrimRight(strings.TrimSpace(issuer), "/")
	if base == "" {
		return OIDCDiscovery{}, fmt.Errorf("issuer URL is required")
	}
	if err := ValidateOAuthEndpoint("issuer URL", base); err != nil {
		return OIDCDiscovery{}, err
	}

	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: checkOAuthRedirect}
	var lastErr error
	for _, p := range discoveryPaths {
		doc, derr := fetchDiscovery(ctx, client, base+p)
		if derr != nil {
			lastErr = derr
			continue
		}
		if doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" {
			lastErr = fmt.Errorf("discovery document is missing an authorization or token endpoint")
			continue
		}
		if err := validateDiscoveryEndpoints(doc); err != nil {
			lastErr = err
			continue
		}
		return doc, nil
	}
	return OIDCDiscovery{}, fmt.Errorf("OIDC discovery failed: %w", lastErr)
}

// validateDiscoveryEndpoints applies the endpoint transport policy to
// every endpoint a discovery document carries, including the issuer
// identifier and JWKS URI that ID-token validation later trusts.
func validateDiscoveryEndpoints(doc OIDCDiscovery) error {
	if err := ValidateCustomOAuthEndpoints(doc.AuthorizationEndpoint, doc.TokenEndpoint, doc.UserinfoEndpoint); err != nil {
		return err
	}
	if strings.TrimSpace(doc.JWKSURI) != "" {
		if err := ValidateOAuthEndpoint("JWKS endpoint", doc.JWKSURI); err != nil {
			return err
		}
	}
	if strings.TrimSpace(doc.Issuer) != "" {
		if err := ValidateOAuthEndpoint("issuer URL", doc.Issuer); err != nil {
			return err
		}
	}
	return nil
}

func fetchDiscovery(ctx context.Context, client *http.Client, endpoint string) (OIDCDiscovery, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return OIDCDiscovery{}, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return OIDCDiscovery{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return OIDCDiscovery{}, fmt.Errorf("discovery request to %s returned %d", endpoint, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // 1 MiB cap
	if err != nil {
		return OIDCDiscovery{}, err
	}

	var doc OIDCDiscovery
	if err := json.Unmarshal(body, &doc); err != nil {
		return OIDCDiscovery{}, fmt.Errorf("failed to parse discovery document: %w", err)
	}
	return doc, nil
}
