package oauth2

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Item #18: a callback request with the wrong (or no) state must not
// complete or kill the flow; the genuine callback afterwards still
// completes it.
func TestCallbackServerIgnoresWrongState(t *testing.T) {
	server := NewCallbackServer("expected-state")
	port, err := server.Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer server.Stop()

	done := make(chan *CallbackResult, 1)
	errs := make(chan error, 1)
	go func() {
		result, err := server.WaitForCallback(context.Background())
		if err != nil {
			errs <- err
			return
		}
		done <- result
	}()

	// Stray requests: wrong state, missing state, and a forged error.
	for _, q := range []string{
		"code=stray&state=wrong-state",
		"code=stray",
		"error=access_denied&state=wrong-state",
	} {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/callback?%s", port, q))
		if err != nil {
			t.Fatalf("stray callback %q: %v", q, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("stray callback %q: status %d, want 400", q, resp.StatusCode)
		}
	}

	select {
	case result := <-done:
		t.Fatalf("flow completed on a stray request: %+v", result)
	case err := <-errs:
		t.Fatalf("flow failed on a stray request: %v", err)
	case <-time.After(300 * time.Millisecond):
		// Still waiting, as required.
	}

	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/callback?code=genuine&state=expected-state", port))
	if err != nil {
		t.Fatalf("genuine callback: %v", err)
	}
	_ = resp.Body.Close()

	select {
	case result := <-done:
		if result.Code != "genuine" {
			t.Errorf("result code = %q, want genuine", result.Code)
		}
	case err := <-errs:
		t.Fatalf("genuine callback failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("genuine callback did not complete the flow")
	}
}

// Item #18: provider error text reflected in the callback page must be
// HTML-escaped.
func TestCallbackErrorPageEscapesMarkup(t *testing.T) {
	server := NewCallbackServer("expected-state")
	port, err := server.Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer server.Stop()

	payload := `<script>alert("xss")</script>`
	q := url.Values{
		"state":             {"expected-state"},
		"error":             {payload},
		"error_description": {`<img src=x onerror=alert(1)>`},
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/callback?%s", port, q.Encode()))
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if strings.Contains(string(body), payload) || strings.Contains(string(body), "<img src=x") {
		t.Errorf("error page reflects unescaped markup:\n%s", body)
	}
	if !strings.Contains(string(body), "&lt;script&gt;") {
		t.Errorf("error page does not contain the escaped error text:\n%s", body)
	}
}
