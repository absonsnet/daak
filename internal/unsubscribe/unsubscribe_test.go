package unsubscribe

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"
)

func TestParseOneClick(t *testing.T) {
	got := Parse("<https://news.example.com/unsub?id=123>, <mailto:unsub@example.com?subject=unsub-123>", true)
	if got.Method != MethodOneClick {
		t.Fatalf("Method = %q, want one_click", got.Method)
	}
	if got.URL != "https://news.example.com/unsub?id=123" {
		t.Fatalf("URL = %q", got.URL)
	}
	if got.Domain != "news.example.com" {
		t.Fatalf("Domain = %q", got.Domain)
	}
}

func TestParseHTTPSPlain(t *testing.T) {
	got := Parse("<https://news.example.com/unsub?id=123>", false)
	if got.Method != MethodBrowser {
		t.Fatalf("Method = %q, want browser", got.Method)
	}
	if got.URL != "https://news.example.com/unsub?id=123" {
		t.Fatalf("URL = %q", got.URL)
	}
}

func TestParseMailtoOnly(t *testing.T) {
	got := Parse("<mailto:unsub@example.com?subject=unsub-123>", false)
	if got.Method != MethodMailto {
		t.Fatalf("Method = %q, want mailto", got.Method)
	}
	if got.MailtoAddress != "unsub@example.com" {
		t.Fatalf("MailtoAddress = %q", got.MailtoAddress)
	}
	if got.MailtoSubject != "unsub-123" {
		t.Fatalf("MailtoSubject = %q", got.MailtoSubject)
	}
	if got.Domain != "example.com" {
		t.Fatalf("Domain = %q", got.Domain)
	}
}

func TestParseMailtoDefaultSubject(t *testing.T) {
	got := Parse("<mailto:leave@example.com>", false)
	if got.Method != MethodMailto || got.MailtoSubject != "Unsubscribe" {
		t.Fatalf("got %+v, want mailto with default subject", got)
	}
}

func TestParseOneClickMarkerWithoutHTTPSFallsBackToMailto(t *testing.T) {
	// One-click marker but only a mailto URI: no silent POST is possible.
	got := Parse("<mailto:unsub@example.com?subject=x>", true)
	if got.Method != MethodMailto {
		t.Fatalf("Method = %q, want mailto", got.Method)
	}
}

func TestParseHTTPDegradesToBrowser(t *testing.T) {
	// Plain http with the one-click marker must NOT become a POST.
	got := Parse("<http://news.example.com/unsub?id=1>", true)
	if got.Method != MethodBrowser {
		t.Fatalf("Method = %q, want browser", got.Method)
	}
	if got.URL != "http://news.example.com/unsub?id=1" {
		t.Fatalf("URL = %q", got.URL)
	}
}

func TestParseHTTPDefersToMailto(t *testing.T) {
	got := Parse("<http://news.example.com/unsub>, <mailto:unsub@example.com>", false)
	if got.Method != MethodMailto {
		t.Fatalf("Method = %q, want mailto (http defers to mailto)", got.Method)
	}
}

func TestParseEmpty(t *testing.T) {
	got := Parse("", false)
	if got.Method != MethodNone {
		t.Fatalf("Method = %q, want none", got.Method)
	}
	got = Parse("<ftp://example.com/x>", false)
	if got.Method != MethodNone {
		t.Fatalf("Method = %q, want none for unknown scheme", got.Method)
	}
}

func TestDomainMismatch(t *testing.T) {
	cases := []struct {
		sender, host string
		want         bool
	}{
		{"news@example.com", "example.com", false},
		{"news@example.com", "news.example.com", false},             // subdomain of sender
		{"news@example.com", "unsub.example.com", false},            // subdomain of sender
		{"news@example.com", "other.com", true},                     // unrelated
		{"news@example.com", "links.sendgrid.net", false},           // known ESP
		{"news@example.com", "example.us10.list-manage.com", false}, // known ESP subdomain
		{"news@example.com", "evil-sendgrid.net.evil.com", true},    // lookalike, not ESP
		{"news@example.com", "", false},                             // nothing to compare
		{"", "other.com", false},                                    // no sender domain
		{"NEWS@EXAMPLE.COM", "EXAMPLE.com", false},                  // case-insensitive
	}
	for _, c := range cases {
		if got := DomainMismatch(c.sender, c.host); got != c.want {
			t.Errorf("DomainMismatch(%q, %q) = %v, want %v", c.sender, c.host, got, c.want)
		}
	}
}

