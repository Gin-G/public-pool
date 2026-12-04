// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package mail sends the hub's few emails (invitations) over SMTP.
//
// Plain text only. Messages never carry secrets: an invitation email says
// where to sign in; signing in is what proves who you are (ADR-0014).
//
// Boundary: engine package; must never import product/... (ADR-0001).
package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/Gin-G/public-pool-src/engine/incluster"
)

// Message is one plain-text email to one recipient.
type Message struct {
	To      string
	Subject string
	Body    string
}

// Sender sends messages. The console uses it; tests use a fake.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// TLS modes.
const (
	TLSStartTLS = "starttls" // connect in plain text, require STARTTLS (port 587)
	TLSImplicit = "tls"      // TLS from the first byte (port 465)
	TLSNone     = "none"     // no TLS: development mail catchers only
)

// SMTP is a Sender for one SMTP server.
type SMTP struct {
	Host     string
	Port     int
	TLS      string // TLSStartTLS (default), TLSImplicit, TLSNone
	Username string // empty: no authentication
	Password string
	From     string // "Name <address>" or "address"
	// TLSConfig, if set, is used for the server connection (custom CAs).
	TLSConfig *tls.Config
	Timeout   time.Duration // default 15s
}

// Validate checks the configuration (at hub start).
func (s *SMTP) Validate() error {
	if s.Host == "" || s.Port <= 0 || s.Port > 65535 {
		return errors.New("email: smtp host and port are required")
	}
	switch s.TLS {
	case "", TLSStartTLS, TLSImplicit:
	case TLSNone:
		if s.Username != "" {
			return errors.New("email: refusing to send SMTP credentials without TLS (tls: none)")
		}
		// Plain SMTP never leaves the cluster (ADR-0027 §3): only an
		// in-cluster mail catcher, for development.
		if !incluster.Host(s.Host) {
			return fmt.Errorf("email: tls: none is only for an in-cluster mail server (<service>.<namespace>.svc), not %q", s.Host)
		}
	default:
		return fmt.Errorf("email: smtp tls must be starttls, tls, or none (got %q)", s.TLS)
	}
	if _, err := mail.ParseAddress(s.From); err != nil {
		return fmt.Errorf("email: from address %q: %w", s.From, err)
	}
	return nil
}

// Send delivers m, or returns why not.
func (s *SMTP) Send(ctx context.Context, m Message) error {
	from, err := mail.ParseAddress(s.From)
	if err != nil {
		return fmt.Errorf("from address: %w", err)
	}
	to, err := mail.ParseAddress(m.To)
	if err != nil {
		return fmt.Errorf("recipient %q: %w", m.To, err)
	}
	if strings.ContainsAny(m.Subject, "\r\n") {
		return errors.New("subject must be one line")
	}
	msg, err := compose(from, to, m.Subject, m.Body)
	if err != nil {
		return err
	}

	timeout := s.Timeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	addr := net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	tlsConf := s.tlsConfig()
	var conn net.Conn
	d := &net.Dialer{}
	if s.TLS == TLSImplicit {
		conn, err = (&tls.Dialer{NetDialer: d, Config: tlsConf}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("connect to %s: %w", addr, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("smtp greeting: %w", err)
	}
	defer c.Close()
	if s.TLS == "" || s.TLS == TLSStartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the SMTP server doesn't offer STARTTLS (set tls: tls for port 465)")
		}
		if err := c.StartTLS(tlsConf); err != nil {
			return fmt.Errorf("starttls: %w", err)
		}
	}
	if s.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, s.Host)); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}
	if err := c.Mail(from.Address); err != nil {
		return fmt.Errorf("MAIL FROM: %w", err)
	}
	if err := c.Rcpt(to.Address); err != nil {
		return fmt.Errorf("RCPT TO: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("DATA: %w", err)
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("message not accepted: %w", err)
	}
	return c.Quit()
}

func (s *SMTP) tlsConfig() *tls.Config {
	if s.TLSConfig != nil {
		c := s.TLSConfig.Clone()
		if c.ServerName == "" {
			c.ServerName = s.Host
		}
		return c
	}
	return &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}
}

// compose builds an RFC 5322 message with a quoted-printable UTF-8 body.
func compose(from, to *mail.Address, subject, body string) ([]byte, error) {
	id := make([]byte, 12)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	domain := "public-pool.invalid"
	if at := strings.LastIndex(from.Address, "@"); at >= 0 {
		domain = from.Address[at+1:]
	}
	var b bytes.Buffer
	h := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	h("From", from.String())
	h("To", to.String())
	h("Subject", mime.QEncoding.Encode("utf-8", subject))
	h("Date", time.Now().UTC().Format(time.RFC1123Z))
	h("Message-ID", fmt.Sprintf("<%s@%s>", hex.EncodeToString(id), domain))
	h("MIME-Version", "1.0")
	h("Content-Type", `text/plain; charset="utf-8"`)
	h("Content-Transfer-Encoding", "quoted-printable")
	h("Auto-Submitted", "auto-generated")
	b.WriteString("\r\n")
	if err := writeQP(&b, body); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func writeQP(b *bytes.Buffer, body string) error {
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n")
	w := quotedprintable.NewWriter(b)
	if _, err := w.Write([]byte(body)); err != nil {
		return err
	}
	return w.Close()
}
