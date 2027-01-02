package hub_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/relaynode/hub"
	"github.com/neo-stk/neodesk/neodesk-server/relaynode/internal/fakestore"
	"github.com/neo-stk/neodesk/neodesk-server/relaynode/wire"
)

// wakingNode enrolls a node at site-1 whose hello names the features.
func wakingNode(t *testing.T, h *hub.Hub, st *fakestore.Store, pin, token string, features ...string) (*wire.Conn, string) {
	t.Helper()
	st.AddToken(token, "site-1")
	c := rawNode(t, h, pin)
	f := hello(t, c, wire.Hello{Token: token, Version: "test", Features: features})
	var w wire.Welcome
	if f.Type != wire.TypeWelcome || f.Decode(&w) != nil || w.NodeID == "" {
		t.Fatalf("got %s %s, want welcome", f.Type, f.Body)
	}
	waitFor(t, func() bool { return h.Online(w.NodeID) })
	return c, w.NodeID
}

// nextWake reads the node's frames until a wake, skipping pings.
func nextWake(t *testing.T, c *wire.Conn, timeout time.Duration) (wire.Wake, bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		f, err := c.Read(time.Until(deadline))
		if err != nil {
			return wire.Wake{}, false
		}
		if f.Type != wire.TypeWake {
			continue
		}
		var m wire.Wake
		if err := f.Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m, true
	}
	return wire.Wake{}, false
}

func TestWakeAsksTheNodeAndTakesItsAnswer(t *testing.T) {
	st := fakestore.New()
	h, pin := startHub(t, st, nil)
	c, node := wakingNode(t, h, st, pin, "tok-wake", wire.FeatureWake)
	if !h.Features(node, wire.FeatureWake) {
		t.Fatal("the hub does not know the node's feature")
	}

	answer := func(ok bool, why string) error {
		done := make(chan error, 1)
		go func() { done <- h.Wake(context.Background(), node, "site-1", "AA:BB:CC:DD:EE:0F", "DEV1") }()
		m, got := nextWake(t, c, 3*time.Second)
		if !got {
			t.Fatal("no wake frame reached the node")
		}
		if m.SiteID != "site-1" || m.MAC != "AA:BB:CC:DD:EE:0F" || m.Device != "DEV1" {
			t.Errorf("wake frame %+v", m)
		}
		if err := c.Write(wire.Ack{ID: m.ID, OK: ok, Err: why}, time.Second); err != nil {
			t.Fatal(err)
		}
		return <-done
	}
	if err := answer(true, ""); err != nil {
		t.Errorf("the node said yes: %v", err)
	}
	if err := answer(false, wire.WakeRefusedSite); !errors.Is(err, hub.ErrWakeRefused) || err.Error() != hub.ErrWakeRefused.Error()+": "+wire.WakeRefusedSite {
		t.Errorf("the node said wrong_site: %v", err)
	}
}

// A node of a release before wake-on-LAN names no feature in its hello and
// ignores frames it does not know: the hub tells the caller at once and
// sends it nothing.
func TestWakeToAnOlderNodeSaysSoAndSendsNothing(t *testing.T) {
	st := fakestore.New()
	h, pin := startHub(t, st, nil)
	c, node := wakingNode(t, h, st, pin, "tok-old")
	if h.Features(node, wire.FeatureWake) {
		t.Fatal("a node without features has the wake feature")
	}
	start := time.Now()
	err := h.Wake(context.Background(), node, "site-1", "AA:BB:CC:DD:EE:0F", "DEV1")
	if !errors.Is(err, hub.ErrNoWake) {
		t.Fatalf("got %v, want ErrNoWake", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("the answer took %s: it waited for the node", took)
	}
	if m, got := nextWake(t, c, 300*time.Millisecond); got {
		t.Errorf("the old node was sent %+v", m)
	}
}

func TestWakeIsOnlyForTheNodesOwnSite(t *testing.T) {
	st := fakestore.New()
	h, pin := startHub(t, st, nil)
	c, node := wakingNode(t, h, st, pin, "tok-site", wire.FeatureWake)
	for _, site := range []string{"site-2", ""} {
		if err := h.Wake(context.Background(), node, site, "AA:BB:CC:DD:EE:0F", "DEV1"); !errors.Is(err, hub.ErrOtherSite) {
			t.Errorf("site %q: got %v, want ErrOtherSite", site, err)
		}
	}
	if m, got := nextWake(t, c, 300*time.Millisecond); got {
		t.Errorf("the node was sent %+v", m)
	}
}

func TestWakeToAnOfflineOrSilentNode(t *testing.T) {
	st := fakestore.New()
	h, pin := startHub(t, st, nil)
	if err := h.Wake(context.Background(), "no-such-node", "site-1", "AA:BB:CC:DD:EE:0F", ""); !errors.Is(err, hub.ErrOffline) {
		t.Errorf("unknown node: %v, want ErrOffline", err)
	}
	_, node := wakingNode(t, h, st, pin, "tok-silent", wire.FeatureWake)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := h.Wake(ctx, node, "site-1", "AA:BB:CC:DD:EE:0F", ""); !errors.Is(err, hub.ErrUnavailable) {
		t.Errorf("silent node: %v, want ErrUnavailable", err)
	}
}