func TestResolveFlagsMismatch(t *testing.T) {
	got := Resolve("<https://tracker.other.com/unsub>", false, "news@example.com")
	if got.Method != MethodBrowser || !got.DomainMismatch {
		t.Fatalf("got %+v, want browser + mismatch", got)
	}
}

func TestPostOneClick(t *testing.T) {
	var gotMethod, gotBody, gotContentType string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotContentType = r.Header.Get("Content-Type")
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	if err := PostOneClick(context.Background(), srv.URL+"/unsub?id=1", srv.Client()); err != nil {
		t.Fatalf("PostOneClick() error = %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotBody != "List-Unsubscribe=One-Click" {
		t.Errorf("body = %q, want List-Unsubscribe=One-Click", gotBody)
	}
	if gotContentType != "application/x-www-form-urlencoded" {
		t.Errorf("content-type = %q", gotContentType)
	}
}

func TestPostOneClickRejectsHTTP(t *testing.T) {
	if err := PostOneClick(context.Background(), "http://example.com/unsub", nil); err == nil {
		t.Fatal("PostOneClick(http) succeeded, want refusal")
	}
}

func TestPostOneClickNon2xx(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
	}))
	defer srv.Close()
	if err := PostOneClick(context.Background(), srv.URL, srv.Client()); err == nil {
		t.Fatal("PostOneClick(410) succeeded, want error")
	}
}

func TestBuildMailtoMessage(t *testing.T) {
	raw, msgID, err := BuildMailtoMessage("Me", "me@example.com", "unsub@sender.example?subject=x", "unsub-123")
	if err != nil {
		t.Fatalf("BuildMailtoMessage() error = %v", err)
	}
	// The To header must carry the bare address, not the query string.
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("mail.ReadMessage() error = %v", err)
	}
	if got := msg.Header.Get("To"); got != "unsub@sender.example" {
		t.Errorf("To = %q, want unsub@sender.example", got)
	}
	if got := msg.Header.Get("Subject"); got != "unsub-123" {
		t.Errorf("Subject = %q, want unsub-123", got)
	}
	if got := msg.Header.Get("From"); got != "Me <me@example.com>" {
		t.Errorf("From = %q", got)
	}
	if msgID == "" || !strings.HasPrefix(msgID, "<") || !strings.HasSuffix(msgID, ">") {
		t.Errorf("Message-ID = %q, want angle-bracketed id", msgID)
	}
	if got := msg.Header.Get("Message-ID"); got != msgID {
		t.Errorf("Message-ID header = %q, want %q", got, msgID)
	}
	body, _ := io.ReadAll(msg.Body)
	if !strings.Contains(string(body), "unsubscribe") {
		t.Errorf("body %q does not mention unsubscribe", body)
	}
}

func TestBuildMailtoMessageNoName(t *testing.T) {
	raw, _, err := BuildMailtoMessage("", "me@example.com", "unsub@sender.example", "Unsubscribe")
	if err != nil {
		t.Fatalf("BuildMailtoMessage() error = %v", err)
	}
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("mail.ReadMessage() error = %v", err)
	}
	if got := msg.Header.Get("From"); got != "me@example.com" {
		t.Errorf("From = %q, want bare address", got)
	}
}

func TestBuildMailtoMessageBadAddress(t *testing.T) {
	if _, _, err := BuildMailtoMessage("Me", "me@example.com", "not-an-address", "x"); err == nil {
		t.Fatal("BuildMailtoMessage(bad to) succeeded, want error")
	}
	if _, _, err := BuildMailtoMessage("Me", "not-an-address", "unsub@sender.example", "x"); err == nil {
		t.Fatal("BuildMailtoMessage(bad from) succeeded, want error")
	}
}

