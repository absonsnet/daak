package sync

import "testing"

// ExtractListUnsubscribe pulls the List-Unsubscribe values out of raw
// header bytes (the on-demand backfill's parse step).
func TestExtractListUnsubscribe(t *testing.T) {
	e := &Engine{}
	raw := []byte("List-Unsubscribe: <https://news.example.com/u/1>, <mailto:unsub@example.com?subject=x>\r\n" +
		"List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n" +
		"Subject: hello\r\n\r\n")
	header, oneClick := e.ExtractListUnsubscribe(raw)
	if header != "<https://news.example.com/u/1>, <mailto:unsub@example.com?subject=x>" {
		t.Fatalf("header = %q", header)
	}
	if !oneClick {
		t.Fatal("oneClick = false, want true")
	}

	// No Post marker: not one-click, header still returned.
	raw = []byte("List-Unsubscribe: <https://news.example.com/u/1>\r\n\r\n")
	header, oneClick = e.ExtractListUnsubscribe(raw)
	if header != "<https://news.example.com/u/1>" || oneClick {
		t.Fatalf("header = %q, oneClick = %v, want header + false", header, oneClick)
	}

	// No List-Unsubscribe at all.
	raw = []byte("Subject: hello\r\n\r\n")
	header, oneClick = e.ExtractListUnsubscribe(raw)
	if header != "" || oneClick {
		t.Fatalf("header = %q, oneClick = %v, want empty + false", header, oneClick)
	}
}
