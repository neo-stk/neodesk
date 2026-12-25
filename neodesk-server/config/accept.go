package config

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"strings"
	"time"
)

const (
	acceptRetryFirst = 5 * time.Millisecond
	acceptRetryMost  = time.Second
	// acceptLogEvery is how often a listener that keeps failing says so.
	acceptLogEvery = time.Minute
)

// ServeConns gives every connection of ln to serve until ln is closed or
// ctx ends. After a failed accept (no file descriptor is left) it waits, a
// little longer each time up to a second, and logs the error under name now
// and then.
func ServeConns(ctx context.Context, ln net.Listener, name string, serve func(net.Conn)) {
	var pause time.Duration
	var logged time.Time
	for {
		conn, err := ln.Accept()
		if err == nil {
			pause = 0
			serve(conn)
			continue
		}
		if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
			return
		}
		// A connection that ended before it was accepted is no problem here
		if !errors.Is(err, io.EOF) && !strings.Contains(err.Error(), "connection reset") && time.Since(logged) >= acceptLogEvery {
			logged = time.Now()
			log.Printf("%s accept error: %v", name, err)
		}
		pause = min(max(2*pause, acceptRetryFirst), acceptRetryMost)
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
