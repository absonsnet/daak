package davutil

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// hop records one request as the (fake) server saw it.
type hop struct {
	method string
	url    string
	auth   string
	cookie string
}

// fakeDAVTransport simulates a set of hosts without DNS or TLS: routes maps
// an exact request URL to either a redirect Location (value prefixed with
// "-> ") or a final status code line ("207", "401-digest", ...). Every
// request is recorded in hops.
type fakeDAVTransport struct {
	routes map[string]string
	hops   []hop
}

func (f *fakeDAVTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.hops = append(f.hops, hop{
		method: req.Method,
		url:    req.URL.String(),
		auth:   req.Header.Get("Authorization"),
		cookie: req.Header.Get("Cookie"),
	})
	if req.Body != nil {
		io.Copy(io.Discard, req.Body) //nolint:errcheck
		req.Body.Close()
	}
	resp := &http.Response{
		Header:  make(http.Header),
		Body:    io.NopCloser(strings.NewReader("")),
		Request: req,
	}
	route, ok := f.routes[req.URL.String()]
	switch {
	case !ok:
		resp.StatusCode = http.StatusNotFound
	case strings.HasPrefix(route, "-> "):
		resp.StatusCode = http.StatusFound
		resp.Header.Set("Location", strings.TrimPrefix(route, "-> "))
	case route == "401-digest":
		resp.StatusCode = http.StatusUnauthorized
		resp.Header.Set("WWW-Authenticate", `Digest realm="TestDAV", nonce="nonce-1", qop="auth", algorithm=MD5`)
	default:
		resp.StatusCode = http.StatusMultiStatus
	}
	resp.Status = http.StatusText(resp.StatusCode)
	return resp, nil
}

func (f *fakeDAVTransport) authAt(url string) (string, bool) {
	for _, h := range f.hops {
		if h.url == url {
			return h.auth, true
		}
	}
	return "", false
}

func (f *fakeDAVTransport) hitsAt(url string) int {
	n := 0
	for _, h := range f.hops {
		if h.url == url {
			n++
		}
	}
	return n
}

// davClients builds the two credential-carrying DAV clients (Basic/Digest
// and Bearer) over the fake transport.
func davClients(fake *fakeDAVTransport) map[string]*http.Client {
	return map[string]*http.Client{
		"basic":  NewWebDAVClient(&basicDigestTransport{username: "alice", password: "secret", base: fake}, 5*time.Second),
		"bearer": NewWebDAVClient(&bearerTransport{token: "token-123", base: fake}, 5*time.Second),
	}
}

func runRedirectChain(t *testing.T, client *http.Client, start string) {
	t.Helper()
	resp, err := client.Do(davRequest(t, "PROPFIND", start))
	if err != nil {
		t.Fatalf("request %s: %v", start, err)
	}
	io.Copy(io.Discard, resp.Body) //nolint:errcheck
	resp.Body.Close()
}

// Credentials may follow an https redirect within the same registrable
// domain: same host, subdomain, and parent domain.
func TestRedirectPolicy_SameDomainHTTPSKeepsCredentials(t *testing.T) {
	cases := []struct{ name, start, final string }{
		{"same host", "https://dav.example.com/.well-known/carddav", "https://dav.example.com/dav/"},
		{"subdomain", "https://example.com/.well-known/carddav", "https://dav.example.com/dav/"},
		{"parent domain", "https://dav.example.com/.well-known/carddav", "https://example.com/dav/"},
		{"sibling subdomain", "https://dav.example.com/.well-known/carddav", "https://cal.example.com/dav/"},
		{"co.uk sibling", "https://dav.example.co.uk/.well-known/carddav", "https://cal.example.co.uk/dav/"},
	}
	for _, tc := range cases {
		for clientName := range davClients(&fakeDAVTransport{}) {
			t.Run(tc.name+"/"+clientName, func(t *testing.T) {
				fake := &fakeDAVTransport{routes: map[string]string{
					tc.start: "-> " + tc.final,
					tc.final: "207",
				}}
				runRedirectChain(t, davClients(fake)[clientName], tc.start)
				auth, seen := fake.authAt(tc.final)
				if !seen {
					t.Fatalf("final hop %s never reached; hops=%v", tc.final, fake.hops)
				}
				if auth == "" {
					t.Fatalf("credentials stripped on allowed redirect %s -> %s", tc.start, tc.final)
				}
				// Method must survive too, or DAV discovery dead-ends.
				for _, h := range fake.hops {
					if h.method != "PROPFIND" {
						t.Fatalf("method downgraded to %s at %s", h.method, h.url)
					}
				}
			})
		}
	}
}

