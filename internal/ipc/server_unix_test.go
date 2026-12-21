//go:build linux || darwin

package ipc

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUnixServerSocketInXDGRuntimeDir(t *testing.T) {
	xdg := runtimeDir(t)
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	t.Setenv("TMPDIR", t.TempDir())

	tokenMgr, err := NewTokenManager()
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}
	server := NewUnixServer(tokenMgr)

	want := filepath.Join(xdg, "daak", "ipc.sock")
	if got := server.Address(); got != want {
		t.Fatalf("Address = %q, want %q", got, want)
	}

	// A stale socket from a previous run is cleaned up on Start.
	stale, err := net.Listen("unix", want)
	if err != nil {
		t.Fatalf("listen stale socket: %v", err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()

	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan error, 1)
	go func() { started <- server.Start(ctx) }()

	deadline := time.Now().Add(2 * time.Second)
	for {
		conn, err := net.DialTimeout("unix", want, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("IPC socket never became diallable: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	if err := server.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := <-started; err != nil {
		t.Fatalf("Start returned %v, want nil on shutdown", err)
	}
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Errorf("socket file remains after Stop: %v", err)
	}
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
