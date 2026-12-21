package smtp

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"fmt"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

func TestMechanismAdvertised(t *testing.T) {
	tests := []struct {
		name       string
		mechanisms string
		mechanism  string
		want       bool
	}{
		{"login-only server advertises LOGIN", "GSSAPI NTLM LOGIN", "LOGIN", true},
		{"login-only server does not advertise PLAIN", "GSSAPI NTLM LOGIN", "PLAIN", false},
		{"plain and login both advertised: PLAIN", "PLAIN LOGIN", "PLAIN", true},
		{"plain and login both advertised: LOGIN", "PLAIN LOGIN", "LOGIN", true},
		{"empty advertisement", "", "PLAIN", false},
		{"case-insensitive match", "login plain", "PLAIN", true},
		{"no substring false positive", "XPLAIN", "PLAIN", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mechanismAdvertised(tt.mechanisms, tt.mechanism)
			if got != tt.want {
				t.Errorf("mechanismAdvertised(%q, %q) = %v, want %v", tt.mechanisms, tt.mechanism, got, tt.want)
			}
		})
	}
}

// fakeSMTPServer speaks just enough SMTP to accept one connection, advertise
// the given AUTH mechanisms on EHLO, and accept any AUTH attempt (or reject
// every attempt when rejectAuth is set). It records each AUTH command line it
// receives on authCmd.
func fakeSMTPServer(t *testing.T, authAdvert string, rejectAuth bool, authCmd chan<- string) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		fmt.Fprintf(conn, "220 fake ESMTP ready\r\n")
		for {
			line, readErr := r.ReadString('\n')
			if readErr != nil {
				return
			}
			cmd := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(cmd, "EHLO"):
				fmt.Fprintf(conn, "250-fake\r\n250-AUTH %s\r\n250 8BITMIME\r\n", authAdvert)
			case strings.HasPrefix(cmd, "AUTH LOGIN"):
				authCmd <- strings.TrimSpace(line)
				if rejectAuth {
					fmt.Fprintf(conn, "504 5.5.4 Unrecognized authentication type\r\n")
					continue
				}
				// Base64 "Username:" / "Password:" challenges
				fmt.Fprintf(conn, "334 VXNlcm5hbWU6\r\n")
				if _, err := r.ReadString('\n'); err != nil {
					return
				}
				fmt.Fprintf(conn, "334 UGFzc3dvcmQ6\r\n")
				if _, err := r.ReadString('\n'); err != nil {
					return
				}
				fmt.Fprintf(conn, "235 2.7.0 Authentication successful\r\n")
			case strings.HasPrefix(cmd, "AUTH PLAIN"):
				authCmd <- strings.TrimSpace(line)
				if rejectAuth {
					fmt.Fprintf(conn, "504 5.5.4 Unrecognized authentication type\r\n")
					continue
				}
				fmt.Fprintf(conn, "235 2.7.0 Authentication successful\r\n")
			case strings.HasPrefix(cmd, "QUIT"):
				fmt.Fprintf(conn, "221 bye\r\n")
				return
			default:
				fmt.Fprintf(conn, "250 ok\r\n")
			}
		}
	}()
	return ln
}

