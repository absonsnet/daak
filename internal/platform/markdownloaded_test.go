package platform

import (
	"os"
	"path/filepath"
	"testing"
)

// MarkDownloaded is best-effort and must never disturb the saved file or
// fail the save, including for a path that no longer exists. (The actual
// Windows Mark-of-the-Web and macOS quarantine marks are platform
// behaviour, checked by cross-compilation and live testing.)
func TestMarkDownloaded_BestEffort(t *testing.T) {
	p := filepath.Join(t.TempDir(), "attachment.pdf")
	if err := os.WriteFile(p, []byte("hi"), 0600); err != nil {
		t.Fatal(err)
	}
	MarkDownloaded(p)
	MarkDownloaded(filepath.Join(t.TempDir(), "missing.pdf"))
	MarkDownloaded("")
	got, err := os.ReadFile(p)
	if err != nil || string(got) != "hi" {
		t.Errorf("saved file disturbed: %q, %v", got, err)
	}
}
