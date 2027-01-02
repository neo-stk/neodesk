package mailintake

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
)

// Folder is what a mailbox folder says when it is opened.
type Folder struct {
	UIDValidity uint32
	// UIDNext is the UID the next mail gets.
	UIDNext  uint32
	Messages uint32
}

// Listed is a mail of the folder before it is fetched.
type Listed struct {
	UID  uint32
	Size int64
}

// Session is a signed-in connection to one mailbox. The poller talks to
// the mail server only through it; tests hand it a made-up one.
type Session interface {
	// Open opens the folder.
	Open(folder string) (Folder, error)
	// List gives the mails with a UID above after, lowest first, limit
	// at most.
	List(after uint32, limit int) ([]Listed, error)
	// Fetch gives a mail as it is, without marking it read.
	Fetch(uid uint32) ([]byte, error)
	// Seen marks mails as read.
	Seen(uids []uint32) error
	Close() error
}

// Dialer connects to a mailbox and signs in.
type Dialer func(ctx context.Context, m *Mailbox, password string) (Session, error)

// The timeouts of a connection: to connect, and for everything a poll
// does on it.
const (
	dialTimeout    = 20 * time.Second
	sessionTimeout = 5 * time.Minute
)

// DialIMAP is the Dialer of the real thing: IMAP over TLS, or with
// STARTTLS, through the integrations' address guard, signing in with the
// user name and the password. It never speaks IMAP without TLS, so the
// password is not sent in clear.
func DialIMAP(guard *integrations.Guard) Dialer {
	return func(ctx context.Context, m *Mailbox, password string) (Session, error) {
		if guard == nil {
			guard = integrations.DefaultGuard
		}
		if err := guard.CheckHost(m.Host); err != nil {
			return nil, err
		}
		address := net.JoinHostPort(m.Host, strconv.Itoa(m.Port))
		conn, err := guard.DialContext(ctx, "tcp", address, dialTimeout)
		if err != nil {
			return nil, err
		}
		_ = conn.SetDeadline(time.Now().Add(sessionTimeout))
		config := &tls.Config{ServerName: m.Host, InsecureSkipVerify: !m.TLSVerify, MinVersion: tls.VersionTLS12}
		options := &imapclient.Options{TLSConfig: config}
		var c *imapclient.Client
		if m.Security == SecurityStartTLS {
			if c, err = imapclient.NewStartTLS(conn, options); err != nil {
				_ = conn.Close()
				return nil, fmt.Errorf("STARTTLS: %w", err)
			}
		} else {
			secure := tls.Client(conn, config)
			if err := secure.HandshakeContext(ctx); err != nil {
				_ = conn.Close()
				return nil, fmt.Errorf("TLS: %w", err)
			}
			c = imapclient.New(secure, options)
		}
		if err := c.WaitGreeting(); err != nil {
			_ = c.Close()
			return nil, err
		}
		if err := c.Login(m.Username, password).Wait(); err != nil {
			_ = c.Close()
			return nil, &LoginError{Err: err}
		}
		return &imapSession{c: c}, nil
	}
}

// LoginError is a sign-in the mail server refused.
type LoginError struct{ Err error }

func (e *LoginError) Error() string { return "sign-in refused: " + e.Err.Error() }
func (e *LoginError) Unwrap() error { return e.Err }

type imapSession struct{ c *imapclient.Client }

func (s *imapSession) Open(folder string) (Folder, error) {
	data, err := s.c.Select(folder, nil).Wait()
	if err != nil {
		return Folder{}, err
	}
	return Folder{UIDValidity: data.UIDValidity, UIDNext: uint32(data.UIDNext), Messages: data.NumMessages}, nil
}

func (s *imapSession) List(after uint32, limit int) ([]Listed, error) {
	if after == ^uint32(0) {
		return nil, nil
	}
	var set imap.UIDSet
	// "n:*" always names the newest mail, also when its UID is below n
	set.AddRange(imap.UID(after+1), 0)
	msgs, err := s.c.Fetch(set, &imap.FetchOptions{UID: true, RFC822Size: true}).Collect()
	if err != nil {
		return nil, err
	}
	var out []Listed
	for _, m := range msgs {
		if uint32(m.UID) > after {
			out = append(out, Listed{UID: uint32(m.UID), Size: m.RFC822Size})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

var errGone = errors.New("the mail is gone from the folder")

func (s *imapSession) Fetch(uid uint32) ([]byte, error) {
	section := &imap.FetchItemBodySection{Peek: true}
	msgs, err := s.c.Fetch(imap.UIDSetNum(imap.UID(uid)), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{section}}).Collect()
	if err != nil {
		return nil, err
	}
	for _, m := range msgs {
		if uint32(m.UID) != uid {
			continue
		}
		if body := m.FindBodySection(section); body != nil {
			return body, nil
		}
		for _, b := range m.BodySection {
			return b.Bytes, nil
		}
	}
	return nil, errGone
}

func (s *imapSession) Seen(uids []uint32) error {
	if len(uids) == 0 {
		return nil
	}
	var set imap.UIDSet
	for _, uid := range uids {
		set.AddNum(imap.UID(uid))
	}
	return s.c.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagSeen}}, nil).Close()
}

func (s *imapSession) Close() error {
	_ = s.c.Logout().Wait()
	return s.c.Close()
}
