package email

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/absonsnet/daak/internal/message"
)

// Sender-controlled attachment filenames must never escape the folder the
// user picked, disguise their real extension, or land as hidden files.
func TestSafeFilename(t *testing.T) {
	cases := []struct{ in, want string }{
		// Normal names are unchanged.
		{"report.pdf", "report.pdf"},
		{"My Report (final) v2.docx", "My Report (final) v2.docx"},
		{"archive.tar.gz", "archive.tar.gz"},
		{"résumé.pdf", "résumé.pdf"},
		{"console.txt", "console.txt"},
		{"COM10.txt", "COM10.txt"},
		// Path traversal and absolute paths collapse to the final element.
		{"../../.bashrc", "bashrc"},
		{`..\..\.bashrc`, "bashrc"},
		{"/etc/passwd", "passwd"},
		{`C:\Users\someone\evil.exe`, "evil.exe"},
		{"a/b/c/photo.jpg", "photo.jpg"},
		{`a\b\c\photo.jpg`, "photo.jpg"},
		{"C:evil.exe", "C_evil.exe"},
		// Hidden files lose their leading dots.
		{".hidden", "hidden"},
		{".hidden.txt", "hidden.txt"},
		{"..hidden..txt", "hidden..txt"},
		// Names with nothing usable left fall back to a plain name.
		{"", "attachment"},
		{".", "attachment"},
		{"..", "attachment"},
		{"...", "attachment"},
		{"/", "attachment"},
		{`\\`, "attachment"},
		{"   ", "attachment"},
		// Bidi and zero-width controls that disguise extensions are removed.
		{"invoice\u202efdp.exe", "invoicefdp.exe"},
		{"a\u2066b\u2069.pdf", "ab.pdf"},
		{"a\u200bb\ufeffc.pdf", "abc.pdf"},
		{"a\u200e.pdf", "a.pdf"},
		// Control characters and Windows-invalid characters are replaced.
		{"a\x00b\x1fc.pdf", "a_b_c.pdf"},
		{`a<b>c:d"e|f?g*h.pdf`, "a_b_c_d_e_f_g_h.pdf"},
		// Windows reserved device names are defused, with or without an
		// extension, in any case.
		{"CON", "_CON"},
		{"con.txt", "_con.txt"},
		{"COM1.pdf", "_COM1.pdf"},
		{"lpt9", "_lpt9"},
		{"AUX.tar.gz", "_AUX.tar.gz"},
		// Leading/trailing spaces and trailing dots (stripped by Windows,
		// which would otherwise change the effective extension) go.
		{"  file.pdf", "file.pdf"},
		{"file.pdf   ", "file.pdf"},
		{"file.pdf...", "file.pdf"},
		{"file.exe. . .", "file.exe"},
	}
	for _, c := range cases {
		if got := SafeFilename(c.in); got != c.want {
			t.Errorf("SafeFilename(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSafeFilename_LengthCap(t *testing.T) {
	long := strings.Repeat("é", 300) + ".pdf"
	got := SafeFilename(long)
	if len(got) > 200 {
		t.Errorf("SafeFilename(long) is %d bytes, want <= 200", len(got))
	}
	if !strings.HasSuffix(got, ".pdf") {
		t.Errorf("SafeFilename(long) = %q, want .pdf suffix kept", got)
	}
	if !utf8.ValidString(got) {
		t.Errorf("SafeFilename(long) = %q, want valid UTF-8", got)
	}
}

// Save All builds its target as Join(saveDir, DeduplicateFilename(...));
// a traversal name must stay inside saveDir with a sanitised name, and
// de-duplication must still work on the sanitised names.
func TestDeduplicateFilename_Sanitises(t *testing.T) {
	dir := t.TempDir()
	used := map[string]bool{}

	got := DeduplicateFilename(dir, "../../.bashrc", used)
	if got != "bashrc" {
		t.Errorf("DeduplicateFilename(traversal) = %q, want bashrc", got)
	}
	if joined := filepath.Join(dir, got); filepath.Dir(joined) != dir {
		t.Errorf("joined path %q escapes save folder %q", joined, dir)
	}

	// Two different sender names that sanitise to the same name still
	// de-duplicate instead of overwriting each other.
	if got := DeduplicateFilename(dir, "../../report.pdf", used); got != "report.pdf" {
		t.Errorf("first report = %q, want report.pdf", got)
	}
	if got := DeduplicateFilename(dir, "report.pdf", used); got != "report (2).pdf" {
		t.Errorf("second report = %q, want report (2).pdf", got)
	}
	if got := DeduplicateFilename(dir, `..\..\report.pdf`, used); got != "report (3).pdf" {
		t.Errorf("third report = %q, want report (3).pdf", got)
	}
	if got := DeduplicateFilename(dir, "invoice\u202efdp.exe", used); got != "invoicefdp.exe" {
		t.Errorf("bidi name = %q, want invoicefdp.exe", got)
	}
	if got := DeduplicateFilename(dir, ".hidden", used); got != "hidden" {
		t.Errorf("hidden name = %q, want hidden", got)
	}
}

// The default-path save (Download/Open) must also stay inside the
// attachments folder with a sanitised name.
func TestSaveAttachment_DefaultPathSanitises(t *testing.T) {
	base := t.TempDir()
	d := NewAttachmentDownloader(base)
	att := &message.Attachment{MessageID: "12345678-abcd", Filename: "../../evil.txt"}
	p, err := d.SaveAttachment(att, []byte("hi"), "")
	if err != nil {
		t.Fatalf("SaveAttachment error: %v", err)
	}
	if filepath.Base(p) != "evil.txt" {
		t.Errorf("saved as %q, want base evil.txt", p)
	}
	rel, err := filepath.Rel(base, p)
	if err != nil || strings.HasPrefix(rel, "..") {
		t.Errorf("saved path %q escapes attachments folder %q", p, base)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(base), "evil.txt")); !os.IsNotExist(err) {
		t.Errorf("a file was written outside the attachments folder")
	}
}

// Save All end to end at the downloader level: the joined target stays in
// the chosen folder and the content lands there.
func TestSaveAttachment_SaveAllTargetStaysInside(t *testing.T) {
	saveDir := t.TempDir()
	d := NewAttachmentDownloader(t.TempDir())
	att := &message.Attachment{MessageID: "12345678-abcd", Filename: `..\..\.bashrc`}
	target := filepath.Join(saveDir, DeduplicateFilename(saveDir, att.Filename, map[string]bool{}))
	p, err := d.SaveAttachment(att, []byte("hi"), target)
	if err != nil {
		t.Fatalf("SaveAttachment error: %v", err)
	}
	if filepath.Dir(p) != saveDir || filepath.Base(p) != "bashrc" {
		t.Errorf("saved to %q, want %q", p, filepath.Join(saveDir, "bashrc"))
	}
	if _, err := os.Stat(p); err != nil {
		t.Errorf("saved file missing: %v", err)
	}
}
