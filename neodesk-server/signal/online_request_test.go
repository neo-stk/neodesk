package signal

import (
	"fmt"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
	pb "github.com/neo-stk/neodesk/neodesk-server/proto"
	"github.com/neo-stk/neodesk/neodesk-server/ratelimit"
)

// configReadCounter counts the reads of server_config rows.
type configReadCounter struct {
	db.Database
	reads int
}

func (c *configReadCounter) GetConfig(key string) (string, error) {
	c.reads++
	return c.Database.GetConfig(key)
}

func (c *configReadCounter) ListConfigByPrefix(prefix string) ([]db.ServerConfig, error) {
	c.reads++
	return c.Database.ListConfigByPrefix(prefix)
}

// putOnlineRequester makes id a registered peer of srv, live at ip: the
// device whose client asks for its peer tab's states.
func putOnlineRequester(t *testing.T, srv *Server, database db.Database, id, ip string) {
	t.Helper()
	if err := database.UpsertPeer(&db.Peer{ID: id, Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	putOnlinePeer(srv, id, ip, 21200, peer.ConnUDP)
}

// onlineStates sends an OnlineRequest of ids as asker from from and returns
// the answer's states, nil when there is no answer.
func onlineStates(srv *Server, asker, from string, ids ...string) []byte {
	resp := srv.handleOnlineRequest(&pb.OnlineRequest{Id: asker, Peers: ids}, from)
	if resp == nil {
		return nil
	}
	return resp.GetOnlineResponse().GetStates()
}

func TestOnlineRequestReadsPendingQueueOnce(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeManaged)
	putOnlineRequester(t, srv, database, "ASKQUEUE1", "198.51.100.30")
	counter := &configReadCounter{Database: database}
	srv.db = counter
	ids := make([]string, 200)
	for i := range ids {
		ids[i] = fmt.Sprintf("ONLINE%04d", i)
		srv.peers.Put(&peer.Entry{ID: ids[i], LastReg: time.Now()})
	}
	if err := database.SetConfig("pending_device_ONLINE0007", `{"device_id":"ONLINE0007"}`); err != nil {
		t.Fatal(err)
	}

	states := onlineStates(srv, "ASKQUEUE1", "198.51.100.30:40000", ids...)

	// One read for the requester's own approval, one for the queue
	if counter.reads > 2 {
		t.Fatalf("one OnlineRequest of %d ids read server_config %d times", len(ids), counter.reads)
	}
	if states[0] != 0xFE || states[1] != 0xFF {
		t.Fatalf("states = %08b %08b, want the pending ONLINE0007 alone offline", states[0], states[1])
	}
}

// Ids past the cap are not looked up: they are answered offline, and the
// answer still has a bit for every asked id, as the client reads one for
// each.
func TestOnlineRequestLooksUpAtMostTheCap(t *testing.T) {
	if maxOnlineRequestPeers > 8192 {
		t.Fatalf("cap %d is above what a client's request on the NAT port can carry", maxOnlineRequestPeers)
	}
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	putOnlineRequester(t, srv, database, "ASKCAP1", "198.51.100.31")
	ids := make([]string, maxOnlineRequestPeers+100)
	for i := range ids {
		ids[i] = fmt.Sprintf("CAP%06d", i)
	}
	last, past := maxOnlineRequestPeers-1, maxOnlineRequestPeers
	srv.peers.Put(&peer.Entry{ID: ids[last], LastReg: time.Now()})
	srv.peers.Put(&peer.Entry{ID: ids[past], LastReg: time.Now()})

	states := onlineStates(srv, "ASKCAP1", "198.51.100.31:40000", ids...)
	if want := (len(ids) + 7) / 8; len(states) != want {
		t.Fatalf("answer for %d ids has %d bytes, want %d", len(ids), len(states), want)
	}
	bit := func(i int) bool { return states[i/8]&(1<<uint(7-i%8)) != 0 }
	if !bit(last) {
		t.Fatal("the last id within the cap is online but answered offline")
	}
	if bit(past) {
		t.Fatal("the first id past the cap was looked up")
	}
}

// Only a registered peer asking from its own address learns who is online;
// anyone else gets every peer offline, in an answer of the same shape.
func TestOnlineRequestAnswersOnlyRegisteredPeers(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	putOnlinePeer(srv, "TARGETON1", "203.0.113.40", 52000, peer.ConnUDP)
	putOnlineRequester(t, srv, database, "ASKREG1", "198.51.100.40")

	if got := onlineStates(srv, "ASKREG1", "198.51.100.40:40000", "TARGETON1", "NOSUCH01"); len(got) != 1 || got[0] != 0x80 {
		t.Fatalf("registered requester: states %v, want [0x80]", got)
	}
	for _, tc := range []struct{ name, asker, from string }{
		{"no id", "", "198.51.100.40:40000"},
		{"unknown id", "NOSUCHASK1", "198.51.100.40:40000"},
		{"registered id from another address", "ASKREG1", "198.51.100.99:40000"},
	} {
		if got := onlineStates(srv, tc.asker, tc.from, "TARGETON1", "NOSUCH01"); len(got) != 1 || got[0] != 0 {
			t.Errorf("%s: states %v, want [0]", tc.name, got)
		}
	}
}

// A banned, deleted or waiting device asks as nobody; in managed mode a
// live peer without an enrolled device row does too.
func TestOnlineRequestRefusesRequestersThatMayNotConnect(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    string
		prepare func(t *testing.T, database db.Database)
	}{
		{"banned", config.EnrollmentModeOpen, func(t *testing.T, database db.Database) {
			if err := database.BanPeer("ASKBAD1", "test"); err != nil {
				t.Fatal(err)
			}
		}},
		{"deleted", config.EnrollmentModeOpen, func(t *testing.T, database db.Database) {
			if err := database.DeletePeer("ASKBAD1"); err != nil {
				t.Fatal(err)
			}
		}},
		{"waiting for approval", config.EnrollmentModeManaged, func(t *testing.T, database db.Database) {
			if err := database.SetConfig("pending_device_ASKBAD1", `{"device_id":"ASKBAD1"}`); err != nil {
				t.Fatal(err)
			}
		}},
		{"not enrolled in managed mode", config.EnrollmentModeManaged, func(t *testing.T, database db.Database) {
			if err := database.HardDeletePeer("ASKBAD1"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, database := newTestSignalServer(t, tc.mode)
			putOnlinePeer(srv, "TARGETON2", "203.0.113.41", 52000, peer.ConnUDP)
			if err := database.UpsertPeer(&db.Peer{ID: "TARGETON2", Status: "ONLINE"}); err != nil {
				t.Fatal(err)
			}
			putOnlineRequester(t, srv, database, "ASKBAD1", "198.51.100.41")
			if got := onlineStates(srv, "ASKBAD1", "198.51.100.41:40000", "TARGETON2"); len(got) != 1 || got[0] != 0x80 {
				t.Fatalf("before: states %v, want [0x80]", got)
			}
			tc.prepare(t, database)
			if got := onlineStates(srv, "ASKBAD1", "198.51.100.41:40001", "TARGETON2"); len(got) != 1 || got[0] != 0 {
				t.Fatalf("states %v, want [0]", got)
			}
		})
	}
}

// An address over its limit gets no answer until its window ends; another
// address is not held up meanwhile.
func TestOnlineRequestLimitPerAddressKicksInAndRecovers(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	putOnlinePeer(srv, "TARGETON3", "203.0.113.42", 52000, peer.ConnUDP)
	putOnlineRequester(t, srv, database, "ASKLIM1", "198.51.100.42")
	putOnlineRequester(t, srv, database, "ASKLIM2", "198.51.100.43")
	const window = 300 * time.Millisecond
	srv.onlineLimiter = ratelimit.NewWindowCounter(3, window)

	for i := range 3 {
		if got := onlineStates(srv, "ASKLIM1", fmt.Sprintf("198.51.100.42:%d", 40000+i), "TARGETON3"); len(got) != 1 || got[0] != 0x80 {
			t.Fatalf("request %d within the limit: states %v, want [0x80]", i+1, got)
		}
	}
	if got := onlineStates(srv, "ASKLIM1", "198.51.100.42:40009", "TARGETON3"); got != nil {
		t.Fatalf("request over the limit answered: %v", got)
	}
	if got := onlineStates(srv, "ASKLIM2", "198.51.100.43:40000", "TARGETON3"); len(got) != 1 || got[0] != 0x80 {
		t.Fatalf("another address: states %v, want [0x80]", got)
	}
	time.Sleep(window + 50*time.Millisecond)
	if got := onlineStates(srv, "ASKLIM1", "198.51.100.42:40010", "TARGETON3"); len(got) != 1 || got[0] != 0x80 {
		t.Fatalf("after the window: states %v, want [0x80]", got)
	}
}

// The limit follows the signal rate limit: onlineRequestsPerLimit times
// its limit a minute, far above the ten a minute a client sends, and none
// when the signal rate limit is off.
func TestOnlineRequestLimitFollowsTheSignalRateLimit(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	limiter := ratelimit.NewIPLimiter(20, time.Minute, time.Minute)
	t.Cleanup(limiter.Stop)
	srv.SetRateLimiter(limiter)
	if got := srv.onlineLimiter.Limit(); got != 20*onlineRequestsPerLimit || got < 1000 {
		t.Fatalf("online limit %d, want %d", got, 20*onlineRequestsPerLimit)
	}
	off := ratelimit.NewIPLimiter(0, time.Minute, time.Minute)
	t.Cleanup(off.Stop)
	srv.SetRateLimiter(off)
	if srv.onlineLimiter != nil {
		t.Fatal("SIGNAL_RATE_LIMIT_PER_IP=0 left the online requests limited")
	}
}
