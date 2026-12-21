//go:build !windows && !darwin

package platform

// markDownloaded is a no-op here: Linux and the other supported
// platforms have no Mark-of-the-Web or quarantine equivalent for
// downloaded files.
func markDownloaded(path string) {}
