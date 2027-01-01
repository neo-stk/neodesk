package signal

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// TestTheRelayAddressBeforeThePublicOneIsKnown: while the server asks for its
// public address, devices get the relay server that is set, else the public
// address found last. Only a server that never found one holds a request for
// a relay back, for a moment, and nobody else's messages with it; then it
// gives the LAN address.
func TestTheRelayAddressBeforeThePublicOneIsKnown(t *testing.T) {
	for i, c := range []struct {
		name, set, kept string
		answers         bool // the search ends while the request waits
		wait            time.Duration
		want            string // "" for the LAN address
	}{
		{"the first start ever", "", "", true, time.Minute, "198.51.100.77"},
		{"the first start ever, without an answer", "", "", false, 50 * time.Millisecond, ""},
		{"a later start", "", "198.51.100.66", false, time.Minute, "198.51.100.66"},
		{"a relay server that is set", "relay.example:21117", "", false, time.Minute, "relay.example"},
	} {
		t.Run(c.name, func(t *testing.T) {
			found := make(chan string)
			srv := startTestSignalServer(t, 29340+10*i, func(s *Server) {
				s.cfg.RelayServers = c.set
				s.publicIPWait = c.wait
				s.askPublicIP = func(ctx context.Context) string {
					select {
					case ip := <-found:
						return ip
					case <-ctx.Done():
						return ""
					}
				}
				if c.kept != "" {
					if err := s.db.SetConfig(publicIPKey, c.kept); err != nil {
						t.Fatal(err)
					}
				}
			})
			keyed(t, srv, "CALLERPC1", "203.0.113.9", 40000)
			caller := udpAddr("203.0.113.9", 50000)
			request := &pb.PunchHoleRequest{Id: "OFFLINEPC1"}

			// A UDP request that waits doesn't hold up the loop it came from
			began := time.Now()
			srv.handleUDPMessage(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_PunchHoleRequest{PunchHoleRequest: request}}, caller)
			if took := time.Since(began); took > 20*time.Second {
				t.Errorf("the loop waited %v", took)
			}

			got := make(chan string)
			go func() {
				got <- srv.punchHoleRequestTCP(request, caller, peer.ConnTCP, nil).GetPunchHoleResponse().GetRelayServer()
			}()
			if c.answers {
				select {
				case relay := <-got:
					t.Fatalf("the request got %q before the address was known", relay)
				case <-time.After(100 * time.Millisecond):
				}
				found <- c.want
			}
			select {
			case relay := <-got:
				lan, _ := srv.lanIP.Load().(string)
				if want := c.want; want == "" && !strings.HasPrefix(relay, lan+":") || !strings.HasPrefix(relay, want) {
					t.Errorf("the relay is %q, want %q (LAN %s)", relay, want, lan)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the request waits for an address it doesn't need")
			}
		})
	}
}

// TestThePublicAddressIsKeptForTheNextStart: the address a search finds
// replaces the one found before, in the answers and in the database.
func TestThePublicAddressIsKeptForTheNextStart(t *testing.T) {
	srv := startTestSignalServer(t, 29390, func(s *Server) {
		s.askPublicIP = func(context.Context) string { return "198.51.100.77" }
		if err := s.db.SetConfig(publicIPKey, "198.51.100.66"); err != nil {
			t.Fatal(err)
		}
	})
	kept := ""
	for end := time.Now().Add(15 * time.Second); kept != "198.51.100.77" && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		kept, _ = srv.db.GetConfig(publicIPKey)
	}
	if kept != "198.51.100.77" || !strings.HasPrefix(srv.getRelayServer(), "198.51.100.77:") {
		t.Errorf("kept %q, the relay is %q", kept, srv.getRelayServer())
	}
}