// TestLoginMechanismSelection verifies which SASL mechanism the client puts on
// the wire, per advertisement and per manual override (#355).
func TestLoginMechanismSelection(t *testing.T) {
	tests := []struct {
		name          string
		authAdvert    string
		authMechanism string
		wantCmd       string
	}{
		{"auto picks LOGIN when PLAIN not advertised", "GSSAPI NTLM LOGIN", "", "AUTH LOGIN"},
		{"auto picks PLAIN when advertised", "PLAIN LOGIN", "", "AUTH PLAIN"},
		{"manual login override beats PLAIN advertisement", "PLAIN LOGIN", "login", "AUTH LOGIN"},
		{"manual plain override", "GSSAPI NTLM LOGIN", "plain", "AUTH PLAIN"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			authCmd := make(chan string, 1)
			ln := fakeSMTPServer(t, tt.authAdvert, false, authCmd)
			defer ln.Close()

			addr := ln.Addr().(*net.TCPAddr)
			config := DefaultConfig()
			config.Host = "127.0.0.1"
			config.Port = addr.Port
			config.Security = SecurityNone
			config.Username = "user"
			config.Password = "pass"
			config.AuthMechanism = tt.authMechanism
			config.ConnectTimeout = 5 * time.Second
			config.ReadTimeout = 5 * time.Second
			config.WriteTimeout = 5 * time.Second

			client := NewClient(config)
			if err := client.Connect(); err != nil {
				t.Fatalf("connect: %v", err)
			}
			defer client.Close()
			if err := client.Login(); err != nil {
				t.Fatalf("login: %v", err)
			}

			select {
			case got := <-authCmd:
				if !strings.HasPrefix(strings.ToUpper(got), tt.wantCmd) {
					t.Errorf("server received %q, want prefix %q", got, tt.wantCmd)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no AUTH command received")
			}
		})
	}
}

// TestForcedMechanismFailsWithoutFallback verifies that a manually forced
// mechanism which the server rejects produces a clean authentication error and
// does NOT fall back to another mechanism.
func TestForcedMechanismFailsWithoutFallback(t *testing.T) {
	tests := []struct {
		name          string
		authMechanism string
		wantCmd       string
	}{
		{"forced LOGIN rejected", "login", "AUTH LOGIN"},
		{"forced PLAIN rejected", "plain", "AUTH PLAIN"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			authCmd := make(chan string, 4)
			ln := fakeSMTPServer(t, "GSSAPI NTLM", true, authCmd)
			defer ln.Close()

			addr := ln.Addr().(*net.TCPAddr)
			config := DefaultConfig()
			config.Host = "127.0.0.1"
			config.Port = addr.Port
			config.Security = SecurityNone
			config.Username = "user"
			config.Password = "pass"
			config.AuthMechanism = tt.authMechanism
			config.ConnectTimeout = 5 * time.Second
			config.ReadTimeout = 5 * time.Second
			config.WriteTimeout = 5 * time.Second

			client := NewClient(config)
			if err := client.Connect(); err != nil {
				t.Fatalf("connect: %v", err)
			}
			defer client.Close()

			err := client.Login()
			if err == nil {
				t.Fatal("Login() succeeded, want authentication error")
			}
			if !strings.Contains(err.Error(), "authentication failed") {
				t.Errorf("error = %q, want it to contain %q", err, "authentication failed")
			}

			// Exactly one AUTH attempt — the forced mechanism, no fallback.
			select {
			case got := <-authCmd:
				if !strings.HasPrefix(strings.ToUpper(got), tt.wantCmd) {
					t.Errorf("server received %q, want prefix %q", got, tt.wantCmd)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no AUTH command received")
			}
			select {
			case extra := <-authCmd:
				t.Errorf("unexpected second AUTH attempt: %q", extra)
			case <-time.After(100 * time.Millisecond):
				// no fallback attempt — expected
			}
		})
	}
}

