package app

import (
	"strings"
	"testing"
)

// The backend gate behind every attachment-open path (main window and
// detached viewer, plain and encrypted, plus the post-save toast's
// Open File): a dangerous type must not open without the user's
// confirmation, even if a frontend caller skips the dialog.
func TestCheckDangerousOpen(t *testing.T) {
	cases := []struct {
		name      string
		confirmed bool
		wantErr   bool
	}{
		{"report.pdf", false, false},
		{"photo.jpg", false, false},
		{"archive.zip", false, false},
		{"setup.exe", false, true},
		{"setup.exe", true, false},
		{"invoice.pdf.exe", false, true},
		{"invoice.pdf.exe", true, false},
		{"SETUP.EXE.", false, true},
		{"script.ps1 ", false, true},
		{"/home/user/Downloads/setup.msi", false, true},
		{"/home/user/Downloads/setup.msi", true, false},
		{`C:\Users\someone\Downloads\run.bat`, false, true},
		{"statement.html", false, true},
		{"statement.html", true, false},
		// Confirmation for a safe file is harmless.
		{"report.pdf", true, false},
	}
	for _, c := range cases {
		err := checkDangerousOpen(c.name, c.confirmed)
		if c.wantErr && err == nil {
			t.Errorf("checkDangerousOpen(%q, %v) = nil, want error", c.name, c.confirmed)
		}
		if !c.wantErr && err != nil {
			t.Errorf("checkDangerousOpen(%q, %v) = %v, want nil", c.name, c.confirmed, err)
		}
	}

	// The refusal names the type, so a caller that surfaces it still
	// tells the user what was blocked.
	err := checkDangerousOpen("invoice.pdf.exe", false)
	if err == nil || !strings.Contains(err.Error(), ".exe") {
		t.Errorf("checkDangerousOpen refusal = %v, want it to name .exe", err)
	}
}

// Both windows expose the same classification the dialog is driven by.
func TestGetDangerousAttachmentType(t *testing.T) {
	a := &App{}
	v := &ViewerApp{}
	for name, want := range map[string]string{
		"setup.exe":       ".exe",
		"invoice.pdf.exe": ".exe",
		"report.pdf":      "",
	} {
		if got := a.GetDangerousAttachmentType(name); got != want {
			t.Errorf("App.GetDangerousAttachmentType(%q) = %q, want %q", name, got, want)
		}
		if got := v.GetDangerousAttachmentType(name); got != want {
			t.Errorf("ViewerApp.GetDangerousAttachmentType(%q) = %q, want %q", name, got, want)
		}
	}
}
