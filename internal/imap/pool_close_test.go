package imap

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// startFakeIMAPServer runs a minimal IMAP server good enough for
// Connect/Login/Select/NOOP/LOGOUT, so pool tests can hold a real
// checked-out connection. Returns host and port.
func startFakeIMAPServer(t *testing.T) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveFakeIMAPConn(conn)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

func serveFakeIMAPConn(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	fmt.Fprintf(conn, "* OK [CAPABILITY IMAP4rev1] fake ready\r\n")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		tag := fields[0]
		switch strings.ToUpper(fields[1]) {
		case "LOGIN":
			fmt.Fprintf(conn, "%s OK LOGIN completed\r\n", tag)
		case "CAPABILITY":
			fmt.Fprintf(conn, "* CAPABILITY IMAP4rev1\r\n%s OK CAPABILITY completed\r\n", tag)
		case "SELECT", "EXAMINE":
			fmt.Fprintf(conn, "* 0 EXISTS\r\n* OK [UIDVALIDITY 1] ok\r\n* OK [UIDNEXT 1] ok\r\n%s OK [READ-WRITE] SELECT completed\r\n", tag)
		case "LOGOUT":
			fmt.Fprintf(conn, "* BYE bye\r\n%s OK LOGOUT completed\r\n", tag)
			return
		default: // NOOP and anything else
			fmt.Fprintf(conn, "%s OK completed\r\n", tag)
		}
	}
}

func newFakePool(t *testing.T) *Pool {
	t.Helper()
	host, port := startFakeIMAPServer(t)
	return NewPool(DefaultPoolConfig(), func(accountID string) (*ClientConfig, error) {
		return &ClientConfig{
			Host:           host,
			Port:           port,
			Security:       SecurityNone,
			Username:       "user@example.com",
			Password:       "secret",
			ConnectTimeout: 5 * time.Second,
			ReadTimeout:    5 * time.Second,
			WriteTimeout:   5 * time.Second,
		}, nil
	})
}

// Upstream hkdb/aerion#509: the sleep handler calls CloseAll while a sync
// may hold a connection checked out. Closing must never nil out the client
// another goroutine is about to use — Client() must keep returning the same
// non-nil client, and using it must fail with an error, never panic.
func TestCloseAll_CheckedOutConnectionClientNeverNil(t *testing.T) {
	pool := newFakePool(t)
	ctx := context.Background()

	conn, err := pool.GetConnection(ctx, "acct")
	if err != nil {
		t.Fatalf("GetConnection: %v", err)
	}
	before := conn.Client()
	if before == nil {
		t.Fatal("Client() nil for a freshly checked-out connection")
	}

	// System sleep: close everything while the sync still holds conn.
	pool.CloseAll()

	after := conn.Client()
	if after == nil {
		t.Fatal("Client() nil after CloseAll: a sync dereferencing it would panic")
	}
	if after != before {
		t.Fatal("Client() returned a different client after CloseAll")
	}

	// The in-flight sync's next command fails cleanly with an error.
	if _, err := after.SelectMailbox(ctx, "INBOX"); err == nil {
		t.Fatal("SelectMailbox on a force-closed connection returned nil error")
	}

	// Releasing the dead connection must not resurrect it in the pool.
	pool.Release(conn)
	pool.mu.Lock()
	remaining := len(pool.connections["acct"])
	pool.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("pool holds %d connections after Release of a closed connection, want 0", remaining)
	}

	// Discard and a second CloseAll are idempotent.
	pool.Discard(conn)
	pool.CloseAll()

	// The pool still serves fresh connections afterwards (wake).
	conn2, err := pool.GetConnection(ctx, "acct")
	if err != nil {
		t.Fatalf("GetConnection after CloseAll: %v", err)
	}
	if conn2.Client() == nil {
		t.Fatal("Client() nil for connection created after CloseAll")
	}
	pool.Release(conn2)
}

// The pc.client access itself must be race-free: concurrent Client() readers
// (sync goroutines) against CloseAll/Discard (sleep handler). Run with
// -race to prove it; the nil check also catches the #509 panic shape.
func TestCloseAll_ConcurrentClientAccess(t *testing.T) {
	pool := newFakePool(t)
	ctx := context.Background()

	conn, err := pool.GetConnection(ctx, "acct")
	if err != nil {
		t.Fatalf("GetConnection: %v", err)
	}

	var wg sync.WaitGroup
	var nilSeen sync.Once
	nilClient := false
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				c := conn.Client()
				if c == nil {
					nilSeen.Do(func() { nilClient = true })
					continue
				}
				_ = c.Caps()
			}
		}()
	}

	pool.CloseAll()
	pool.Discard(conn)
	wg.Wait()

	if nilClient {
		t.Fatal("a concurrent reader saw Client() == nil during CloseAll")
	}
}
