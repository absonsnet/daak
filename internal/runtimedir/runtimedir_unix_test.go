//go:build linux || darwin

package runtimedir

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// fakeInfo is an os.FileInfo with a chosen owner, used to simulate a
// directory pre-created ("squatted") by another local user.
type fakeInfo struct {
	mode os.FileMode
	uid  uint32
}

func (f fakeInfo) Name() string       { return "fake" }
func (f fakeInfo) Size() int64        { return 0 }
func (f fakeInfo) Mode() os.FileMode  { return f.mode }
func (f fakeInfo) ModTime() time.Time { return time.Time{} }
func (f fakeInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeInfo) Sys() any           { return &syscall.Stat_t{Uid: f.uid} }

// squat makes lstat report path as a 0700 directory owned by another
// user, exactly the pre-created directory an attacker would plant.
func squat(t *testing.T, paths ...string) {
	t.Helper()
	other := uint32(os.Getuid()) + 4242
	orig := lstat
	lstat = func(name string) (os.FileInfo, error) {
		for _, p := range paths {
			if name == p {
				return fakeInfo{mode: os.ModeDir | 0700, uid: other}, nil
			}
		}
		return orig(name)
	}
	t.Cleanup(func() { lstat = orig })
}

func TestSocketDirPrefersXDGRuntimeDir(t *testing.T) {
	xdg := runtimeDir(t)
	tmp := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	t.Setenv("TMPDIR", tmp)

	dir, err := SocketDir()
	if err != nil {
		t.Fatalf("SocketDir: %v", err)
	}
	if want := filepath.Join(xdg, "daak"); dir != want {
		t.Errorf("SocketDir = %q, want %q", dir, want)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat socket dir: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0700 {
		t.Errorf("socket dir perm = %o, want 0700", perm)
	}

	// A second call (the legitimate same-user case, e.g. the IPC
	// server after the single-instance lock) reuses the directory.
	again, err := SocketDir()
	if err != nil || again != dir {
		t.Errorf("second SocketDir = %q, %v; want %q, nil", again, err, dir)
	}
}

func TestSocketDirFallsBackToTempDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("TMPDIR", tmp)

	dir, err := SocketDir()
	if err != nil {
		t.Fatalf("SocketDir: %v", err)
	}
	want := filepath.Join(tmp, fmt.Sprintf("daak-%d", os.Getuid()))
	if dir != want {
		t.Errorf("SocketDir = %q, want %q", dir, want)
	}
}

func TestSocketDirIgnoresRelativeXDGRuntimeDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", "relative/runtime")
	t.Setenv("TMPDIR", tmp)

	dir, err := SocketDir()
	if err != nil {
		t.Fatalf("SocketDir: %v", err)
	}
	if filepath.Dir(dir) != tmp {
		t.Errorf("SocketDir = %q, want it under TMPDIR %q", dir, tmp)
	}
}

func TestSocketDirRefusesSquattedXDGSubdir(t *testing.T) {
	xdg := runtimeDir(t)
	tmp := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	t.Setenv("TMPDIR", tmp)
	squat(t, filepath.Join(xdg, "daak"))

	dir, err := SocketDir()
	if err != nil {
		t.Fatalf("SocketDir: %v", err)
	}
	if filepath.Dir(dir) != tmp {
		t.Errorf("SocketDir = %q, want fallback under TMPDIR %q, not the squatted XDG directory", dir, tmp)
	}
}

func TestSocketDirRefusesSquattedXDGRuntimeBase(t *testing.T) {
	xdg := runtimeDir(t)
	tmp := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	t.Setenv("TMPDIR", tmp)
	squat(t, xdg)

	dir, err := SocketDir()
	if err != nil {
		t.Fatalf("SocketDir: %v", err)
	}
	if filepath.Dir(dir) != tmp {
		t.Errorf("SocketDir = %q, want fallback under TMPDIR %q", dir, tmp)
	}
}

func TestSocketDirRefusesWhenEveryCandidateSquatted(t *testing.T) {
	xdg := runtimeDir(t)
	tmp := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	t.Setenv("TMPDIR", tmp)
	squat(t,
		filepath.Join(xdg, "daak"),
		filepath.Join(tmp, fmt.Sprintf("daak-%d", os.Getuid())),
	)

	dir, err := SocketDir()
	if err == nil {
		t.Fatalf("SocketDir = %q, want an error when every candidate is owned by another user", dir)
	}
	if dir != "" {
		t.Errorf("SocketDir = %q, want empty on refusal", dir)
	}
}

func TestSocketDirRefusesSymlink(t *testing.T) {
	xdg := runtimeDir(t)
	tmp := t.TempDir()
	elsewhere := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	t.Setenv("TMPDIR", tmp)
	if err := os.Symlink(elsewhere, filepath.Join(xdg, "daak")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	dir, err := SocketDir()
	if err != nil {
		t.Fatalf("SocketDir: %v", err)
	}
	if filepath.Dir(dir) != tmp {
		t.Errorf("SocketDir = %q, want fallback under TMPDIR %q, not the symlinked directory", dir, tmp)
	}
}

func TestSocketDirTightensOwnLooseDirectory(t *testing.T) {
	xdg := runtimeDir(t)
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	t.Setenv("TMPDIR", t.TempDir())
	sub := filepath.Join(xdg, "daak")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Chmod(sub, 0755); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	dir, err := SocketDir()
	if err != nil {
		t.Fatalf("SocketDir: %v", err)
	}
	if dir != sub {
		t.Fatalf("SocketDir = %q, want %q", dir, sub)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0700 {
		t.Errorf("socket dir perm = %o, want tightened to 0700", perm)
	}
}

func TestSocketPath(t *testing.T) {
	xdg := runtimeDir(t)
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	t.Setenv("TMPDIR", t.TempDir())

	path, err := SocketPath("ipc.sock")
	if err != nil {
		t.Fatalf("SocketPath: %v", err)
	}
	if want := filepath.Join(xdg, "daak", "ipc.sock"); path != want {
		t.Errorf("SocketPath = %q, want %q", path, want)
	}
	if _, err := SocketPath("../evil.sock"); err == nil {
		t.Error("SocketPath(../evil.sock) succeeded, want an error")
	}
}

func TestVerifyPathOwner(t *testing.T) {
	dir := t.TempDir()
	own := filepath.Join(dir, "instance.sock")
	if err := os.WriteFile(own, nil, 0600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := VerifyPathOwner(own); err != nil {
		t.Errorf("VerifyPathOwner(own file) = %v, want nil", err)
	}

	missing := filepath.Join(dir, "missing.sock")
	if err := VerifyPathOwner(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("VerifyPathOwner(missing) = %v, want fs.ErrNotExist", err)
	}

	squatted := filepath.Join(dir, "squatted.sock")
	squat(t, squatted)
	if err := VerifyPathOwner(squatted); !errors.Is(err, ErrNotOwnedByCurrentUser) {
		t.Errorf("VerifyPathOwner(other user's socket) = %v, want ErrNotOwnedByCurrentUser", err)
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
