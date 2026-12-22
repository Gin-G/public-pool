// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package mail

import (
	"bufio"
	"context"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func TestValidate(t *testing.T) {
	ok := SMTP{Host: "smtp.example.org", Port: 587, From: "Pool <pool@example.org>"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	catcher := SMTP{Host: "mailpit.pp-dev-mail.svc.cluster.local", Port: 1025, From: "pool@example.org", TLS: TLSNone}
	if err := catcher.Validate(); err != nil {
		t.Fatalf("in-cluster mail catcher: %v", err)
	}
	for name, s := range map[string]SMTP{
		"no host":              {Port: 587, From: "pool@example.org"},
		"bad port":             {Host: "h", Port: 0, From: "pool@example.org"},
		"bad from":             {Host: "h", Port: 587, From: "not an address"},
		"bad tls":              {Host: "h", Port: 587, From: "pool@example.org", TLS: "sometimes"},
		"password without TLS": {Host: "h", Port: 25, From: "pool@example.org", TLS: TLSNone, Username: "u", Password: "p"},
		// ADR-0027 §3: plain SMTP never leaves the cluster.
		"plain to outside":    {Host: "smtp.example.org", Port: 25, From: "pool@example.org", TLS: TLSNone},
		"plain to look-alike": {Host: "mail.svc.example.org", Port: 25, From: "pool@example.org", TLS: TLSNone},
	} {
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestComposeRefusesHeaderInjection(t *testing.T) {
	s := &SMTP{Host: "127.0.0.1", Port: 1, TLS: TLSNone, From: "pool@example.org"}
	ctx := context.Background()
	if err := s.Send(ctx, Message{To: "a@example.org\r\nBcc: evil@example.org", Subject: "x"}); err == nil {
		t.Error("recipient with a header injection accepted")
	}
	if err := s.Send(ctx, Message{To: "a@example.org", Subject: "x\r\nBcc: evil@example.org"}); err == nil {
		t.Error("subject with a header injection accepted")
	}
	from, _ := mail.ParseAddress("Pool <pool@example.org>")
	to, _ := mail.ParseAddress("jane@uni.example")
	msg, err := compose(from, to, "You're invited — Ünïcode", "line one\nline two")
	if err != nil {
		t.Fatal(err)
	}
	head, body, _ := strings.Cut(string(msg), "\r\n\r\n")
	if !strings.Contains(head, "Subject: =?utf-8?q?") || !strings.Contains(head, "To: <jane@uni.example>") || !strings.Contains(body, "line one\r\nline two") {
		t.Fatalf("message:\n%s", msg)
	}
}

// A tiny SMTP server (no TLS), enough to check what the client sends.
func TestSendPlain(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		w := func(s string) { c.Write([]byte(s + "\r\n")) }
		w("220 test")
		var data strings.Builder
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					w("250 ok")
					continue
				}
				data.WriteString(line)
				continue
			}
			switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
			case strings.HasPrefix(cmd, "EHLO"):
				w("250 test")
			case cmd == "DATA":
				inData = true
				w("354 go")
			case cmd == "QUIT":
				w("221 bye")
				got <- data.String()
				return
			default:
				w("250 ok")
			}
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	s := &SMTP{Host: "127.0.0.1", Port: port, TLS: TLSNone, From: "Pool <pool@example.org>", Timeout: 5 * time.Second}
	if err := s.Send(context.Background(), Message{To: "jane@uni.example", Subject: "Hello", Body: "Sign in at https://pool.example.org/my"}); err != nil {
		t.Fatal(err)
	}
	msg := <-got
	if !strings.Contains(msg, "Subject: Hello") || !strings.Contains(msg, "https://pool.example.org/my") {
		t.Fatalf("server got:\n%s", msg)
	}
	// STARTTLS mode refuses a server that doesn't offer it.
	s.TLS = TLSStartTLS
	go func() {
		c, err := ln.Accept()
		if err == nil {
			c.Write([]byte("220 test\r\n"))
			bufio.NewReader(c).ReadString('\n')
			c.Write([]byte("250 test\r\n"))
			time.Sleep(time.Second)
			c.Close()
		}
	}()
	if err := s.Send(context.Background(), Message{To: "jane@uni.example", Subject: "x", Body: "x"}); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("no STARTTLS: %v", err)
	}
}
