//go:build linux || darwin

package ipc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"syscall"

	"github.com/absonsnet/daak/internal/runtimedir"
)

// UnixServer implements the Server interface using Unix domain sockets.
type UnixServer struct {
	*BaseServer
	socketPath string
}

// NewUnixServer creates a new Unix socket server.
func NewUnixServer(tokenMgr *TokenManager) *UnixServer {
	s := &UnixServer{
		BaseServer: NewBaseServer(tokenMgr),
	}
	// Pre-compute socket path so Address() works before Start()
	if path, err := s.createSocketPath(); err == nil {
		s.socketPath = path
		s.BaseServer.address = path
	}
	return s
}

// Start begins listening on the Unix socket.
func (s *UnixServer) Start(ctx context.Context) error {
	socketPath, err := s.createSocketPath()
	if err != nil {
		return fmt.Errorf("failed to create socket path: %w", err)
	}
	s.socketPath = socketPath

	// Remove a stale socket left by a previous run, but only our
	// own: a socket file owned by another user was planted, and
	// removing or binding over it would trust their directory.
	if err := runtimedir.VerifyPathOwner(socketPath); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("refusing to use IPC socket: %w", err)
		}
	} else if err := os.Remove(socketPath); err != nil {
		return fmt.Errorf("failed to remove stale IPC socket: %w", err)
	}

	// Set umask before creating socket to avoid TOCTOU race with Chmod
	oldMask := syscall.Umask(0077)
	listener, err := net.Listen("unix", socketPath)
	syscall.Umask(oldMask)
	if err != nil {
		return fmt.Errorf("failed to listen on socket: %w", err)
	}

	s.SetListener(listener, socketPath)

	return s.AcceptLoop(ctx)
}

// Stop gracefully shuts down the server and removes the socket file.
func (s *UnixServer) Stop() error {
	err := s.BaseServer.Stop()

	// Clean up socket file
	if s.socketPath != "" {
		os.Remove(s.socketPath)
	}

	return err
}

// createSocketPath returns the IPC socket path inside the verified
// private runtime directory ($XDG_RUNTIME_DIR/daak when available,
// otherwise a daak-{uid} directory under the temporary directory;
// see internal/runtimedir). A directory owned by another user is
// refused, never used.
func (s *UnixServer) createSocketPath() (string, error) {
	return runtimedir.SocketPath("ipc.sock")
}

// NewServer creates a new platform-appropriate IPC server.
// On Unix systems (Linux/macOS), this returns a UnixServer.
func NewServer(tokenMgr *TokenManager) Server {
	return NewUnixServer(tokenMgr)
}
