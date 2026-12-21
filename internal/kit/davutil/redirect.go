package davutil

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// Credential redirect policy (security item 4, upstream #13).
//
// DAV credentials in Daak are injected by RoundTrippers (Basic/Digest and
// Bearer in this package, the auth broker's refreshing transport, the
// contacts extension's refreshing transport) that sit INSIDE http.Client's
// redirect handling. The stdlib's own header stripping therefore never
// sees them: every redirected hop re-enters the transport and the
// credentials are re-injected whatever the target host or scheme. A DAV
// server (or anything able to answer for it) could redirect
// .well-known/carddav to an attacker host — or downgrade https to http —
// and harvest the password or bearer token.
//
// Policy: credentials follow a redirect only when the target stays on the
// same registrable domain (same host, a subdomain, or the parent domain,
// judged with the public-suffix list so co.uk-style suffixes are not a
// "domain") over https, on the same port. Two narrow exceptions for a
// plain-http origin the user configured themselves (LAN/self-hosted DAV):
// same-host http redirects keep credentials (they already travel in clear
// to that host; a redirect there exposes nothing new), and an http origin
// may upgrade to https on the same registrable domain. An https origin
// never downgrades, and credentials never move to a different host over
// http.
//
// Anything else: the request still follows (public DAV resources and
// discovery keep working), but unauthenticated — sensitive headers are
// stripped and a context flag tells every credential-injecting transport
// not to re-inject, including not answering a Digest/Bearer 401 challenge
// from the new origin. Suppression is sticky for the rest of the chain:
// a cross-domain hop that redirects back to the original domain does not
// regain credentials, because that target was chosen by the cross-domain
// server. Refusing the redirect outright was rejected: it would break
// legitimate unauthenticated follows for no extra credential safety.

type credentialsSuppressedKey struct{}

// WithCredentialsSuppressed marks ctx so credential-injecting transports
// must not add (or refresh-and-retry) credentials for requests carrying
// it. Set by the DAV redirect policy; exported so auth transports outside
// this package (auth broker, contacts extension) can honour it.
func WithCredentialsSuppressed(ctx context.Context) context.Context {
	return context.WithValue(ctx, credentialsSuppressedKey{}, true)
}

// CredentialsSuppressed reports whether ctx carries the suppression mark.
func CredentialsSuppressed(ctx context.Context) bool {
	suppressed, _ := ctx.Value(credentialsSuppressedKey{}).(bool)
	return suppressed
}

// maxRedirects caps stdlib redirect following for DAV clients (the
// method-preserving transport below has its own smaller hop budget).
const maxRedirects = 10

// checkRedirect is the http.Client.CheckRedirect hook installed on every
// davutil-built client (see NewWebDAVClient — the single constructor all
// CardDAV/CalDAV/discovery/autodiscovery clients funnel through).
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("davutil: stopped after %d redirects", maxRedirects)
	}
	// Userinfo in a redirect target is chosen by the redirecting server;
	// never let it become credentials for the next hop.
	if req.URL.User != nil {
		u := *req.URL
		u.User = nil
		req.URL = &u
	}
	anchor := via[0].URL
	// Suppression is sticky, but it cannot ride the request context
	// alone: net/http derives every redirect request's context from the
	// ORIGINAL request, discarding context values set for earlier hops.
	// Re-derive it from the via chain instead — if any earlier hop left
	// the trusted domain/scheme, credentials stay off for the rest of
	// the chain.
	sticky := CredentialsSuppressed(req.Context()) || !credentialsMayFollow(anchor, req.URL)
	for _, prev := range via[1:] {
		if !credentialsMayFollow(anchor, prev.URL) {
			sticky = true
			break
		}
	}
	if sticky {
		req.Header.Del("Authorization")
		req.Header.Del("Proxy-Authorization")
		req.Header.Del("Cookie")
		*req = *req.WithContext(WithCredentialsSuppressed(req.Context()))
	}
	return nil
}

