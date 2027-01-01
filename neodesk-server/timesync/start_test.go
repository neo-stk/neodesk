package timesync

import (
	"context"
	"log"
	"net"
	"os"
	"testing"
	"time"
)

// TestMain has every lookup of a name in this package go to a name server
// that never answers.
func TestMain(m *testing.M) {
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return net.Dial("udp", silent.LocalAddr().String())
	}}
	os.Exit(m.Run())
}

// TestACheckEndsWhenNoNameIsLookedUp: the check lasts as long as the limit of
// one query, however many servers are asked, the lookup of their names
// included.
func TestACheckEndsWhenNoNameIsLookedUp(t *testing.T) {
	svc := NewService(nil, Config{Servers: []string{"one.example", "two.example", "three.example"}, QueryTimeout: 300 * time.Millisecond})
	began := time.Now()
	st := svc.CheckNow()
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("the check took %v", took)
	}
	if st.Synced || st.LastError == "" {
		t.Errorf("no server answered, and the check says %+v", st)
	}
}

// TestTheClockBeforeTheFirstAnswer: until a server has answered, the clock
// counts as synced only when the operating system says so and may be trusted,
// billing that wants a synced clock waits otherwise, and Stop doesn't wait
// for the check.
func TestTheClockBeforeTheFirstAnswer(t *testing.T) {
	kept := osClockSyncedReader
	defer func() { osClockSyncedReader = kept }()
	for _, c := range []struct{ trusted, os, want bool }{{true, true, true}, {true, false, false}, {false, true, false}} {
		asked := make(chan struct{})
		osClockSyncedReader = func() *bool { defer close(asked); return &c.os }
		svc := NewService(nil, Config{Servers: []string{"one.example"}, QueryTimeout: time.Minute, TrustOSNTP: c.trusted, RequireSync: true})
		svc.Start(context.Background())
		if c.trusted {
			<-asked
		}
		for end := time.Now().Add(5 * time.Second); svc.IsSynced() != c.want && time.Now().Before(end); {
			time.Sleep(time.Millisecond)
		}
		if svc.IsSynced() != c.want || svc.AllowsBilling() != c.want {
			t.Errorf("trusted %v, the system's clock synced %v: synced %v, billing %v, want %v", c.trusted, c.os, svc.IsSynced(), svc.AllowsBilling(), c.want)
		}
		began := time.Now()
		svc.Stop()
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("Stop waited %v for the check", took)
		}
		if svc.IsSynced() != c.want {
			t.Errorf("the check that Stop ended changed the state to %v", svc.IsSynced())
		}
	}
}
