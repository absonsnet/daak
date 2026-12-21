//go:build windows

package platform

import "os"

// markDownloaded writes the Mark-of-the-Web alternate data stream with
// ZoneId 3 (Internet zone), the same mark browsers put on downloads.
// Best-effort: file systems without alternate data streams simply fail
// the write and the error is ignored by the caller.
func markDownloaded(path string) {
	_ = os.WriteFile(path+":Zone.Identifier",
		[]byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0600)
}
