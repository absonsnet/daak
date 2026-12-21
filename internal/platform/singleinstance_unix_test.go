//go:build linux || darwin

package platform

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSingleInstanceLockInXDGRuntimeDir(t *testing.T) {
	xdg := runtimeDir(t)
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	t.Setenv("TMPDIR", t.TempDir())

	first := NewSingleInstanceLock()
	shown := make(chan string, 1)
	first.SetOnShow(func(data string) { shown <- data })
	locked, err := first.TryLock("show")
	if err != nil || !locked {
		t.Fatalf("first TryLock = %v, %v; want true, nil", locked, err)
	}
	defer first.Unlock()

	socket := filepath.Join(xdg, "daak", "instance.sock")
	if _, err := os.Stat(socket); err != nil {
		t.Fatalf("instance socket not in XDG runtime directory: %v", err)
	}

	second := NewSingleInstanceLock()
	locked, err = second.TryLock("show")
	if err != nil || locked {
		t.Fatalf("second TryLock = %v, %v; want false, nil (existing instance activated)", locked, err)
	}
	// Unlocking the instance that never bound the socket must not
	// remove the running instance's socket.
	second.Unlock()
	if _, err := os.Stat(socket); err != nil {
		t.Fatalf("second Unlock removed the running instance's socket: %v", err)
	}

	select {
	case cmd := <-shown:
		if cmd != "show" {
			t.Errorf("activation command = %q, want show", cmd)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("existing instance was not activated")
	}
}

func TestSingleInstanceLockCleansUpStaleSocket(t *testing.T) {
	xdg := runtimeDir(t)
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	t.Setenv("TMPDIR", t.TempDir())

	// Leave a stale socket file behind, as a crashed instance would.
	dir := filepath.Join(xdg, "daak")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	stale, err := net.Listen("unix", filepath.Join(dir, "instance.sock"))
	if err != nil {
		t.Fatalf("listen stale socket: %v", err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()

	lock := NewSingleInstanceLock()
	locked, err := lock.TryLock("show")
	if err != nil || !locked {
		t.Fatalf("TryLock over stale socket = %v, %v; want true, nil", locked, err)
	}
	lock.Unlock()
	if _, err := os.Stat(filepath.Join(dir, "instance.sock")); !os.IsNotExist(err) {
		t.Errorf("socket file remains after Unlock: %v", err)
	}
}

func TestSingleInstanceLockRefusesSquattedDirectories(t *testing.T) {
	xdg := runtimeDir(t)
	tmp := t.TempDir()
	elsewhere := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	t.Setenv("TMPDIR", tmp)
	// A symlinked candidate stands in for a directory another user
	// controls; both candidates are unusable here.
	if err := os.Symlink(elsewhere, filepath.Join(xdg, "daak")); err != nil {
		t.Fatalf("symlink XDG candidate: %v", err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(tmp, fmt.Sprintf("daak-%d", os.Getuid()))); err != nil {
		t.Fatalf("symlink temp candidate: %v", err)
	}

	lock := NewSingleInstanceLock()
	locked, err := lock.TryLock("show")
	if err == nil {
		t.Fatal("TryLock succeeded with every socket directory squatted, want an error")
	}
	if !locked {
		t.Error("TryLock locked = false, want true so the app still starts without the lock")
	}
	lock.Unlock()
}

// runtimeDir returns a directory standing in for $XDG_RUNTIME_DIR,
// which the login session creates with mode 0700 (t.TempDir may be
// group-writable depending on umask).
func runtimeDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatalf("chmod runtime dir: %v", err)
	}
	return dir
}
