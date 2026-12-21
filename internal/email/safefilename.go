package email

import (
	"strings"
	"unicode/utf8"
)

// maxSafeFilenameBytes caps a sanitised name well under the 255-byte
// component limit shared by ext4, NTFS and APFS, so a very long sender
// name still saves instead of failing with "file name too long".
const maxSafeFilenameBytes = 200

// windowsReservedNames are device names Windows refuses as file names,
// with or without an extension. They are defused on every platform so a
// file saved on Linux or macOS does not become unopenable when copied to
// Windows.
var windowsReservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// SafeFilename turns a sender-controlled attachment filename into a plain
// file name that is safe to create inside a folder the user picked:
//
//   - any directory part is dropped, treating both "/" and "\" as
//     separators on every platform, so "../../.bashrc" or
//     "C:\Users\someone\evil.exe" cannot write outside the chosen folder;
//   - bidi and zero-width control characters, which can disguise the real
//     extension ("invoice\u202efdp.exe" displays as a PDF), are removed;
//   - control characters and the characters Windows forbids in names
//     (< > : " | ? *) are replaced with "_";
//   - leading dots are stripped, so the saved file is never hidden
//     (".bashrc" becomes "bashrc");
//   - leading/trailing spaces and trailing dots are stripped, because
//     Windows silently drops them and would change the effective name;
//   - Windows reserved device names (CON, NUL, COM1, ...) get a "_" prefix;
//   - very long names are truncated on a character boundary, keeping the
//     extension.
//
// Ordinary names pass through unchanged. A name with nothing usable left
// becomes "attachment".
func SafeFilename(name string) string {
	// Drop any directory part. Both separators count on every platform: a
	// backslash path is a plain name on Linux but traversal on Windows.
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}

	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		switch {
		case isInvisibleControl(r):
			// Removed outright so the displayed name matches the real one.
		case r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"|?*`, r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	name = b.String()

	// No hidden files, and no leading/trailing space or trailing dots.
	name = strings.TrimLeft(name, ". ")
	name = strings.TrimRight(name, ". ")
	if name == "" {
		return "attachment"
	}

	// Defuse Windows reserved device names, with or without extension.
	stem := name
	if i := strings.IndexByte(name, '.'); i >= 0 {
		stem = name[:i]
	}
	if windowsReservedNames[strings.ToUpper(strings.TrimRight(stem, ". "))] {
		name = "_" + name
	}

	return truncateFilename(name, maxSafeFilenameBytes)
}

// isInvisibleControl reports whether r is a bidi or zero-width control
// character that can make a filename display as something it is not.
func isInvisibleControl(r rune) bool {
	switch {
	case r >= 0x202a && r <= 0x202e: // bidi embedding/override controls
		return true
	case r >= 0x2066 && r <= 0x2069: // bidi isolates
		return true
	case r >= 0x200b && r <= 0x200f: // zero-width space/joiners, LRM, RLM
		return true
	case r == 0x061c || r == 0xfeff: // Arabic letter mark, BOM/ZWNBSP
		return true
	}
	return false
}

// truncateFilename shortens name to at most maxBytes bytes, keeping the
// final extension and never splitting a multi-byte character.
func truncateFilename(name string, maxBytes int) string {
	if len(name) <= maxBytes {
		return name
	}
	ext := ""
	if i := strings.LastIndexByte(name, '.'); i > 0 && len(name)-i <= 32 {
		ext = name[i:]
	}
	stem := name[:len(name)-len(ext)]
	limit := maxBytes - len(ext)
	for len(stem) > limit {
		_, size := utf8.DecodeLastRuneInString(stem)
		if size == 0 {
			break
		}
		stem = stem[:len(stem)-size]
	}
	stem = strings.TrimRight(stem, ". ")
	if stem == "" {
		return "attachment" + ext
	}
	return stem + ext
}
