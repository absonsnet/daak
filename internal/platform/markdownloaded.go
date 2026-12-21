package platform

// MarkDownloaded records that a saved attachment came from the network,
// so the operating system's download protections apply to it: on Windows
// a Mark-of-the-Web (Zone.Identifier) alternate data stream, which makes
// SmartScreen and Office treat the file as downloaded; on macOS a
// com.apple.quarantine attribute, which makes Gatekeeper check it before
// first open. Other platforms have no equivalent mark and this is a
// no-op there.
//
// It is best-effort: any failure (a file system without alternate data
// streams or extended attributes, a read-only location, ...) is ignored
// and must never fail the save itself.
func MarkDownloaded(path string) {
	if path == "" {
		return
	}
	markDownloaded(path)
}
