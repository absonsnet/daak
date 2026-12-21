package email

import "testing"

// DangerousAttachmentType decides whether opening an attachment needs a
// confirmation first. The name is sender-controlled, so the cases that
// matter most are the disguises: double extensions, mixed case, and the
// trailing dots/spaces Windows silently strips.
func TestDangerousAttachmentType(t *testing.T) {
	dangerous := []struct {
		name string
		want string
	}{
		// Plain executables, installers and scripts.
		{"setup.exe", ".exe"},
		{"SETUP.EXE", ".exe"},
		{"SeTuP.ExE", ".exe"},
		{"run.com", ".com"},
		{"photo.scr", ".scr"},
		{"install.msi", ".msi"},
		{"patch.msp", ".msp"},
		{"app.appx", ".appx"},
		{"app.msixbundle", ".msixbundle"},
		{"script.bat", ".bat"},
		{"script.cmd", ".cmd"},
		{"script.ps1", ".ps1"},
		{"script.vbs", ".vbs"},
		{"script.js", ".js"},
		{"script.jse", ".jse"},
		{"script.wsf", ".wsf"},
		{"page.hta", ".hta"},
		{"shortcut.lnk", ".lnk"},
		{"link.url", ".url"},
		{"settings.reg", ".reg"},
		{"driver.inf", ".inf"},
		{"help.chm", ".chm"},
		{"library.dll", ".dll"},
		{"control.cpl", ".cpl"},
		{"console.msc", ".msc"},
		{"app.jar", ".jar"},
		{"launch.jnlp", ".jnlp"},
		{"notes.one", ".one"},
		{"addin.xll", ".xll"},
		// Macro-enabled Office documents.
		{"invoice.docm", ".docm"},
		{"sheet.xlsm", ".xlsm"},
		{"sheet.xlsb", ".xlsb"},
		{"slides.pptm", ".pptm"},
		// HTML attachments open in the browser (phishing pages).
		{"statement.html", ".html"},
		{"statement.htm", ".htm"},
		// macOS / Linux executables and installers.
		{"App.dmg", ".dmg"},
		{"App.pkg", ".pkg"},
		{"App.app", ".app"},
		{"run.command", ".command"},
		{"flow.workflow", ".workflow"},
		{"script.scpt", ".scpt"},
		{"package.deb", ".deb"},
		{"package.rpm", ".rpm"},
		{"App.AppImage", ".appimage"},
		{"app.flatpak", ".flatpak"},
		{"launcher.desktop", ".desktop"},
		{"script.sh", ".sh"},
		{"script.bash", ".bash"},
		{"disk.iso", ".iso"},
		{"disk.img", ".img"},
		// Double extensions: the final extension is what the OS acts on.
		{"invoice.pdf.exe", ".exe"},
		{"photo.jpg.scr", ".scr"},
		{"report.docm.pdf.exe", ".exe"},
		// Trailing dots/spaces Windows strips before acting.
		{"setup.exe.", ".exe"},
		{"setup.exe...", ".exe"},
		{"setup.exe ", ".exe"},
		{"setup.exe. . ", ".exe"},
		{"invoice.pdf.exe ", ".exe"},
		// Bidi/zero-width disguises are removed before classifying,
		// matching what SafeFilename writes to disk.
		{"invoice\u202efdp.exe", ".exe"},
		{"setup\u200b.exe", ".exe"},
		// Directory parts never change the type, either separator.
		{"../../setup.exe", ".exe"},
		{`C:\Users\someone\setup.exe`, ".exe"},
		// NTFS alternate data stream syntax: the stream follows the
		// real name.
		{"setup.exe:payload", ".exe"},
		// A name that is only an extension is still acted on as that
		// type by Windows shell association.
		{".exe", ".exe"},
		{".desktop", ".desktop"},
	}
	for _, c := range dangerous {
		if got := DangerousAttachmentType(c.name); got != c.want {
			t.Errorf("DangerousAttachmentType(%q) = %q, want %q", c.name, got, c.want)
		}
	}

	safe := []string{
		"report.pdf",
		"photo.jpg",
		"photo.PNG",
		"notes.txt",
		"letter.docx",
		"sheet.xlsx",
		"slides.pptx",
		"archive.zip",
		"archive.tar.gz",
		"archive.7z",
		"song.mp3",
		"video.mp4",
		"image.svg",
		"calendar.ics",
		"message.eml",
		"README",
		"setup",
		".bashrc",
		"report.pdf.",
		"report.pdf ",
		// Dangerous-looking inner extension, safe final extension: the
		// OS opens it as the final type.
		"setup.exe.txt",
		"invoice.exe.pdf",
		"script.sh.txt",
		// Near-miss extensions must not match.
		"setup.exee",
		"setup.exe1",
		"notes.jst",
		"",
		".",
		"..",
	}
	for _, name := range safe {
		if got := DangerousAttachmentType(name); got != "" {
			t.Errorf("DangerousAttachmentType(%q) = %q, want safe (\"\")", name, got)
		}
	}
}
