// Package smtp provides SMTP client functionality
package smtp

import (
	"bytes"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode"

	"github.com/absonsnet/daak/internal/message"
)

// MDNDisposition represents the disposition type for an MDN
type MDNDisposition string

const (
	// MDNDisplayed indicates the message was displayed to the user
	MDNDisplayed MDNDisposition = "displayed"
	// MDNDeleted indicates the message was deleted without being displayed
	MDNDeleted MDNDisposition = "deleted"
)

// parseSingleAddress parses value as exactly one mailbox. The
// Disposition-Notification-To header is sender-controlled, so anything
// that is not a single well-formed address — a list, a group, or text
// carrying CR/LF header-injection payloads — is rejected rather than
// copied into the receipt.
func parseSingleAddress(value string) (*mail.Address, error) {
	if strings.ContainsAny(value, "\r\n") {
		return nil, fmt.Errorf("address contains line breaks")
	}
	addr, err := mail.ParseAddress(strings.TrimSpace(value))
	if err != nil {
		return nil, err
	}
	if addr.Address == "" || !strings.Contains(addr.Address, "@") {
		return nil, fmt.Errorf("address %q is not a mailbox", value)
	}
	return addr, nil
}

// MDNRecipient returns the single envelope recipient for a read
// receipt: the validated bare address from the original message's
// Disposition-Notification-To header. Callers must use this (not the
// raw header) as the SMTP recipient so a crafted header cannot add
// extra recipients.
func MDNRecipient(readReceiptTo string) (string, error) {
	addr, err := parseSingleAddress(readReceiptTo)
	if err != nil {
		return "", fmt.Errorf("invalid read-receipt address: %w", err)
	}
	return addr.Address, nil
}

// sanitiseHeaderText flattens untrusted text for use in a header value
// or a single body line: control characters (including CR/LF) become
// spaces, so the text can never start a new header or body line.
func sanitiseHeaderText(s string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(cleaned), " ")
}

// sanitiseMessageID validates an untrusted Message-ID for the
// Original-Message-ID field. It returns the id in angle brackets, or
// "" when the value is not a single well-formed msg-id (the field is
// optional in RFC 3798, so a malformed id is omitted, never emitted
// raw where it could inject extra disposition fields).
func sanitiseMessageID(id string) string {
	id = strings.TrimSpace(id)
	id = strings.TrimPrefix(id, "<")
	id = strings.TrimSuffix(id, ">")
	if id == "" || len(id) > 998 {
		return ""
	}
	// dot-atom text plus "@": the characters a msg-id may carry.
	const allowed = "!#$%&'*+-/=?^_`{|}~@."
	for _, r := range id {
		if r > 127 || !(unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(allowed, r)) {
			return ""
		}
	}
	return "<" + id + ">"
}