// transactionalSMTPServer speaks SMTP with a strict transaction state
// machine: after a rejected RCPT the connection stays mid-transaction
// and a further MAIL FROM is refused (503) until RSET. It rejects RCPT
// for bad@example.com and accepts everything else. rsetSeen counts the
// RSET commands it received.
func transactionalSMTPServer(t *testing.T, rsetSeen chan<- struct{}) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		fmt.Fprintf(conn, "220 fake ESMTP ready\r\n")
		inTransaction := false
		for {
			line, readErr := r.ReadString('\n')
			if readErr != nil {
				return
			}
			trimmed := strings.TrimSpace(line)
			cmd := strings.ToUpper(trimmed)
			switch {
			case strings.HasPrefix(cmd, "EHLO"):
				fmt.Fprintf(conn, "250-fake\r\n250 8BITMIME\r\n")
			case strings.HasPrefix(cmd, "MAIL FROM"):
				if inTransaction {
					fmt.Fprintf(conn, "503 Bad sequence of commands\r\n")
					continue
				}
				inTransaction = true
				fmt.Fprintf(conn, "250 ok\r\n")
			case strings.HasPrefix(cmd, "RCPT TO"):
				if strings.Contains(strings.ToLower(trimmed), "bad@example.com") {
					fmt.Fprintf(conn, "550 No such user\r\n")
					continue
				}
				fmt.Fprintf(conn, "250 ok\r\n")
			case strings.HasPrefix(cmd, "DATA"):
				fmt.Fprintf(conn, "354 End data with <CR><LF>.<CR><LF>\r\n")
				for {
					dataLine, derr := r.ReadString('\n')
					if derr != nil {
						return
					}
					if strings.TrimSpace(dataLine) == "." {
						break
					}
				}
				inTransaction = false
				fmt.Fprintf(conn, "250 ok: queued\r\n")
			case strings.HasPrefix(cmd, "RSET"):
				inTransaction = false
				select {
				case rsetSeen <- struct{}{}:
				default:
				}
				fmt.Fprintf(conn, "250 ok\r\n")
			case strings.HasPrefix(cmd, "QUIT"):
				fmt.Fprintf(conn, "221 bye\r\n")
				return
			default:
				fmt.Fprintf(conn, "250 ok\r\n")
			}
		}
	}()
	return ln
}

// TestSendMail_ResetsSessionAfterError (fourth-audit finding 10): one bad
// recipient must not poison the shared connection for the next row —
// SendMail issues RSET after the failure, so the following send succeeds
// instead of failing with a stale-transaction 503.
func TestSendMail_ResetsSessionAfterError(t *testing.T) {
	rsetSeen := make(chan struct{}, 4)
	ln := transactionalSMTPServer(t, rsetSeen)
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)

	c := NewClient(ClientConfig{
		Host:     "127.0.0.1",
		Port:     addr.Port,
		Security: SecurityNone,
	})
	if err := c.Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer c.Close()

	msg := []byte("Subject: test\r\n\r\nhello\r\n")
	if err := c.SendMail("from@example.com", []string{"bad@example.com"}, msg); err == nil {
		t.Fatal("SendMail to a rejected recipient should fail")
	}
	select {
	case <-rsetSeen:
	default:
		t.Fatal("SendMail did not issue RSET after the failed recipient")
	}
	if err := c.SendMail("from@example.com", []string{"good@example.com"}, msg); err != nil {
		t.Fatalf("SendMail after a failed recipient should succeed on the reset connection: %v", err)
	}
}

// recordingSMTPServer speaks enough SMTP for the STARTTLS tests: it records
// every command line it receives (plaintext and, after a successful upgrade,
// decrypted) on lines, optionally advertises STARTTLS on EHLO, and accepts
// AUTH PLAIN and one message. When rejectStartTLS is set it advertises
// STARTTLS but refuses the upgrade command.
func recordingSMTPServer(t *testing.T, advertiseStartTLS, rejectStartTLS bool, lines chan<- string) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	serverTLS := testServerTLSConfig(t)
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		encrypted := false
		fmt.Fprintf(conn, "220 fake ESMTP ready\r\n")
		for {
			line, readErr := r.ReadString('\n')
			if readErr != nil {
				return
			}
			trimmed := strings.TrimSpace(line)
			select {
			case lines <- trimmed:
			default:
			}
			cmd := strings.ToUpper(trimmed)
			switch {
			case strings.HasPrefix(cmd, "EHLO"):
				if advertiseStartTLS && !encrypted {
					fmt.Fprintf(conn, "250-fake\r\n250-STARTTLS\r\n250 AUTH PLAIN LOGIN\r\n")
				} else {
					fmt.Fprintf(conn, "250-fake\r\n250 AUTH PLAIN LOGIN\r\n")
				}
			case cmd == "STARTTLS":
				if rejectStartTLS {
					fmt.Fprintf(conn, "454 4.7.0 TLS not available\r\n")
					continue
				}
				fmt.Fprintf(conn, "220 2.0.0 Ready to start TLS\r\n")
				tlsConn := tls.Server(conn, serverTLS)
				if hsErr := tlsConn.Handshake(); hsErr != nil {
					return
				}
				conn = tlsConn
				r = bufio.NewReader(conn)
				encrypted = true
			case strings.HasPrefix(cmd, "AUTH PLAIN"):
				fmt.Fprintf(conn, "235 2.7.0 Authentication successful\r\n")
			case strings.HasPrefix(cmd, "DATA"):
				fmt.Fprintf(conn, "354 End data with <CR><LF>.<CR><LF>\r\n")
				for {
					dataLine, derr := r.ReadString('\n')
					if derr != nil {
						return
					}
					if strings.TrimSpace(dataLine) == "." {
						break
					}
				}
				fmt.Fprintf(conn, "250 ok: queued\r\n")
			case strings.HasPrefix(cmd, "QUIT"):
				fmt.Fprintf(conn, "221 bye\r\n")
				return
			default:
				fmt.Fprintf(conn, "250 ok\r\n")
			}
		}
	}()
	return ln
}

