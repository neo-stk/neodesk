package main

import (
	"context"
	"net"
	"regexp"
	"testing"
	"time"
)

// silentNames has every lookup of a name go to a name server that never
// answers.
func silentNames(t *testing.T) {
	t.Helper()
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { silent.Close() })
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return net.Dial("udp", silent.LocalAddr().String())
	}}
}

// TestTheServerListensWhereNoNameIsLookedUp: the server asks for the time and
// for its public address beside its start, so devices get in at once also when
// the network doesn't answer yet, as after a power cut.
func TestTheServerListensWhereNoNameIsLookedUp(t *testing.T) {
	t.Setenv("NEODESK_TEST_NAMES", "silent")
	log, _ := runUntilConsole(t, t.TempDir())
	at := func(line string) time.Time {
		m := regexp.MustCompile(`(?m)^(\S+Z) ` + regexp.QuoteMeta(line)).FindStringSubmatch(log)
		if m == nil {
			t.Fatalf("no line %q in the log:\n%s", line, log)
		}
		when, err := time.Parse(time.RFC3339, m[1])
		if err != nil {
			t.Fatal(err)
		}
		return when
	}
	if took := at("[signal] TCP listening on").Sub(at("[timesync] NTP servers")); took > 5*time.Second {
		t.Errorf("devices get in %v after the server asked for the time", took)
	}
}