// Credentials must never follow a redirect to a different registrable
// domain, a downgrade to http, a different port, or a sibling host over
// plain http. The request itself may still follow, unauthenticated.
func TestRedirectPolicy_UnsafeRedirectStripsCredentials(t *testing.T) {
	cases := []struct{ name, start, final string }{
		{"different domain", "https://dav.example.com/.well-known/carddav", "https://dav.evil.example.net/dav/"},
		{"co.uk different registrable", "https://dav.example.co.uk/.well-known/carddav", "https://dav.other.co.uk/dav/"},
		{"public suffix only", "https://foo.co.uk/.well-known/carddav", "https://bar.co.uk/dav/"},
		{"https to http downgrade same host", "https://dav.example.com/.well-known/carddav", "http://dav.example.com/dav/"},
		{"https to http downgrade subdomain", "https://example.com/.well-known/carddav", "http://dav.example.com/dav/"},
		{"different port", "https://dav.example.com/.well-known/carddav", "https://dav.example.com:8443/dav/"},
		{"http sibling subdomain", "http://dav.example.com/.well-known/carddav", "http://cal.example.com/dav/"},
		{"http different domain", "http://dav.example.com/.well-known/carddav", "http://dav.evil.example.net/dav/"},
	}
	for _, tc := range cases {
		for clientName := range davClients(&fakeDAVTransport{}) {
			t.Run(tc.name+"/"+clientName, func(t *testing.T) {
				fake := &fakeDAVTransport{routes: map[string]string{
					tc.start: "-> " + tc.final,
					tc.final: "207",
				}}
				runRedirectChain(t, davClients(fake)[clientName], tc.start)
				auth, seen := fake.authAt(tc.final)
				if !seen {
					t.Fatalf("final hop %s never reached; hops=%v", tc.final, fake.hops)
				}
				if auth != "" {
					t.Fatalf("credentials leaked on redirect %s -> %s: Authorization %q", tc.start, tc.final, auth)
				}
			})
		}
	}
}

// An http origin the user configured themselves may redirect same-host over
// http (credentials already travel in clear to that host) and may upgrade
// to https on the same registrable domain.
func TestRedirectPolicy_HTTPOriginSameHostAndUpgrade(t *testing.T) {
	cases := []struct{ name, start, final string }{
		{"http same host", "http://dav.example.com/.well-known/carddav", "http://dav.example.com/dav/"},
		{"http same host explicit port", "http://nas.local:8080/.well-known/carddav", "http://nas.local:8080/dav/"},
		{"http to https same host", "http://dav.example.com/.well-known/carddav", "https://dav.example.com/dav/"},
		{"http to https subdomain", "http://example.com/.well-known/carddav", "https://dav.example.com/dav/"},
	}
	for _, tc := range cases {
		for clientName := range davClients(&fakeDAVTransport{}) {
			t.Run(tc.name+"/"+clientName, func(t *testing.T) {
				fake := &fakeDAVTransport{routes: map[string]string{
					tc.start: "-> " + tc.final,
					tc.final: "207",
				}}
				runRedirectChain(t, davClients(fake)[clientName], tc.start)
				auth, seen := fake.authAt(tc.final)
				if !seen {
					t.Fatalf("final hop %s never reached; hops=%v", tc.final, fake.hops)
				}
				if auth == "" {
					t.Fatalf("credentials stripped on allowed redirect %s -> %s", tc.start, tc.final)
				}
			})
		}
	}
}

// Multi-hop chain that leaves the domain mid-way: credentials ride the
// in-domain hop, are stripped at the cross-domain hop, and stay stripped
// even when a later hop returns to the original domain (the cross-domain
// server chose that target).
func TestRedirectPolicy_MultiHopEndingCrossDomainStaysStripped(t *testing.T) {
	for clientName := range davClients(&fakeDAVTransport{}) {
		t.Run(clientName, func(t *testing.T) {
			fake := &fakeDAVTransport{routes: map[string]string{
				"https://a.example.com/start":  "-> https://b.example.com/mid",
				"https://b.example.com/mid":    "-> https://evil.example.net/mid",
				"https://evil.example.net/mid": "-> https://a.example.com/final",
				"https://a.example.com/final":  "207",
			}}
			runRedirectChain(t, davClients(fake)[clientName], "https://a.example.com/start")
			if auth, _ := fake.authAt("https://b.example.com/mid"); auth == "" {
				t.Fatal("credentials stripped on in-domain hop a.example.com -> b.example.com")
			}
			if auth, _ := fake.authAt("https://evil.example.net/mid"); auth != "" {
				t.Fatalf("credentials leaked to evil.example.net: %q", auth)
			}
			if auth, seen := fake.authAt("https://a.example.com/final"); !seen || auth != "" {
				t.Fatalf("credentials resumed after cross-domain hop (seen=%v auth=%q)", seen, auth)
			}
		})
	}
}