func TestParseMailtoSubjectStripsCRLF(t *testing.T) {
	// Finding 12: a %0d%0a in the mailto subject must not survive
	// into the parsed target — it would otherwise be written raw as
	// a header line by BuildMailtoMessage.
	got := Parse("<mailto:unsub@example.com?subject=hi%0d%0aBcc%3A%20victim%40example.com>", false)
	if got.Method != MethodMailto {
		t.Fatalf("Method = %q, want mailto", got.Method)
	}
	if strings.ContainsAny(got.MailtoSubject, "\r\n") {
		t.Fatalf("MailtoSubject = %q, still contains CR/LF", got.MailtoSubject)
	}
	if got.MailtoSubject != "hiBcc: victim@example.com" {
		t.Fatalf("MailtoSubject = %q, want the injected line folded into the subject text", got.MailtoSubject)
	}
}

func TestBuildMailtoMessageStripsCRLFInjection(t *testing.T) {
	// Finding 12: a crafted subject / display name carrying CRLF
	// must not inject headers into the sent message.
	raw, _, err := BuildMailtoMessage(
		"Me\r\nBcc: injected@example.com",
		"me@example.com",
		"unsub@sender.example",
		"hi\r\nBcc: victim@example.com",
	)
	if err != nil {
		t.Fatalf("BuildMailtoMessage() error = %v", err)
	}
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("mail.ReadMessage() error = %v", err)
	}
	if got := msg.Header.Get("Bcc"); got != "" {
		t.Errorf("Bcc = %q, want no injected Bcc header", got)
	}
	if got := msg.Header.Get("Subject"); got != "hiBcc: victim@example.com" {
		t.Errorf("Subject = %q, want the injected line folded into the subject text", got)
	}
	if got := msg.Header.Get("From"); got != `"MeBcc: injected@example.com" <me@example.com>` {
		t.Errorf("From = %q, want the injected line folded into a quoted display name", got)
	}
	// The raw bytes must contain no injected header line at all.
	for _, line := range strings.Split(string(raw), "\r\n") {
		if strings.HasPrefix(line, "Bcc:") {
			t.Errorf("raw message contains injected header line %q", line)
		}
	}
}

func TestPostOneClickRefuses302ToGET(t *testing.T) {
	// Finding 13: a 302 turns the POST into a GET the endpoint never
	// sees, so it must fail — never be reported as success.
	landed := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/unsub":
			http.Redirect(w, r, "/landed", http.StatusFound)
		case "/landed":
			landed++
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	if err := PostOneClick(context.Background(), srv.URL+"/unsub", srv.Client()); err == nil {
		t.Fatal("PostOneClick(302 to GET endpoint) succeeded, want error")
	}
	if landed != 0 {
		t.Errorf("redirect target hit %d times, want 0 (redirect must be refused before following)", landed)
	}
}

func TestPostOneClickFollows307Repost(t *testing.T) {
	// Finding 13: a 307 to https re-POSTs the body and still succeeds.
	testPostOneClickFollowsMethodPreservingRedirect(t, http.StatusTemporaryRedirect)
}

func TestPostOneClickFollows308Repost(t *testing.T) {
	// Finding 13: a 308 to https re-POSTs the body and still succeeds.
	testPostOneClickFollowsMethodPreservingRedirect(t, http.StatusPermanentRedirect)
}

