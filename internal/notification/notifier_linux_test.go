//go:build linux

package notification

import "testing"

func TestEscapeMarkup(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "markup payload is neutralised",
			in:   `<b>Urgent</b> <a href="https://example.invalid">verify now</a>`,
			want: `&lt;b&gt;Urgent&lt;/b&gt; &lt;a href="https://example.invalid"&gt;verify now&lt;/a&gt;`,
		},
		{
			name: "plain text characters are escaped for the markup parser",
			in:   "Tom & Jerry <3",
			want: "Tom &amp; Jerry &lt;3",
		},
		{
			name: "already escaped text stays literal",
			in:   "&lt;b&gt;",
			want: "&amp;lt;b&amp;gt;",
		},
		{
			name: "quotes need no escaping outside an attribute",
			in:   `He said "it's fine"`,
			want: `He said "it's fine"`,
		},
		{name: "empty", in: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := escapeMarkup(tt.in); got != tt.want {
				t.Errorf("escapeMarkup(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestPortalNotificationEscapesTitleAndBody(t *testing.T) {
	payload := portalNotification(Notification{
		Title: "<b>Account locked</b>",
		Body:  `See <a href="https://example.invalid">here</a> & act`,
	})

	if got := payload["title"].Value(); got != "&lt;b&gt;Account locked&lt;/b&gt;" {
		t.Errorf("portal title = %q, want escaped markup", got)
	}
	if got := payload["body"].Value(); got != `See &lt;a href="https://example.invalid"&gt;here&lt;/a&gt; &amp; act` {
		t.Errorf("portal body = %q, want escaped markup", got)
	}
	// The plain-text body key is used, never the markup body key.
	if _, ok := payload["markup-body"]; ok {
		t.Error("portal payload sets markup-body, want plain body only")
	}
	if got := payload["priority"].Value(); got != "normal" {
		t.Errorf("portal priority = %q, want normal", got)
	}
	if got := payload["default-action"].Value(); got != "default" {
		t.Errorf("portal default-action = %q, want default", got)
	}
}

func TestDirectNotificationText(t *testing.T) {
	notif := Notification{Title: "<b>Hi</b>", Body: "Fish & Chips <today>"}
	escapedTitle, escapedBody := "&lt;b&gt;Hi&lt;/b&gt;", "Fish &amp; Chips &lt;today&gt;"

	tests := []struct {
		name      string
		caps      []string
		capsKnown bool
		wantTitle string
		wantBody  string
	}{
		{
			name:      "body-markup server gets escaped text",
			caps:      []string{"body", "body-markup", "actions"},
			capsKnown: true,
			wantTitle: escapedTitle,
			wantBody:  escapedBody,
		},
		{
			name:      "body-hyperlinks server gets escaped text",
			caps:      []string{"body", "body-hyperlinks", "actions"},
			capsKnown: true,
			wantTitle: escapedTitle,
			wantBody:  escapedBody,
		},
		{
			name:      "plain-text server gets the text as written",
			caps:      []string{"body", "actions"},
			capsKnown: true,
			wantTitle: notif.Title,
			wantBody:  notif.Body,
		},
		{
			name:      "unknown capabilities fail safe to escaped text",
			caps:      nil,
			capsKnown: false,
			wantTitle: escapedTitle,
			wantBody:  escapedBody,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			title, body := directNotificationText(notif, tt.caps, tt.capsKnown)
			if title != tt.wantTitle || body != tt.wantBody {
				t.Errorf("directNotificationText = (%q, %q), want (%q, %q)",
					title, body, tt.wantTitle, tt.wantBody)
			}
		})
	}
}