// testServerTLSConfig builds a self-signed certificate for 127.0.0.1 so the
// fake server can complete a real STARTTLS handshake.
func testServerTLSConfig(t *testing.T) *tls.Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{der},
			PrivateKey:  key,
		}},
		MinVersion: tls.VersionTLS12,
	}
}

func startTLSTestConfig(port int, security SecurityType) ClientConfig {
	config := DefaultConfig()
	config.Host = "127.0.0.1"
	config.Port = port
	config.Security = security
	config.Username = "user@example.com"
	config.Password = "s3cret-password"
	config.ConnectTimeout = 5 * time.Second
	config.ReadTimeout = 5 * time.Second
	config.WriteTimeout = 5 * time.Second
	// The fake server uses a self-signed certificate; verification is not
	// what these tests exercise.
	config.TLSConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // test-only fake server
	return config
}

func drainLines(lines <-chan string) []string {
	var got []string
	for {
		select {
		case line := <-lines:
			got = append(got, line)
		default:
			return got
		}
	}
}

// TestConnect_StartTLSRequiredButNotAdvertised: when the account requires
// STARTTLS and the server does not offer it, Connect must fail and nothing
// sensitive may cross the plaintext connection — no AUTH, no credentials,
// no mail. Silently continuing unencrypted would expose both.
func TestConnect_StartTLSRequiredButNotAdvertised(t *testing.T) {
	lines := make(chan string, 32)
	ln := recordingSMTPServer(t, false, false, lines)
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)

	client := NewClient(startTLSTestConfig(addr.Port, SecurityStartTLS))
	err := client.Connect()
	if err == nil {
		t.Fatal("Connect() succeeded against a server without STARTTLS, want error")
	}
	if !strings.Contains(err.Error(), "STARTTLS") {
		t.Errorf("error = %q, want it to mention STARTTLS", err)
	}
	// A caller that ignores the Connect error still must not be able to
	// authenticate or send over the plaintext connection.
	if loginErr := client.Login(); loginErr == nil {
		t.Error("Login() after failed Connect() succeeded, want error")
	}
	if sendErr := client.SendMail("user@example.com", []string{"rcpt@example.com"}, []byte("Subject: x\r\n\r\nbody\r\n")); sendErr == nil {
		t.Error("SendMail() after failed Connect() succeeded, want error")
	}

	time.Sleep(100 * time.Millisecond)
	passwordB64 := base64.StdEncoding.EncodeToString([]byte("\x00user@example.com\x00s3cret-password"))
	for _, line := range drainLines(lines) {
		upper := strings.ToUpper(line)
		if strings.HasPrefix(upper, "AUTH") || strings.HasPrefix(upper, "MAIL FROM") {
			t.Errorf("server received %q over plaintext, want no AUTH or mail", line)
		}
		if strings.Contains(line, "s3cret-password") || strings.Contains(line, passwordB64) {
			t.Errorf("server received credentials over plaintext: %q", line)
		}
	}
}

