// Package mail sends plain-text email over SMTP.
//
// In development docker compose runs Mailpit, a fake mail server with a web
// inbox at http://localhost:8025, so nothing reaches a real address. In
// production SMTP_ADDR points at a real provider (Resend, Brevo, Amazon SES
// and others all accept SMTP).
package mail

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"mime"
	"mime/quotedprintable"
	"net/smtp"
	"strings"
	"time"
)

// Mailer sends one message. Tests swap in a fake that records messages.
type Mailer interface {
	Send(ctx context.Context, to, subject, body string) error
}

// SMTP sends through an SMTP server. Username empty means no login, which
// is what Mailpit expects. With a login, net/smtp switches the connection to
// TLS (STARTTLS) first and refuses to send the password otherwise.
type SMTP struct {
	Addr     string // host:port, e.g. mailpit:1025 or smtp-relay.brevo.com:587
	Username string
	Password string
	From     string // e.g. The Initiative Portal <no-reply@example.com>
}

func (m SMTP) Send(ctx context.Context, to, subject, body string) error {
	msg, err := build(m.From, to, subject, body)
	if err != nil {
		return err
	}
	var auth smtp.Auth
	if m.Username != "" {
		host, _, _ := strings.Cut(m.Addr, ":")
		auth = smtp.PlainAuth("", m.Username, m.Password, host)
	}

	// net/smtp has no context support, so run it aside and stop waiting
	// when the request is cancelled.
	done := make(chan error, 1)
	go func() { done <- smtp.SendMail(m.Addr, auth, address(m.From), []string{to}, msg) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Log prints messages instead of sending them. The server uses it when
// SMTP_ADDR is not set, so a developer without Mailpit still sees the code.
type Log struct{}

func (Log) Send(_ context.Context, to, subject, body string) error {
	log.Printf("MAIL (not sent, SMTP_ADDR not set)\nTo: %s\nSubject: %s\n\n%s", to, subject, body)
	return nil
}

// address pulls the bare address out of "Name <addr>".
func address(from string) string {
	if i, j := strings.LastIndex(from, "<"), strings.LastIndex(from, ">"); i >= 0 && j > i {
		return from[i+1 : j]
	}
	return from
}

// build writes the message in the format mail servers expect. Thai text in
// the subject is encoded with RFC 2047 and the body with quoted-printable,
// so it arrives intact through servers that only pass 7-bit ASCII.
func build(from, to, subject, body string) ([]byte, error) {
	if strings.ContainsAny(to+subject, "\r\n") {
		return nil, fmt.Errorf("line breaks are not allowed in To or Subject") // header injection
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "From: %s\r\n", mime.QEncoding.Encode("utf-8", from))
	fmt.Fprintf(&b, "To: %s\r\n", to)
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", subject))
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
	qp := quotedprintable.NewWriter(&b)
	if _, err := qp.Write([]byte(strings.ReplaceAll(body, "\n", "\r\n"))); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
