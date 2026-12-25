package config

import (
	"context"
	"errors"
	"log"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// brokenListener fails every accept until good; then it gives one
// connection and is closed.
type brokenListener struct {
	net.Listener
	good  time.Time
	tries int
	given bool
}

func (l *brokenListener) Accept() (net.Conn, error) {
	switch {
	case time.Now().Before(l.good):
		l.tries++
		return nil, errors.New("too many open files")
	case !l.given:
		l.given = true
		return &net.TCPConn{}, nil
	}
	return nil, net.ErrClosed
}

// A listener that can't accept for a while is tried about once a second and
// says so now and then; the next connection is served again.
func TestServeConnsPausesWhileAcceptFails(t *testing.T) {
	var logged strings.Builder
	before := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(before)
	synctest.Test(t, func(t *testing.T) {
		ln := &brokenListener{good: time.Now().Add(150 * time.Second)}
		served := 0
		ServeConns(context.Background(), ln, "[test]", func(net.Conn) { served++ })
		if ln.tries > 170 {
			t.Errorf("%d tries in 150 seconds", ln.tries)
		}
		if served != 1 {
			t.Errorf("%d connections served after the failures, want 1", served)
		}
	})
	if n := strings.Count(logged.String(), "\n"); n != 3 {
		t.Errorf("%d log lines in 150 seconds, want 3", n)
	}
}
