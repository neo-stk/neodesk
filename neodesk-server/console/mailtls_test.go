package console

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
)

// The console hands SMTP_REQUIRE_TLS on to its mails: with it the mail
// server's password stays off a connection without TLS.
func TestTheConsolesMailNeedsTLSToSignIn(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var signIns atomic.Int32
	go func() { // a mail server that offers no STARTTLS
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_, _ = fmt.Fprint(conn, "220 mail.example ESMTP\r\n")
				for lines := bufio.NewScanner(conn); lines.Scan(); {
					answer := "250 OK"
					switch command, _, _ := strings.Cut(strings.ToUpper(lines.Text()), " "); command {
					case "EHLO":
						answer = "250-mail.example\r\n250 AUTH PLAIN"
					case "STARTTLS":
						answer = "502 not here"
					case "AUTH":
						signIns.Add(1)
						answer = "235 signed in"
					}
					_, _ = fmt.Fprint(conn, answer+"\r\n")
				}
			}()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	for require, want := range map[bool]int32{true: 0, false: 1} {
		signIns.Store(0)
		w := goOnly(t, setup{
			env:       map[string]string{"SMTP_HOST": "127.0.0.1", "SMTP_PORT": port, "SMTP_USER": "u", "SMTP_PASS": "p"},
			configure: func(cfg *config.Config) { cfg.SMTPRequireTLS = require },
		})
		res, err := w.s.deps.Mail.TestConnection(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got := signIns.Load(); got != want {
			t.Errorf("TLS required %v: %d sign-ins, want %d (%+v)", require, got, want, res)
		}
	}
}