// TestConnect_StartTLSUpgradeRefused: STARTTLS advertised but the upgrade
// itself fails — Connect must fail rather than fall back to plaintext.
func TestConnect_StartTLSUpgradeRefused(t *testing.T) {
	lines := make(chan string, 32)
	ln := recordingSMTPServer(t, true, true, lines)
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)

	client := NewClient(startTLSTestConfig(addr.Port, SecurityStartTLS))
	if err := client.Connect(); err == nil {
		t.Fatal("Connect() succeeded when the STARTTLS upgrade was refused, want error")
	}
	if loginErr := client.Login(); loginErr == nil {
		t.Error("Login() after failed Connect() succeeded, want error")
	}

	time.Sleep(100 * time.Millisecond)
	for _, line := range drainLines(lines) {
		if strings.HasPrefix(strings.ToUpper(line), "AUTH") {
			t.Errorf("server received %q over plaintext, want no AUTH", line)
		}
	}
}

// TestConnect_StartTLSAdvertisedUpgrades: the normal STARTTLS path still
// works — upgrade first, then AUTH over the encrypted connection.
func TestConnect_StartTLSAdvertisedUpgrades(t *testing.T) {
	lines := make(chan string, 32)
	ln := recordingSMTPServer(t, true, false, lines)
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)

	client := NewClient(startTLSTestConfig(addr.Port, SecurityStartTLS))
	if err := client.Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer client.Close()
	if err := client.Login(); err != nil {
		t.Fatalf("Login: %v", err)
	}

	time.Sleep(100 * time.Millisecond)
	got := drainLines(lines)
	startTLSAt, authAt := -1, -1
	for i, line := range got {
		upper := strings.ToUpper(line)
		if upper == "STARTTLS" && startTLSAt < 0 {
			startTLSAt = i
		}
		if strings.HasPrefix(upper, "AUTH") && authAt < 0 {
			authAt = i
		}
	}
	if startTLSAt < 0 {
		t.Errorf("server never received STARTTLS; lines: %v", got)
	}
	if authAt < 0 {
		t.Errorf("server never received AUTH; lines: %v", got)
	}
	if startTLSAt >= 0 && authAt >= 0 && authAt < startTLSAt {
		t.Errorf("AUTH (line %d) sent before STARTTLS (line %d); lines: %v", authAt, startTLSAt, got)
	}
}

// TestConnect_NoneSecurityPlaintextStillWorks: an explicit user choice of
// no encryption is not a downgrade and must keep working.
func TestConnect_NoneSecurityPlaintextStillWorks(t *testing.T) {
	lines := make(chan string, 32)
	ln := recordingSMTPServer(t, false, false, lines)
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)

	client := NewClient(startTLSTestConfig(addr.Port, SecurityNone))
	if err := client.Connect(); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer client.Close()
	if err := client.Login(); err != nil {
		t.Fatalf("Login: %v", err)
	}
	msg := []byte("Subject: test\r\n\r\nhello\r\n")
	if err := client.SendMail("user@example.com", []string{"rcpt@example.com"}, msg); err != nil {
		t.Fatalf("SendMail: %v", err)
	}
}

// TestConnect_UnknownSecurityRefused: an unrecognised security value must
// fail closed before dialling, never fall through to a plaintext (or nil)
// connection.
func TestConnect_UnknownSecurityRefused(t *testing.T) {
	lines := make(chan string, 32)
	ln := recordingSMTPServer(t, false, false, lines)
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)

	client := NewClient(startTLSTestConfig(addr.Port, SecurityType("bogus")))
	err := client.Connect()
	if err == nil {
		t.Fatal("Connect() succeeded with an unknown security setting, want error")
	}
	if !strings.Contains(err.Error(), "bogus") {
		t.Errorf("error = %q, want it to name the unsupported setting", err)
	}

	time.Sleep(100 * time.Millisecond)
	if got := drainLines(lines); len(got) != 0 {
		t.Errorf("server received %v, want no connection at all", got)
	}
}