// BuildMDN creates an RFC 3798 compliant Message Disposition Notification
// Parameters:
//   - originalMsg: The original message that requested the receipt
//   - fromName: The name of the sender (current user)
//   - fromEmail: The email of the sender (current user)
//   - disposition: The disposition type (displayed, deleted, etc.)
//
// The original message is sender-controlled: its
// Disposition-Notification-To, Subject and Message-ID are validated,
// encoded or dropped here, never copied raw into the receipt headers,
// so a crafted message cannot inject headers or extra recipients into
// the receipt the user sends.
//
// Returns the complete MDN message as bytes ready to be sent via SMTP
func BuildMDN(originalMsg *message.Message, fromName, fromEmail string, disposition MDNDisposition) ([]byte, error) {
	if originalMsg == nil {
		return nil, fmt.Errorf("original message is required")
	}
	if originalMsg.ReadReceiptTo == "" {
		return nil, fmt.Errorf("original message has no read receipt request")
	}
	if fromEmail == "" {
		return nil, fmt.Errorf("from email is required")
	}
	if disposition != MDNDisplayed && disposition != MDNDeleted {
		return nil, fmt.Errorf("unsupported MDN disposition %q", disposition)
	}

	// The receipt goes to exactly the one validated address that
	// requested it, re-serialised so any display name is quoted or
	// RFC 2047-encoded.
	recipient, err := parseSingleAddress(originalMsg.ReadReceiptTo)
	if err != nil {
		return nil, fmt.Errorf("invalid read-receipt address: %w", err)
	}
	from, err := parseSingleAddress(fromEmail)
	if err != nil {
		return nil, fmt.Errorf("invalid from address: %w", err)
	}
	if fromName == "" {
		fromName = from.Name
	}
	fromEmail = from.Address

	subject := sanitiseHeaderText(originalMsg.Subject)

	// Generate a unique message ID
	msgID := fmt.Sprintf("<%d.%s@%s>", time.Now().UnixNano(), "mdn", domainFromEmail(fromEmail))

	// Generate boundary for multipart message
	boundary := fmt.Sprintf("=_mdn_%d", time.Now().UnixNano())

	var buf bytes.Buffer

	// Write headers. writeHeader strips any CR/LF as a second line of
	// defence behind the validation and encoding above.
	writeHeader(&buf, "From", formatAddress(fromName, fromEmail))
	writeHeader(&buf, "To", recipient.String())
	writeHeader(&buf, "Subject", encodeSubject("Read: "+subject))
	writeHeader(&buf, "Date", time.Now().Format(time.RFC1123Z))
	writeHeader(&buf, "Message-ID", msgID)
	writeHeader(&buf, "MIME-Version", "1.0")
	writeHeader(&buf, "Content-Type", fmt.Sprintf("multipart/report; report-type=disposition-notification; boundary=\"%s\"", boundary))
	buf.WriteString("\r\n")

	// Write human-readable part
	buf.WriteString(fmt.Sprintf("--%s\r\n", boundary))
	buf.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	buf.WriteString("\r\n")
	buf.WriteString("Your message\r\n\r\n")
	buf.WriteString(fmt.Sprintf("  To: %s\r\n", fromEmail))
	buf.WriteString(fmt.Sprintf("  Subject: %s\r\n", subject))
	buf.WriteString(fmt.Sprintf("  Sent: %s\r\n", originalMsg.Date.Format(time.RFC1123Z)))
	buf.WriteString("\r\n")
	buf.WriteString(fmt.Sprintf("was %s on %s.\r\n", disposition, time.Now().Format(time.RFC1123Z)))
	buf.WriteString("\r\n")

	// Write machine-readable disposition notification part
	buf.WriteString(fmt.Sprintf("--%s\r\n", boundary))
	buf.WriteString("Content-Type: message/disposition-notification\r\n")
	buf.WriteString("\r\n")
	writeHeader(&buf, "Reporting-UA", "Daak/1.0")
	if originalID := sanitiseMessageID(originalMsg.MessageID); originalID != "" {
		writeHeader(&buf, "Original-Message-ID", originalID)
	}
	writeHeader(&buf, "Final-Recipient", "rfc822; "+fromEmail)
	writeHeader(&buf, "Original-Recipient", "rfc822; "+recipient.Address)
	writeHeader(&buf, "Disposition", fmt.Sprintf("manual-action/MDN-sent-manually; %s", disposition))
	buf.WriteString("\r\n")

	// Close multipart
	buf.WriteString(fmt.Sprintf("--%s--\r\n", boundary))

	return buf.Bytes(), nil
}

// domainFromEmail extracts the domain part from an email address.
// It accepts plain addresses ("user@example.com") as well as formatted ones
// ("Name <user@example.com>") and falls back to "localhost.localdomain" when
// no usable domain is found, so the result is always safe to use in a
// Message-ID right-hand side.
func domainFromEmail(email string) string {
	addr := strings.TrimSpace(email)
	if parsed, err := mail.ParseAddress(addr); err == nil {
		addr = parsed.Address
	}
	if i := strings.LastIndex(addr, "@"); i >= 0 {
		domain := strings.Trim(strings.TrimSpace(addr[i+1:]), "<>")
		if domain != "" && !strings.ContainsAny(domain, " \t<>@") {
			return strings.ToLower(domain)
		}
	}
	return "localhost.localdomain"
}

// formatAddress formats a name and email into a proper address string.
// Delegates to Address.String() so MDN headers get the same RFC 5322
// quoting + RFC 2047 encoding as the send path (#398).
func formatAddress(name, email string) string {
	return Address{Name: name, Address: email}.String()
}