func testPostOneClickFollowsMethodPreservingRedirect(t *testing.T, status int) {
	t.Helper()
	var gotMethod, gotBody string
	var finalHits int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/unsub":
			http.Redirect(w, r, "/final", status)
		case "/final":
			finalHits++
			gotMethod = r.Method
			body, _ := io.ReadAll(r.Body)
			gotBody = string(body)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	if err := PostOneClick(context.Background(), srv.URL+"/unsub", srv.Client()); err != nil {
		t.Fatalf("PostOneClick(%d to https) error = %v, want success with re-POST", status, err)
	}
	if finalHits != 1 {
		t.Fatalf("final endpoint hit %d times, want 1", finalHits)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotBody != "List-Unsubscribe=One-Click" {
		t.Errorf("body = %q, want List-Unsubscribe=One-Click", gotBody)
	}
}

func TestPostOneClickRefusesDowngrade(t *testing.T) {
	// Finding 13: an https→http redirect must fail, even when the
	// status (307) would preserve the POST.
	plainHits := 0
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer plain.Close()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/landed", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	if err := PostOneClick(context.Background(), srv.URL+"/unsub", srv.Client()); err == nil {
		t.Fatal("PostOneClick(https→http downgrade) succeeded, want error")
	}
	if plainHits != 0 {
		t.Errorf("plain-http target hit %d times, want 0 (downgrade must be refused before following)", plainHits)
	}
}

func TestBlockNonPublic(t *testing.T) {
	blocked := []string{
		"127.0.0.1:443",   // loopback
		"[::1]:443",       // loopback v6
		"10.0.0.1:443",    // private
		"172.16.0.5:443",  // private
		"192.168.1.1:443", // private
		"0.0.0.0:443",     // unspecified
		"[::]:443",        // unspecified v6
		"169.254.1.1:443", // link-local
		"[fe80::1]:443",   // link-local v6
		"224.0.0.1:443",   // multicast
		"[ff02::1]:443",   // multicast v6
	}
	for _, addr := range blocked {
		if err := blockNonPublic("tcp", addr, nil); err == nil {
			t.Errorf("blockNonPublic(%q) = nil, want refusal", addr)
		}
	}
	allowed := []string{"8.8.8.8:443", "93.184.216.34:443", "1.1.1.1:443"}
	for _, addr := range allowed {
		if err := blockNonPublic("tcp", addr, nil); err != nil {
			t.Errorf("blockNonPublic(%q) = %v, want nil (public)", addr, err)
		}
	}
}

func TestNewOneClickClientHasNoProxy(t *testing.T) {
	tr, ok := newOneClickClient().Transport.(*http.Transport)
	if !ok {
		t.Fatal("default one-click client transport is not *http.Transport")
	}
	if tr.Proxy != nil {
		t.Fatal("default one-click client must set Proxy: nil so the dial guard sees the real destination")
	}
	if tr.DialContext == nil {
		t.Fatal("default one-click client must carry the guarded dialer")
	}
}

func TestPostOneClickBlocksNonPublic(t *testing.T) {
	for _, target := range []string{
		"https://127.0.0.1:1/u",
		"https://10.0.0.1/u",
		"https://192.168.1.1/u",
		"https://169.254.1.1/u",
		"https://[::1]/u",
	} {
		err := PostOneClick(context.Background(), target, nil)
		if err == nil {
			t.Errorf("PostOneClick(%q, nil client) succeeded, want refusal", target)
			continue
		}
		if !errors.Is(err, errBlockedAddress) {
			t.Errorf("PostOneClick(%q) error = %v, want it to wrap errBlockedAddress", target, err)
		}
	}
}

func TestParseKeepsMailtoFallback(t *testing.T) {
	// One-click wins, but the mailto URI rides along so a failed
	// one-click can offer "send the unsubscribe email instead".
	got := Parse("<https://news.example.com/unsub?id=1>, <mailto:unsub@example.com?subject=unsub-1>", true)
	if got.Method != MethodOneClick {
		t.Fatalf("Method = %q, want one_click", got.Method)
	}
	if got.MailtoAddress != "unsub@example.com" || got.MailtoSubject != "unsub-1" {
		t.Fatalf("mailto fallback = %q/%q, want unsub@example.com/unsub-1", got.MailtoAddress, got.MailtoSubject)
	}
	// Same for the browser method.
	got = Parse("<https://news.example.com/unsub>, <mailto:leave@example.com>", false)
	if got.Method != MethodBrowser || got.MailtoAddress != "leave@example.com" {
		t.Fatalf("got %+v, want browser + mailto fallback", got)
	}
}

