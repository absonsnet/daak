//go:build darwin

package platform

import (
	"crypto/rand"
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// markDownloaded sets the com.apple.quarantine extended attribute in the
// same form browsers write: flags;download-time (hex);agent;uuid. The
// 0083 flags mark a fresh, not-yet-approved download, so Gatekeeper
// checks the file before it is first opened. Best-effort: any failure is
// ignored by the caller.
func markDownloaded(path string) {
	value := fmt.Sprintf("0083;%x;Daak;%s", time.Now().Unix(), newQuarantineUUID())
	_ = unix.Setxattr(path, "com.apple.quarantine", []byte(value), 0)
}

// newQuarantineUUID returns a random UUID for the quarantine record, or
// the all-zero UUID if randomness is unavailable (the attribute is still
// honoured without a unique identifier).
func newQuarantineUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000-0000-0000-0000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10xx
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
