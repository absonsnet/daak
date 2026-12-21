package app

import "testing"

// The backend opener is the authority for external links: only
// http/https/mailto may reach the system handler, whatever the frontend
// (or a synced contact / message body) asks for.
func TestIsAllowedProtocol(t *testing.T) {
	allowed := []string{
		"https://example.com/path?q=1&r=2",
		"http://example.com",
		"HTTPS://example.com/Path",
		"HtTp://example.com",
		"mailto:someone@example.com",
		"MAILTO:someone@example.com?subject=Hello",
	}
	for _, u := range allowed {
		if !isAllowedProtocol(u) {
			t.Errorf("isAllowedProtocol(%q) = false, want true", u)
		}
	}

	rejected := []string{
		"",
		"javascript:alert(1)",
		"JaVaScRiPt:alert(1)",
		"file:///etc/passwd",
		"data:text/html,<script>alert(1)</script>",
		"vbscript:msgbox(1)",
		"ftp://example.com/file",
		"//example.com/protocol-relative",
		"/relative/path",
		"example.com/no-scheme",
		"https:example.com",
		"https:///no-host",
		"mailto:",
		" https://example.com/leading-space",
		"https://example.com/has space",
		"java\tscript:alert(1)",
		"https://example.com/\npath",
	}
	for _, u := range rejected {
		if isAllowedProtocol(u) {
			t.Errorf("isAllowedProtocol(%q) = true, want false", u)
		}
	}
}
