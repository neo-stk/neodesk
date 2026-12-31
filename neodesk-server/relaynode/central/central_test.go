package central

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/relaynode/wire"
)

func TestViaHasNode(t *testing.T) {
	for _, c := range []struct {
		via, node string
		want      bool
	}{
		{"node:n1", "n1", true},
		{"node:n1", "n2", false},
		{"node:n10", "n1", false},
		{"nodes:n1,n2", "n2", true},
		{"nodes:n1,n2", "n3", false},
		{"central", "n1", false},
		{"", "", false},
		{"node:", "", false},
	} {
		if got := viaHasNode(c.via, c.node); got != c.want {
			t.Errorf("viaHasNode(%q, %q) = %v, want %v", c.via, c.node, got, c.want)
		}
	}
}

// TestViaNodes: the nodes a session went through, for its live pair.
func TestViaNodes(t *testing.T) {
	for via, want := range map[string]string{
		"node:n1": "n1", "nodes:n1,n2": "n1,n2", "nodes:,n2,": "n2", "central": "", "": "", "node:": "",
	} {
		if got := strings.Join(viaNodes(via), ","); got != want {
			t.Errorf("viaNodes(%q) = %q, want %q", via, got, want)
		}
	}
}

// TestNodeSessionEndsReachTheHook: a node's end of a session reaches who
// listens, as the central relay's end does, and nobody once it is gone.
func TestNodeSessionEndsReachTheHook(t *testing.T) {
	g := &Glue{DB: noEnds{}}
	var got []string
	g.NodeSessionEnded("n1", "before", 0, 0)
	g.OnSessionEnded(func(uuid string) { got = append(got, uuid) })
	g.NodeSessionEnded("n1", "one", 0, 0)
	g.OnSessionEnded(nil)
	g.NodeSessionEnded("n1", "after", 0, 0)
	if strings.Join(got, ",") != "one" {
		t.Fatalf("the hook heard %v, want one", got)
	}
}

// TestASiteIsNotGoneWhenItsOrganizationCannotBeRead: a database error is
// passed on, so the node tries again; only a missing organization means the
// site is gone.
func TestASiteIsNotGoneWhenItsOrganizationCannotBeRead(t *testing.T) {
	away := errors.New("database away")
	if site, err := (&Glue{DB: orgAnswer{err: away}}).GetSite("s1"); site != nil || !errors.Is(err, away) {
		t.Fatalf("organization not readable: %+v %v, want the database's error", site, err)
	}
	if site, err := (&Glue{DB: orgAnswer{}}).GetSite("s1"); site != nil || err != nil {
		t.Fatalf("organization gone: %+v %v, want no site", site, err)
	}
}

type orgAnswer struct {
	db.Database
	err error
}

func (orgAnswer) GetSite(id string) (*db.Site, error) { return &db.Site{ID: id, OrgID: "o1"}, nil }

func (o orgAnswer) GetOrganization(string) (*db.Organization, error) { return nil, o.err }

// noEnds is a database whose only call here, the end of a session record,
// does nothing.
type noEnds struct{ db.Database }

func (noEnds) EndPeerConnectionSessionByRelay(string) error { return nil }

// TestNodeRefusalsReachTheHookOnce: the legs a node refused since its last
// stats reach who listens, by reason; the first stats of a node are where
// counting starts, and so is a count that went down; reasons outside the
// documented list, negative counts and implausible growth are not told.
func TestNodeRefusalsReachTheHookOnce(t *testing.T) {
	g := &Glue{DB: noEnds{}}
	var got []string
	g.OnLegsRefused(func(node, reason string, n int64) { got = append(got, fmt.Sprintf("%s %s %d", node, reason, n)) })
	stats := func(node string, refused map[string]int64) {
		g.NodeStats(node, wire.Stats{LegsRefused: refused})
	}
	stats("n1", map[string]int64{wire.LegRefusedNoTicket: 40}) // from before this process
	stats("n2", nil)
	stats("n1", map[string]int64{wire.LegRefusedNoTicket: 43})
	stats("n1", map[string]int64{wire.LegRefusedNoTicket: 43, wire.LegRefusedWrongKey: 2})
	stats("n2", map[string]int64{wire.LegRefusedRate: 5, "made_up": 9, wire.LegRefusedBadFrame: -3})
	stats("n1", map[string]int64{wire.LegRefusedNoTicket: 1}) // n1 went down: a new start
	stats("n1", map[string]int64{wire.LegRefusedNoTicket: 4}) // counted from there
	stats("n2", map[string]int64{wire.LegRefusedRate: 5 + maxLegRefusalsPerReport + 1})
	stats("n2", map[string]int64{wire.LegRefusedRate: 7 + maxLegRefusalsPerReport})
	want := "n1 no_ticket 3,n1 wrong_key 2,n2 rate_limited 5,n1 no_ticket 3,n2 rate_limited 1"
	if strings.Join(got, ",") != want {
		t.Fatalf("the hook heard %v, want %s", got, want)
	}
}

// TestNodeConnectionRefusalsAreChecked: a node's report of a refused
// client connection is its own word, so only a known reason, an address
// that is one and a plausible count reach who listens.
func TestNodeConnectionRefusalsAreChecked(t *testing.T) {
	g := &Glue{}
	g.NodeRefused("n1", "203.0.113.9", "unknown_session", 1) // nobody listens
	var got []string
	g.OnConnectionRefused(func(node, addr, reason string, n int64) {
		got = append(got, fmt.Sprintf("%s %s %s %d", node, addr, reason, n))
	})
	g.NodeRefused("n1", "203.0.113.9", "unknown_session", 3)
	g.NodeRefused("n1", "2001:DB8:0::1", "connection_limit", 1)
	g.NodeRefused("n1", "", "unknown_session", 12)
	g.NodeRefused("n1", "<b>evil</b>", "unknown_session", 1)
	g.NodeRefused("n1", "203.0.113.9", "made_up", 1)
	g.NodeRefused("n1", "203.0.113.9", "unknown_session", 0)
	g.NodeRefused("n1", "203.0.113.9", "unknown_session", maxLegRefusalsPerReport+1)
	want := "n1 203.0.113.9 unknown_session 3,n1 2001:db8::1 connection_limit 1,n1  unknown_session 12"
	if strings.Join(got, ",") != want {
		t.Fatalf("the hook heard %q, want %q", strings.Join(got, ","), want)
	}
}
