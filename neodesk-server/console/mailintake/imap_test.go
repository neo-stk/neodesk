package mailintake

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
)

func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// imapServer is an IMAP server in memory with the account support/secret
// and an empty INBOX. implicit serves TLS from the first byte; without it
// the server offers STARTTLS.
func imapServer(t *testing.T, implicit bool) (*imapmemserver.User, *Mailbox) {
	t.Helper()
	mem := imapmemserver.New()
	user := imapmemserver.NewUser("support", "secret")
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	mem.AddUser(user)
	config := &tls.Config{Certificates: []tls.Certificate{selfSigned(t)}}
	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:      imap.CapSet{imap.CapIMAP4rev1: {}},
		TLSConfig: config,
		Logger:    log.New(io.Discard, "", 0),
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	security := SecurityStartTLS
	if implicit {
		ln = tls.NewListener(ln, config)
		security = SecurityTLS
	}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	n, _ := strconv.Atoi(port)
	return user, &Mailbox{Host: "127.0.0.1", Port: n, Security: security, Username: "support", Folder: "INBOX"}
}

func appendMail(t *testing.T, user *imapmemserver.User, raw string) {
	t.Helper()
	if _, err := user.Append("INBOX", bytes.NewReader(crlf(raw)), &imap.AppendOptions{}); err != nil {
		t.Fatal(err)
	}
}

// The IMAP session against a real IMAP server: it signs in over TLS and
// over STARTTLS, lists what is new by UID, fetches a mail byte for byte
// without marking it read, and marks it read when asked.
func TestIMAPSessionReadsAMailbox(t *testing.T) {
	for name, implicit := range map[string]bool{"tls": true, "starttls": false} {
		t.Run(name, func(t *testing.T) {
			user, m := imapServer(t, implicit)
			dial := DialIMAP(&integrations.Guard{AllowLoopback: true})
			ctx := context.Background()
			first := "From: anna@example.org\nSubject: One\nMessage-ID: <one@example.org>\n\nFirst mail.\n"
			appendMail(t, user, first)
			appendMail(t, user, "From: ben@example.org\nSubject: Two\n\nSecond mail.\n")

			sess, err := dial(ctx, m, "secret")
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close()
			folder, err := sess.Open("INBOX")
			if err != nil {
				t.Fatal(err)
			}
			if folder.UIDValidity == 0 || folder.UIDNext != 3 || folder.Messages != 2 {
				t.Fatalf("folder %+v", folder)
			}
			listed, err := sess.List(0, 10)
			if err != nil || len(listed) != 2 || listed[0].UID != 1 || listed[1].UID != 2 || listed[0].Size != int64(len(crlf(first))) {
				t.Fatalf("listed %+v, %v", listed, err)
			}
			raw, err := sess.Fetch(1)
			if err != nil || !bytes.Equal(raw, crlf(first)) {
				t.Fatalf("fetched %q, %v", raw, err)
			}
			// nothing above the newest: "3:*" must not give mail 2 again
			if after, err := sess.List(2, 10); err != nil || len(after) != 0 {
				t.Errorf("after the newest: %+v, %v", after, err)
			}
			if limited, _ := sess.List(0, 1); len(limited) != 1 || limited[0].UID != 1 {
				t.Errorf("limited to one: %+v", limited)
			}
			if _, err := sess.Fetch(9); !errors.Is(err, errGone) {
				t.Errorf("a UID that is not there: %v", err)
			}
			if err := sess.Seen([]uint32{1}); err != nil {
				t.Fatal(err)
			}
			if _, err := sess.Open("No such folder"); err == nil {
				t.Error("a folder that is not there opened")
			}
		})
	}
}

func TestIMAPRefusals(t *testing.T) {
	_, m := imapServer(t, true)
	ctx := context.Background()
	open := DialIMAP(&integrations.Guard{AllowLoopback: true})
	var refused *LoginError
	if _, err := open(ctx, m, "wrong"); !errors.As(err, &refused) {
		t.Errorf("a wrong password: %v", err)
	}
	// the certificate is checked unless the mailbox says not to
	strict := *m
	strict.TLSVerify = true
	if _, err := open(ctx, &strict, "secret"); err == nil {
		t.Error("a certificate nobody signed was accepted")
	}
	// the console's guard refuses loopback, before anything is sent
	if _, err := DialIMAP(nil)(ctx, m, "secret"); !integrations.IsBlocked(err) {
		t.Errorf("loopback through the default guard: %v", err)
	}
}
