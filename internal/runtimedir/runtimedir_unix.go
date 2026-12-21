//go:build linux || darwin

// Package runtimedir provides the private directory that holds Daak's
// Unix sockets (single-instance and IPC) on Linux and macOS.
//
// The directory must never be one another local user can control: a
// pre-created ("squatted") socket directory would let that user
// intercept single-instance activation messages or impersonate the IPC
// server. SocketDir therefore prefers $XDG_RUNTIME_DIR (per-user,
// mode 0700 by specification) and otherwise falls back to a
// daak-{uid} directory under the system temporary directory — on
// macOS, which has no XDG_RUNTIME_DIR, os.TempDir is the per-user
// $TMPDIR (/var/folders/.../T), so the fallback stays inside a
// directory only the current user can traverse. Whichever candidate
// is used, the directory itself is verified before use: it must be a
// real directory (not a symlink), owned by the current user, with
// mode 0700. A candidate that fails verification is refused and the
// next one is tried; if every candidate fails, SocketDir returns an
// error rather than handing back an attacker-controlled directory.
package runtimedir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrNotOwnedByCurrentUser reports a path owned by a different user
// than the one running Daak.
var ErrNotOwnedByCurrentUser = errors.New("path is owned by a different user")

// Indirected for tests, which simulate directories owned by another
// user without needing a second account.
var (
	lstat  = os.Lstat
	getuid = os.Getuid
)

// SocketDir returns the verified private directory for Daak's Unix
// sockets, creating it with mode 0700 if needed.
func SocketDir() (string, error) {
	var failures []string

	if base := os.Getenv("XDG_RUNTIME_DIR"); base != "" && filepath.IsAbs(base) {
		dir, err := xdgSocketDir(base)
		if err == nil {
			return dir, nil
		}
		failures = append(failures, err.Error())
	}

	dir, err := ensurePrivateDir(filepath.Join(os.TempDir(), fmt.Sprintf("daak-%d", getuid())))
	if err == nil {
		return dir, nil
	}
	failures = append(failures, err.Error())

	return "", fmt.Errorf("no safe socket directory available: %s", strings.Join(failures, "; "))
}

// SocketPath returns the path of the named socket inside SocketDir.
// The name must be a plain file name, never a path.
func SocketPath(name string) (string, error) {
	if name == "" || name != filepath.Base(name) || strings.ContainsRune(name, filepath.Separator) {
		return "", fmt.Errorf("invalid socket name %q", name)
	}
	dir, err := SocketDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

// VerifyPathOwner checks that path is owned by the current user. It
// returns an error wrapping fs.ErrNotExist when path does not exist,
// and ErrNotOwnedByCurrentUser when another user owns it. Callers
// use it before dialling or removing a socket file, so a socket
// planted by another user is never trusted or cleaned up as if it
// were Daak's own stale socket.
func VerifyPathOwner(path string) error {
	info, err := lstat(path)
	if err != nil {
		return err
	}
	return checkOwner(path, info)
}

// xdgSocketDir verifies the $XDG_RUNTIME_DIR base itself before
// creating Daak's subdirectory inside it. The base is created by the
// login session, never by Daak: a missing, foreign-owned, symlinked
// or group/world-writable base means the variable does not point at
// the genuine per-user runtime directory, so it is refused and the
// caller falls back to the temporary directory.
func xdgSocketDir(base string) (string, error) {
	info, err := lstat(base)
	if err != nil {
		return "", fmt.Errorf("XDG_RUNTIME_DIR %s: %w", base, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("XDG_RUNTIME_DIR %s is not a directory", base)
	}
	if err := checkOwner(base, info); err != nil {
		return "", fmt.Errorf("XDG_RUNTIME_DIR: %w", err)
	}
	if perm := info.Mode().Perm(); perm&0022 != 0 {
		return "", fmt.Errorf("XDG_RUNTIME_DIR %s is group/world-writable (mode %o)", base, perm)
	}
	return ensurePrivateDir(filepath.Join(base, "daak"))
}

// ensurePrivateDir creates dir with mode 0700 if needed and verifies
// that it is a real directory owned by the current user with mode
// exactly 0700. An existing directory owned by the current user with
// looser permissions is tightened; anything else — another user's
// directory, a symlink, a plain file — is refused untouched.
func ensurePrivateDir(dir string) (string, error) {
	info, err := lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if mkErr := os.Mkdir(dir, 0700); mkErr != nil {
			if !errors.Is(mkErr, os.ErrExist) {
				return "", fmt.Errorf("create socket directory %s: %w", dir, mkErr)
			}
			// Lost a race with another Daak process (or a squatter):
			// verify whoever won before trusting the directory.
			info, err = lstat(dir)
			if err != nil {
				return "", fmt.Errorf("stat socket directory %s: %w", dir, err)
			}
		} else {
			info, err = lstat(dir)
			if err != nil {
				return "", fmt.Errorf("stat socket directory %s: %w", dir, err)
			}
		}
	} else if err != nil {
		return "", fmt.Errorf("stat socket directory %s: %w", dir, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("socket directory %s is not a directory", dir)
	}
	if err := checkOwner(dir, info); err != nil {
		return "", err
	}
	if perm := info.Mode().Perm(); perm != 0700 {
		if err := os.Chmod(dir, 0700); err != nil {
			return "", fmt.Errorf("tighten socket directory %s permissions: %w", dir, err)
		}
		info, err = lstat(dir)
		if err != nil {
			return "", fmt.Errorf("stat socket directory %s: %w", dir, err)
		}
		if err := checkOwner(dir, info); err != nil {
			return "", err
		}
		if perm := info.Mode().Perm(); perm != 0700 {
			return "", fmt.Errorf("socket directory %s has mode %o, want 0700", dir, perm)
		}
	}
	return dir, nil
}

func checkOwner(path string, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot determine owner of %s", path)
	}
	if int(stat.Uid) != getuid() {
		return fmt.Errorf("%s: %w", path, ErrNotOwnedByCurrentUser)
	}
	return nil
}
