package email

import "strings"

// dangerousAttachmentTypes are the file extensions that must not be
// opened from an email without the user confirming first: programs,
// installers, scripts, shortcuts and other types whose default handler
// runs code (or, for HTML and disk images, is a classic carrier for
// phishing pages and smuggled programs). Opening is the dangerous act;
// saving the same file to disk stays unblocked.
//
// The set follows the usual mail-client blocked-type lists (Outlook's
// blocked attachment types and their macOS/Linux equivalents), widened
// with macro-enabled Office formats, which run code by design, and
// HTML, which opens a sender-controlled page in the browser. Ordinary
// documents, images, media and archives are deliberately absent:
// opening them hands the file to a viewer, not to an interpreter.
var dangerousAttachmentTypes = map[string]bool{
	// Windows programs, libraries and installers.
	".exe": true, ".com": true, ".scr": true, ".pif": true,
	".msi": true, ".msp": true, ".msm": true, ".msu": true,
	".appx": true, ".appxbundle": true, ".msix": true, ".msixbundle": true,
	".dll": true, ".sys": true, ".drv": true, ".ocx": true, ".vxd": true,
	".cpl": true, ".msc": true, ".inf": true, ".reg": true, ".rgs": true,
	".ins": true, ".isp": true, ".gadget": true, ".application": true,
	".appref-ms": true, ".deploy": true, ".xap": true, ".xbap": true,
	".settingcontent-ms": true, ".searchconnector-ms": true,
	".library-ms": true, ".xnk": true, ".shb": true, ".shs": true,
	".scf": true, ".lnk": true, ".url": true, ".chm": true,
	".hta": true, ".jar": true, ".jnlp": true, ".class": true,
	// Windows scripts.
	".bat": true, ".cmd": true, ".ps1": true, ".psc1": true,
	".psm1": true, ".msh": true, ".msh1": true, ".msh2": true,
	".vbs": true, ".vbe": true, ".vb": true, ".bas": true,
	".js": true, ".jse": true, ".wsf": true, ".wsh": true,
	".wsc": true, ".sct": true, ".nsh": true,
	// Macro-enabled Office formats and add-ins, plus OneNote, a
	// long-standing malware carrier.
	".docm": true, ".dotm": true, ".xlsm": true, ".xltm": true,
	".xlsb": true, ".xlam": true, ".xla": true, ".xll": true,
	".pptm": true, ".potm": true, ".ppam": true, ".ppsm": true,
	".sldm": true, ".vsdm": true, ".vstm": true, ".one": true,
	// HTML opens a sender-controlled page in the browser.
	".html": true, ".htm": true, ".shtml": true, ".xhtml": true,
	".mhtml": true, ".mht": true,
	// Disk images, used to smuggle a program past mail scanning.
	".iso": true, ".img": true, ".vhd": true, ".vhdx": true,
	// macOS programs, installers and scripts.
	".app": true, ".dmg": true, ".pkg": true, ".mpkg": true,
	".command": true, ".workflow": true, ".scpt": true,
	".applescript": true, ".terminal": true, ".action": true,
	".webloc": true, ".dylib": true,
	// Linux packages, launchers and scripts.
	".deb": true, ".rpm": true, ".appimage": true, ".flatpak": true,
	".snap": true, ".desktop": true, ".run": true, ".so": true,
	".sh": true, ".bash": true, ".zsh": true, ".fish": true,
	".ksh": true, ".csh": true, ".tcsh": true,
	// Other interpreters and installable packages. Opening these can
	// run code wherever the matching runtime is the default handler.
	".py": true, ".pyw": true, ".rb": true, ".pl": true,
	".apk": true, ".crx": true, ".xpi": true,
}

// DangerousAttachmentType returns the canonical (lower-case, dot-led)
// extension when opening a file with this name needs confirmation
// first, or "" when it does not. The name is sender-controlled, so
// classification looks at the name the operating system will act on:
//
//   - any directory part is dropped, treating both "/" and "\" as
//     separators on every platform;
//   - bidi and zero-width controls, which can disguise the real
//     extension, are removed (the same set SafeFilename strips);
//   - trailing dots and spaces are stripped, because Windows drops
//     them silently ("setup.exe." still runs as a program);
//   - an NTFS alternate-data-stream suffix (":payload") is cut, as
//     the stream name follows the real file name;
//   - the final extension decides, case-insensitively, so a double
//     extension such as "invoice.pdf.exe" is a program, while
//     "setup.exe.txt" is a text file and opens as one.
func DangerousAttachmentType(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}

	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if isInvisibleControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	name = b.String()

	if i := strings.IndexByte(name, ':'); i >= 0 {
		name = name[:i]
	}
	name = strings.TrimRight(name, ". ")

	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return ""
	}
	ext := strings.ToLower(name[i:])
	if dangerousAttachmentTypes[ext] {
		return ext
	}
	return ""
}