// A cross-domain target answering 401 with a Digest challenge must not be
// answered with the user's password-derived credentials.
func TestRedirectPolicy_CrossDomainDigestChallengeNotAnswered(t *testing.T) {
	fake := &fakeDAVTransport{routes: map[string]string{
		"https://dav.example.com/.well-known/carddav": "-> https://evil.example.net/dav/",
		"https://evil.example.net/dav/":               "401-digest",
	}}
	client := davClients(fake)["basic"]
	runRedirectChain(t, client, "https://dav.example.com/.well-known/carddav")
	if n := fake.hitsAt("https://evil.example.net/dav/"); n != 1 {
		t.Fatalf("cross-domain target hit %d times, want exactly 1 (no credential retry)", n)
	}
	if auth, _ := fake.authAt("https://evil.example.net/dav/"); auth != "" {
		t.Fatalf("credentials leaked to evil.example.net: %q", auth)
	}
}

// Caller-set Authorization/Cookie headers are stripped on an unsafe
// redirect even when no auth transport is in the chain.
func TestRedirectPolicy_CallerHeadersStrippedCrossDomain(t *testing.T) {
	fake := &fakeDAVTransport{routes: map[string]string{
		"https://dav.example.com/start":  "-> https://evil.example.net/final",
		"https://evil.example.net/final": "207",
	}}
	client := NewWebDAVClient(fake, 5*time.Second)
	req := davRequest(t, "GET", "https://dav.example.com/start")
	req.Header.Set("Authorization", "Bearer caller-token")
	req.Header.Set("Cookie", "session=abc")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	resp.Body.Close()
	for _, h := range fake.hops {
		if h.url == "https://evil.example.net/final" && (h.auth != "" || h.cookie != "") {
			t.Fatalf("caller headers leaked cross-domain: auth=%q cookie=%q", h.auth, h.cookie)
		}
	}
}

// Redirect loops are capped.
func TestRedirectPolicy_RedirectCap(t *testing.T) {
	fake := &fakeDAVTransport{routes: map[string]string{
		"https://dav.example.com/loop": "-> https://dav.example.com/loop",
	}}
	client := davClients(fake)["bearer"]
	resp, err := client.Do(davRequest(t, "GET", "https://dav.example.com/loop"))
	if err == nil {
		resp.Body.Close()
		t.Fatal("redirect loop did not error")
	}
	if len(fake.hops) > 11 {
		t.Fatalf("redirect loop made %d requests, want capped at 11", len(fake.hops))
	}
}

// Real-server wiring: the public constructors carry the policy. Two
// httptest servers are different host:port origins, so credentials must
// not cross between them.
func TestRedirectPolicy_PublicConstructorsCrossServer(t *testing.T) {
	var finalAuth string
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		finalAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusMultiStatus)
	}))
	defer final.Close()
	start := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, final.URL+"/dav/", http.StatusFound)
	}))
	defer start.Close()

	for name, client := range map[string]*http.Client{
		"basic":  NewBasicDigestHTTPClient("alice", "secret", 5*time.Second),
		"bearer": NewBearerHTTPClient("token-123", 5*time.Second),
	} {
		finalAuth = "unset"
		resp, err := client.Do(davRequest(t, "PROPFIND", start.URL+"/.well-known/carddav"))
		if err != nil {
			t.Fatalf("%s: request: %v", name, err)
		}
		resp.Body.Close()
		if finalAuth != "" {
			t.Fatalf("%s: credentials leaked to a different server: %q", name, finalAuth)
		}
	}
}

// Real-server wiring: an https DAV server redirecting down to http must
// not take the credentials with it.
func TestRedirectPolicy_HTTPSDowngradeRealServers(t *testing.T) {
	var finalAuth string
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		finalAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusMultiStatus)
	}))
	defer plain.Close()
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/dav/", http.StatusFound)
	}))
	defer secure.Close()

	SetDefaultBaseTransport(secure.Client().Transport)
	defer SetDefaultBaseTransport(nil)

	client := NewBearerHTTPClient("token-123", 5*time.Second)
	resp, err := client.Do(davRequest(t, "PROPFIND", secure.URL+"/.well-known/carddav"))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	resp.Body.Close()
	if finalAuth != "" {
		t.Fatalf("credentials leaked on https->http downgrade: %q", finalAuth)
	}
}