// credentialsMayFollow reports whether credentials sent to `from` (the
// original request URL) may also be sent to redirect target `to`, per the
// policy above.
func credentialsMayFollow(from, to *url.URL) bool {
	if from == nil || to == nil {
		return false
	}
	fromScheme := strings.ToLower(from.Scheme)
	toScheme := strings.ToLower(to.Scheme)
	switch fromScheme {
	case "https":
		if toScheme != "https" {
			return false // never downgrade
		}
	case "http":
		if toScheme != "http" && toScheme != "https" {
			return false
		}
	default:
		return false
	}
	if !portsCompatible(fromScheme, from.Port(), toScheme, to.Port()) {
		return false
	}
	fromHost := normalizeHostname(from.Hostname())
	toHost := normalizeHostname(to.Hostname())
	if fromHost == "" || toHost == "" {
		return false
	}
	if fromHost == toHost {
		return true
	}
	// Moving to a different host is only allowed over https, within the
	// same registrable domain.
	if toScheme != "https" {
		return false
	}
	fromDomain, fromOK := registrableDomain(fromHost)
	toDomain, toOK := registrableDomain(toHost)
	return fromOK && toOK && fromDomain == toDomain
}

// portsCompatible compares effective ports. Equal ports pass; the one
// allowed change is the canonical http:80 -> https:443 upgrade. A move to
// any other port is a move to a different service and drops credentials.
func portsCompatible(fromScheme, fromPort, toScheme, toPort string) bool {
	from := effectivePort(fromScheme, fromPort)
	to := effectivePort(toScheme, toPort)
	if from == to {
		return true
	}
	return fromScheme == "http" && toScheme == "https" && from == "80" && to == "443"
}

func effectivePort(scheme, port string) string {
	if port != "" {
		return port
	}
	if scheme == "https" {
		return "443"
	}
	return "80"
}

func normalizeHostname(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

// registrableDomain returns the eTLD+1 for host, or false when the host
// has none (IP address, localhost, single label, or a bare public
// suffix). Such hosts only ever match by exact hostname equality.
func registrableDomain(host string) (string, bool) {
	if net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return "", false
	}
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil || domain == "" {
		return "", false
	}
	return domain, true
}

// redirectTransport preserves the request method across redirects for the
// read-only DAV discovery/query methods. Go's net/http downgrades any
// method to GET on 301/302/303 responses, so a server redirecting
// `.well-known/caldav` → `/dav/` never sees the follow-up PROPFIND and
// discovery dead-ends on a non-207 response (#363). Scope is deliberately
// narrow: only PROPFIND and REPORT are replayed, and only where the
// credential policy above allows credentials to follow (same
// scheme+host, or same registrable domain over https) — so a replayed hop
// re-entering the auth transport cannot leak credentials or the request
// body to a new origin. Everything else — other methods, 303
// (spec-mandated GET), unsafe Locations — passes through untouched so the
// stdlib client applies its usual semantics plus checkRedirect.
type redirectTransport struct {
	base http.RoundTripper
}

const redirectMaxHops = 5

func methodPreservesRedirect(method string) bool {
	switch method {
	case "PROPFIND", "REPORT":
		return true
	}
	return false
}

func statusPreservesRedirect(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// RoundTrip implements http.RoundTripper.
func (t *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = defaultBaseTransport()
	}
	if !methodPreservesRedirect(req.Method) {
		return base.RoundTrip(req)
	}

	current := req
	for hop := 0; hop < redirectMaxHops; hop++ {
		resp, err := base.RoundTrip(current)
		if err != nil {
			return resp, err
		}
		if !statusPreservesRedirect(resp.StatusCode) {
			return resp, nil
		}
		location, err := resp.Location()
		if err != nil {
			return resp, nil
		}
		sameOrigin := location.Scheme == current.URL.Scheme && location.Host == current.URL.Host
		if !sameOrigin && (CredentialsSuppressed(current.Context()) || !credentialsMayFollow(current.URL, location)) {
			// Redirect the credential policy does not trust with
			// credentials (or credentials already suppressed earlier in
			// the chain) — hand it back so the stdlib client follows
			// without replaying the method/body, and checkRedirect
			// strips credentials.
			return resp, nil
		}
		// A consumed body must be replayable for the next hop.
		if current.Body != nil && current.GetBody == nil {
			return resp, nil
		}

		io.Copy(io.Discard, resp.Body) //nolint:errcheck // best-effort drain for connection reuse
		resp.Body.Close()

		next := current.Clone(current.Context())
		if location.User != nil {
			// Server-chosen userinfo must not become credentials.
			loc := *location
			loc.User = nil
			location = &loc
		}
		next.URL = location
		next.Host = ""
		if current.GetBody != nil {
			body, bodyErr := current.GetBody()
			if bodyErr != nil {
				return nil, bodyErr
			}
			next.Body = body
			next.GetBody = current.GetBody
		}
		current = next
	}

	// Hop limit exhausted — issue the final request and return whatever comes
	// back (a persistent redirect loop surfaces as the redirect response).
	return base.RoundTrip(current)
}
