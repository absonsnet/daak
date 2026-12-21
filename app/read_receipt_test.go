package app

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/absonsnet/daak/internal/account"
	"github.com/absonsnet/daak/internal/credentials"
	"github.com/absonsnet/daak/internal/database"
	"github.com/absonsnet/daak/internal/message"
)

type capturedReceipt struct {
	authUsername string
	authPassword string
	mailFrom     string
	rcptTo       []string
	data         string
}

// fakeReceiptSMTPServer accepts one SMTP session advertising only
// AUTH LOGIN, records the credentials and envelope it receives, and
// delivers the capture on the returned channel.
func fakeReceiptSMTPServer(t *testing.T) (int, <-chan capturedReceipt) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	port := ln.Addr().(*net.TCPAddr).Port
	captured := make(chan capturedReceipt, 1)

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var cap capturedReceipt
		reader := bufio.NewReader(conn)
		fmt.Fprintf(conn, "220 fake ESMTP\r\n")
		authStage := 0 // 1 = expecting username, 2 = expecting password
		inData := false
		var data strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				break
			}
			line = strings.TrimRight(line, "\r\n")
			if inData {
				if line == "." {
					inData = false
					cap.data = data.String()
					fmt.Fprintf(conn, "250 queued\r\n")
					continue
				}
				data.WriteString(line + "\r\n")
				continue
			}
			switch {
			case authStage == 1:
				decoded, _ := base64.StdEncoding.DecodeString(line)
				cap.authUsername = string(decoded)
				authStage = 2
				fmt.Fprintf(conn, "334 %s\r\n", base64.StdEncoding.EncodeToString([]byte("Password:")))
			case authStage == 2:
				decoded, _ := base64.StdEncoding.DecodeString(line)
				cap.authPassword = string(decoded)
				authStage = 0
				fmt.Fprintf(conn, "235 authenticated\r\n")
			case strings.HasPrefix(line, "EHLO") || strings.HasPrefix(line, "HELO"):
				fmt.Fprintf(conn, "250-fake\r\n250-AUTH LOGIN\r\n250 8BITMIME\r\n")
			case strings.HasPrefix(line, "AUTH LOGIN"):
				authStage = 1
				fmt.Fprintf(conn, "334 %s\r\n", base64.StdEncoding.EncodeToString([]byte("Username:")))
			case strings.HasPrefix(line, "MAIL FROM:"):
				cap.mailFrom = line
				fmt.Fprintf(conn, "250 ok\r\n")
			case strings.HasPrefix(line, "RCPT TO:"):
				cap.rcptTo = append(cap.rcptTo, line)
				fmt.Fprintf(conn, "250 ok\r\n")
			case line == "DATA":
				inData = true
				fmt.Fprintf(conn, "354 go ahead\r\n")
			case line == "QUIT":
				fmt.Fprintf(conn, "221 bye\r\n")
				captured <- cap
				return
			default:
				fmt.Fprintf(conn, "250 ok\r\n")
			}
		}
		captured <- cap
	}()
	return port, captured
}

// A read receipt must authenticate with the account's separate SMTP
// credentials, exactly like a normal send — not with the IMAP login
// (upstream #19). The crafted subject must not inject headers either.
func TestSendReadReceipt_UsesSeparateSMTPCredentials(t *testing.T) {
	port, captured := fakeReceiptSMTPServer(t)

	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	if _, err := db.Exec(
		`INSERT INTO accounts (id, name, email, imap_host, smtp_host, smtp_port, smtp_security, username, smtp_username, auth_type)
		 VALUES ('acc-1', 'Me', 'me@example.com', 'imap.example.com', '127.0.0.1', ?, 'none', 'imap-user', 'smtp-user', 'password')`,
		port,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO folders (id, account_id, name, path, folder_type) VALUES ('inbox-1', 'acc-1', 'INBOX', 'INBOX', 'inbox')`,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO messages (id, account_id, folder_id, uid, message_id, subject, from_name, from_email, to_list, cc_list, bcc_list, read_receipt_to)
		 VALUES ('msg-1', 'acc-1', 'inbox-1', 1, 'orig-1@example.com', ?, 'Sender', 'sender@example.com', '[]', '[]', '[]', 'Sender <sender@example.com>')`,
		"Hello\r\nBcc: evil@example.com",
	); err != nil {
		t.Fatal(err)
	}

	credStore, err := credentials.NewStore(db.DB, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := credStore.SetPassword("acc-1", "imap-password"); err != nil {
		t.Fatal(err)
	}
	if err := credStore.SetSMTPPassword("acc-1", "smtp-password"); err != nil {
		t.Fatal(err)
	}

	accountStore := account.NewStore(db)
	app := &App{
		ctx:          context.Background(),
		accountStore: accountStore,
		messageStore: message.NewStore(db),
		credStore:    credStore,
	}
	app.composeOps = composeOps{
		accountStore: accountStore,
		credStore:    credStore,
	}

	if err := app.SendReadReceipt("acc-1", "msg-1"); err != nil {
		t.Fatalf("SendReadReceipt: %v", err)
	}

	cap := <-captured
	if cap.authUsername != "smtp-user" || cap.authPassword != "smtp-password" {
		t.Errorf("receipt authenticated as %q / %q, want the separate SMTP credentials smtp-user / smtp-password",
			cap.authUsername, cap.authPassword)
	}
	if len(cap.rcptTo) != 1 || !strings.Contains(cap.rcptTo[0], "sender@example.com") {
		t.Errorf("RCPT TO = %v, want exactly one recipient sender@example.com", cap.rcptTo)
	}
	for _, line := range strings.Split(cap.data, "\r\n") {
		if strings.HasPrefix(line, "Bcc:") {
			t.Errorf("injected Bcc header in receipt data:\n%s", cap.data)
		}
	}
}
