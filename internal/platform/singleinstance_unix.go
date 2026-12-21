//go:build linux || darwin

package platform

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/absonsnet/daak/internal/logging"
	"github.com/absonsnet/daak/internal/runtimedir"
)

// unixSingleInstanceLock uses a Unix socket for single-instance
// detection on Linux and macOS. The socket lives alongside the IPC
// socket in the verified private runtime directory
// ($XDG_RUNTIME_DIR/daak when available, otherwise a daak-{uid}
// directory under the temporary directory — on macOS the per-user
// $TMPDIR; see internal/runtimedir). A socket directory owned by
// another user is refused, never used, so a pre-created directory
// cannot intercept activation messages.
type unixSingleInstanceLock struct {
	listener   net.Listener
	socketPath string
	onShow     func(data string)
	mu         sync.Mutex
	done       chan struct{}
	unlockOnce sync.Once
}

// NewSingleInstanceLock creates a new single-instance lock.
func NewSingleInstanceLock() SingleInstanceLock {
	return &unixSingleInstanceLock{
		done: make(chan struct{}),
	}
}

// TryLock attempts to acquire the single-instance lock.
// activateMsg is the command to send to an existing instance (e.g. "show" or "mailto:...").
func (l *unixSingleInstanceLock) TryLock(activateMsg string) (bool, error) {
	log := logging.WithComponent("singleinstance")

	socketPath, err := runtimedir.SocketPath("instance.sock")
	if err != nil {
		return true, fmt.Errorf("failed to build socket path: %w", err)
	}
	l.socketPath = socketPath

	// Try to listen on the socket (atomic — only one process succeeds)
	listener, err := net.Listen("unix", socketPath)
	if err == nil {
		// We are the first instance
		l.listener = listener
		go l.acceptLoop()
		log.Info().Str("socket", socketPath).Msg("Single-instance lock acquired")
		return true, nil
	}

	// Listen failed. Only ever dial or remove a socket file owned by
	// the current user: another user's socket was planted, and
	// sending it the activation command (then exiting as if Daak
	// were already running) is exactly the squatting attack. Refuse
	// and let the app start without single-instance protection.
	if ownerErr := runtimedir.VerifyPathOwner(socketPath); ownerErr != nil {
		if errors.Is(ownerErr, fs.ErrNotExist) {
			// The socket vanished between listen and stat (the
			// previous instance exited): retry once.
			listener, err = net.Listen("unix", socketPath)
			if err != nil {
				return true, fmt.Errorf("failed to acquire lock after cleanup: %w", err)
			}
			l.listener = listener
			go l.acceptLoop()
			log.Info().Str("socket", socketPath).Msg("Single-instance lock acquired after cleanup")
			return true, nil
		}
		return true, fmt.Errorf("refusing to use single-instance socket: %w", ownerErr)
	}

	// Try to activate the existing instance
	conn, dialErr := net.DialTimeout("unix", socketPath, 2*time.Second)
	if dialErr == nil {
		// Existing instance is alive — send activation command
		_, _ = conn.Write([]byte(activateMsg + "\n"))
		conn.Close()
		log.Info().Str("command", activateMsg).Msg("Activated existing instance")
		return false, nil
	}

	// Socket exists but no one is listening — stale socket, remove and retry
	log.Warn().Msg("Stale instance socket found, removing")
	os.Remove(socketPath)

	listener, err = net.Listen("unix", socketPath)
	if err != nil {
		return true, fmt.Errorf("failed to acquire lock after cleanup: %w", err)
	}

	l.listener = listener
	go l.acceptLoop()
	log.Info().Str("socket", socketPath).Msg("Single-instance lock acquired after cleanup")
	return true, nil
}

// SetOnShow sets the callback invoked when a second instance sends a command.
func (l *unixSingleInstanceLock) SetOnShow(fn func(data string)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.onShow = fn
}

// Unlock releases the lock and cleans up resources. The socket file
// is removed only when this process actually bound it: after a
// refused or failed TryLock the path may belong to another instance
// (or to a squatter) and must be left alone.
func (l *unixSingleInstanceLock) Unlock() {
	l.unlockOnce.Do(func() {
		close(l.done)
		if l.listener != nil {
			l.listener.Close()
			if l.socketPath != "" {
				os.Remove(l.socketPath)
			}
		}
	})
}

// acceptLoop handles incoming connections from second instances.
func (l *unixSingleInstanceLock) acceptLoop() {
	log := logging.WithComponent("singleinstance")

	for {
		conn, err := l.listener.Accept()
		if err != nil {
			select {
			case <-l.done:
				return
			default:
				log.Debug().Err(err).Msg("Accept error")
				return
			}
		}
		go l.handleConnection(conn)
	}
}

// handleConnection reads the command from a second instance.
func (l *unixSingleInstanceLock) handleConnection(conn net.Conn) {
	defer conn.Close()
	log := logging.WithComponent("singleinstance")

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	scanner := bufio.NewScanner(conn)
	// Limit scanner buffer to 2KB — no legitimate command exceeds this
	scanner.Buffer(make([]byte, 2048), 2048)
	if !scanner.Scan() {
		return
	}

	cmd := scanner.Text()
	// Command allowlist: only accept "show" or "mailto:..." — reject everything else
	if cmd != "show" && !strings.HasPrefix(cmd, "mailto:") {
		log.Warn().Str("cmd", cmd).Msg("Rejected unknown command from second instance")
		return
	}

	l.mu.Lock()
	fn := l.onShow
	l.mu.Unlock()

	if fn == nil {
		// The callback is registered in runMainMode before wails.Run, so
		// this should not happen — if it does, the second launch's
		// command is lost and the user sees nothing. Log it loudly.
		log.Warn().Str("command", cmd).Msg("No show callback registered yet, dropping command from second instance")
		return
	}

	log.Info().Str("command", cmd).Msg("Command received from second instance")
	fn(cmd)
}
