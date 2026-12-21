package smtp

import (
	"mime"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/absonsnet/daak/internal/message"
)

func mdnTestMessage() *message.Message {
	return &message.Message{
		Subject:       "Quarterly report",
		ReadReceiptTo: "Sender <sender@example.com>",
		MessageID:     "abc123@example.com",
		Date:          time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC),
	}
}

// headerKeys returns the header field names of the outer message, in
// order, by parsing the emitted bytes as a real message.
func headerKeys(t *testing.T, raw []byte) ([]string, mail.Header) {
	t.Helper()
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("emitted MDN does not parse as a message: %v\n%s", err, raw)
	}
	var keys []string
	for k := range msg.Header {
		keys = append(keys, k)
	}
	return keys, msg.Header
}

func assertNoInjectedHeaders(t *testing.T, raw []byte) mail.Header {
	t.Helper()
	keys, header := headerKeys(t, raw)
	allowed := map[string]bool{
		"From": true, "To": true, "Subject": true, "Date": true,
		"Message-Id": true, "Mime-Version": true, "Content-Type": true,
	}
	for _, k := range keys {
		if !allowed[k] {
			t.Errorf("unexpected header %q in MDN (injection?):\n%s", k, raw)
		}
	}
	for _, line := range strings.Split(string(raw), "\r\n") {
		if strings.HasPrefix(line, "Bcc:") || strings.HasPrefix(line, "Cc:") {
			t.Errorf("injected recipient header line %q in MDN:\n%s", line, raw)
		}
	}
	return header
}

func TestBuildMDN_Normal(t *testing.T) {
	raw, err := BuildMDN(mdnTestMessage(), "Me Myself", "me@example.com", MDNDisplayed)
	if err != nil {
		t.Fatal(err)
	}
	header := assertNoInjectedHeaders(t, raw)
	to, err := header.AddressList("To")
	if err != nil {
		t.Fatalf("To header does not parse: %v", err)
	}
	if len(to) != 1 || to[0].Address != "sender@example.com" {
		t.Errorf("To = %v, want single sender@example.com", to)
	}
	if got := header.Get("Subject"); got != "Read: Quarterly report" {
		t.Errorf("Subject = %q, want %q", got, "Read: Quarterly report")
	}
	if !strings.Contains(string(raw), "Original-Message-ID: <abc123@example.com>\r\n") {
		t.Errorf("Original-Message-ID not emitted in angle brackets:\n%s", raw)
	}
	if !strings.Contains(string(raw), "Original-Recipient: rfc822; sender@example.com\r\n") {
		t.Errorf("Original-Recipient missing/wrong:\n%s", raw)
	}
}

func TestBuildMDN_ReadReceiptToInjectionRejected(t *testing.T) {
	payloads := []string{
		"sender@example.com\r\nBcc: evil@example.com",
		"Sender <sender@example.com>\r\nBcc: evil@example.com",
		"\"x\r\nBcc: evil@example.com\" <sender@example.com>",
		"sender@example.com, evil@example.com",
		"Sender <sender@example.com>, <evil@example.com>",
		"not-an-address",
		"undisclosed-recipients:;",
	}
	for _, p := range payloads {
		msg := mdnTestMessage()
		msg.ReadReceiptTo = p
		raw, err := BuildMDN(msg, "Me", "me@example.com", MDNDisplayed)
		if err == nil {
			t.Errorf("ReadReceiptTo %q: expected error, got MDN:\n%s", p, raw)
		}
	}
}

func TestBuildMDN_SubjectInjectionNeutralised(t *testing.T) {
	msg := mdnTestMessage()
	msg.Subject = "Hello\r\nBcc: evil@example.com\r\n\r\nForged body"
	raw, err := BuildMDN(msg, "Me", "me@example.com", MDNDisplayed)
	if err != nil {
		t.Fatal(err)
	}
	header := assertNoInjectedHeaders(t, raw)
	subject := header.Get("Subject")
	if strings.ContainsAny(subject, "\r\n") {
		t.Errorf("Subject header contains raw CR/LF: %q", subject)
	}
	if !strings.HasPrefix(subject, "Read: Hello") {
		t.Errorf("Subject = %q, want it to start with %q", subject, "Read: Hello")
	}
}

func TestBuildMDN_SubjectNonASCIIEncoded(t *testing.T) {
	msg := mdnTestMessage()
	msg.Subject = "Réunion — café"
	raw, err := BuildMDN(msg, "Me", "me@example.com", MDNDisplayed)
	if err != nil {
		t.Fatal(err)
	}
	header := assertNoInjectedHeaders(t, raw)
	subject := header.Get("Subject")
	for _, r := range subject {
		if r > 127 {
			t.Errorf("Subject header carries raw non-ASCII %q: %q", r, subject)
		}
	}
	decoded, err := (&mime.WordDecoder{}).DecodeHeader(subject)
	if err != nil {
		t.Fatalf("decoding Subject: %v", err)
	}
	if decoded != "Read: Réunion — café" {
		t.Errorf("decoded Subject = %q, want %q", decoded, "Read: Réunion — café")
	}
}

func TestBuildMDN_MessageIDInjectionNeutralised(t *testing.T) {
	payloads := []string{
		"abc@example.com>\r\nBcc: evil@example.com",
		"<abc@example.com>\r\nBcc: evil@example.com",
		"abc@example.com Bcc: evil@example.com",
		"abc\r\n@example.com",
	}
	for _, p := range payloads {
		msg := mdnTestMessage()
		msg.MessageID = p
		raw, err := BuildMDN(msg, "Me", "me@example.com", MDNDisplayed)
		if err != nil {
			t.Fatalf("MessageID %q: unexpected error: %v", p, err)
		}
		assertNoInjectedHeaders(t, raw)
		if strings.Contains(string(raw), "evil@example.com") {
			t.Errorf("MessageID %q: payload survived into MDN:\n%s", p, raw)
		}
	}
}

func TestBuildMDN_MessageIDWithBracketsKept(t *testing.T) {
	msg := mdnTestMessage()
	msg.MessageID = "<xyz789@example.com>"
	raw, err := BuildMDN(msg, "Me", "me@example.com", MDNDisplayed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "Original-Message-ID: <xyz789@example.com>\r\n") {
		t.Errorf("Original-Message-ID wrong:\n%s", raw)
	}
}

func TestBuildMDN_FromInjectionRejected(t *testing.T) {
	raw, err := BuildMDN(mdnTestMessage(), "Me\r\nBcc: evil@example.com", "me@example.com\r\nBcc: evil@example.com", MDNDisplayed)
	if err == nil {
		assertNoInjectedHeaders(t, raw)
		if strings.Contains(string(raw), "\r\nBcc:") {
			t.Errorf("from identity injected a Bcc header:\n%s", raw)
		}
	}
}

func TestMDNRecipient(t *testing.T) {
	got, err := MDNRecipient("Sender <sender@example.com>")
	if err != nil {
		t.Fatal(err)
	}
	if got != "sender@example.com" {
		t.Errorf("MDNRecipient = %q, want sender@example.com", got)
	}
	for _, p := range []string{
		"sender@example.com\r\nBcc: evil@example.com",
		"sender@example.com, evil@example.com",
		"",
	} {
		if got, err := MDNRecipient(p); err == nil {
			t.Errorf("MDNRecipient(%q) = %q, want error", p, got)
		}
	}
}
