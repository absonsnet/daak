package auth

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/absonsnet/daak/internal/kit/davutil"
)

// TestBearerRefreshTransport_CredentialsSuppressed: when the DAV redirect
// policy has stripped credentials for a hop (cross-domain or downgrade
// redirect), the broker transport must send the request unauthenticated —
// no token injection, no token-store read, no refresh-and-retry. The nil
// credStore proves the suppressed path never touches it.
func TestBearerRefreshTransport_CredentialsSuppressed(t *testing.T) {
	var seenAuth string
	base := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		seenAuth = req.Header.Get("Authorization")
		return &http.Response{
			Status:     "401 Unauthorized",
			StatusCode: http.StatusUnauthorized,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    req,
		}, nil
	})
	tr := &bearerRefreshTransport{base: base, accountID: "acct-1", clientConfigID: "custom-mail"}

	req, err := http.NewRequest(http.MethodGet, "https://evil.example.net/dav/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer caller-token")
	req = req.WithContext(davutil.WithCredentialsSuppressed(req.Context()))

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want the origin's 401 passed through", resp.StatusCode)
	}
	if seenAuth != "" {
		t.Fatalf("credentials sent despite suppression: %q", seenAuth)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