func TestFindBodyLink(t *testing.T) {
	body := `<html><body>
		<a href="https://example.com/product">Our product</a>
		<a href="https://tracker.example.com/c?u=unsubscribe">click here</a>
		<p>Non vuoi più ricevere queste email? <a href="https://example.com/x/42"><span>Annulla l'iscrizione</span></a></p>
		</body></html>`
	if got := FindBodyLink(body); got != "https://example.com/x/42" {
		t.Errorf("visible-text match: got %q, want the Italian link", got)
	}

	// Visible text wins over an earlier href-only candidate.
	body = `<a href="https://example.com/unsubscribe/abc">click here</a><a href="https://example.com/goodbye">Unsubscribe</a>`
	if got := FindBodyLink(body); got != "https://example.com/goodbye" {
		t.Errorf("visible-text match: got %q, want https://example.com/goodbye", got)
	}

	// Href-only must NOT match: the URL says unsubscribe, the user
	// was never offered the word.
	body = `<a href="https://example.com/unsubscribe/abc">click here</a>`
	if got := FindBodyLink(body); got != "" {
		t.Errorf("href-only: got %q, want no match", got)
	}

	// Non-http links ignored even with matching visible text.
	body = `<a href="mailto:x@example.com">Unsubscribe</a><a href="javascript:void(0)">Unsubscribe</a>`
	if got := FindBodyLink(body); got != "" {
		t.Errorf("non-http: got %q, want no match", got)
	}

	// Title counts as visible text (shown on hover).
	body = `<a href="https://example.com/optout/1" title="Unsubscribe from this list">here</a>`
	if got := FindBodyLink(body); got != "https://example.com/optout/1" {
		t.Errorf("title match: got %q", got)
	}

	// Multilingual visible text: German, French, Spanish, Japanese.
	for _, tc := range []struct{ text, want string }{
		{`<a href="https://example.com/a">Abmelden</a>`, "https://example.com/a"},
		{`<a href="https://example.com/b">Se désinscrire</a>`, "https://example.com/b"},
		{`<a href="https://example.com/c">Darse de baja</a>`, "https://example.com/c"},
		{`<a href="https://example.com/d">配信停止</a>`, "https://example.com/d"},
	} {
		if got := FindBodyLink(tc.text); got != tc.want {
			t.Errorf("FindBodyLink(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}

	if got := FindBodyLink(""); got != "" {
		t.Errorf("empty body: got %q, want empty", got)
	}
	if got := FindBodyLink("<p>no links here, just the word unsubscribe</p>"); got != "" {
		t.Errorf("no links: got %q, want empty", got)
	}
}

func TestResolveWithBody(t *testing.T) {
	// Headers win over the body link.
	got := ResolveWithBody("<https://news.example.com/unsub>", false, "news@example.com", `<a href="https://example.com/body">Unsubscribe</a>`)
	if got.Method != MethodBrowser || got.FromBody || got.URL != "https://news.example.com/unsub" {
		t.Fatalf("got %+v, want header browser target, not from body", got)
	}
	// No headers: body link offered, flagged as from the body.
	got = ResolveWithBody("", false, "news@example.com", `<a href="https://shop.example.com/optout">Unsubscribe</a>`)
	if got.Method != MethodBrowser || !got.FromBody || got.URL != "https://shop.example.com/optout" {
		t.Fatalf("got %+v, want browser from body", got)
	}
	if got.Domain != "shop.example.com" {
		t.Fatalf("Domain = %q, want shop.example.com", got.Domain)
	}
	// No headers, href-only body link: nothing offered.
	got = ResolveWithBody("", false, "news@example.com", `<a href="https://example.com/unsubscribe/x">click here</a>`)
	if got.Method != MethodNone {
		t.Fatalf("got %+v, want none (href-only body link)", got)
	}
	// Nothing at all.
	got = ResolveWithBody("", false, "news@example.com", "<p>hello</p>")
	if got.Method != MethodNone {
		t.Fatalf("got %+v, want none", got)
	}
}
