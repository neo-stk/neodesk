package onboard_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/onboard"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// consoles are two consoles on one database, each with its own memory, and a
// clock they share.
type consoles struct {
	t           *testing.T
	client      *goapi.Client
	gdb         db.Database
	at          time.Time
	here, there *onboard.Sessions
}

func twoConsoles(t *testing.T, sdb *store.DB) *consoles {
	gdb := storetest.GoServer(t, sdb)
	c := &consoles{t: t, gdb: gdb, at: time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC),
		client: goapi.New(api.New(config.DefaultConfig(), gdb, peer.NewMap(), nil, "test").InternalHandler())}
	c.here, c.there = c.console(), c.console()
	return c
}

func (c *consoles) console() *onboard.Sessions {
	return onboard.NewSessions(c.client, func() time.Time { return c.at })
}

// opened is a session the app opened on here, which there knows as opened.
func (c *consoles) opened() (token, id string) {
	c.t.Helper()
	token, sess, err := c.here.Redeem(context.Background(), onboard.Code{ID: "7777777777777777", Kind: onboard.KindSupport, CreatedBy: "ana", CreatedByID: 5,
		CreatedAt: c.at.Format(time.RFC3339), ExpiresAt: c.at.Add(time.Hour).Format(time.RFC3339)})
	if err != nil {
		c.t.Fatal(err)
	}
	if got, err := c.there.Get(context.Background(), sess.ID); err != nil || got.Status != onboard.StatusOpened {
		c.t.Fatalf("the other console: %+v %v", got, err)
	}
	return token, sess.ID
}

// allow reports the device on here and lets the supporter in.
func (c *consoles) allow(id string) {
	c.t.Helper()
	if _, err := c.here.SetDevice(context.Background(), id, onboard.Device{DeviceID: "923456789"}, true, true); err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.here.Consent(context.Background(), id, true, nil); err != nil {
		c.t.Fatal(err)
	}
}

func (c *consoles) note() string {
	c.t.Helper()
	note, err := c.gdb.GetConfig("quick_support_device_923456789")
	if err != nil {
		c.t.Fatal(err)
	}
	return note
}

// A session one console ended ends on the other with the next call it
// stores, and stays ended in the store, with the device the ending console
// had not heard of.
func TestASessionEndedOnAnotherConsoleStaysEnded(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		c := twoConsoles(t, sdb)
		token, id := c.opened()
		c.allow(id)
		if c.note() == "" {
			t.Fatal("the open session isn't noted on its device")
		}
		if _, err := c.there.End(ctx, id, onboard.EndedBySupporter); err != nil {
			t.Fatal(err)
		}
		c.at = c.at.Add(time.Minute)
		if _, err := c.here.ByToken(ctx, token); !errors.Is(err, onboard.ErrNotFound) {
			t.Fatalf("the app's call after the end: %v", err)
		}
		for name, s := range map[string]*onboard.Sessions{"here": c.here, "stored": c.console()} {
			got, err := s.Get(ctx, id)
			if err != nil || got.Status != onboard.StatusEnded || got.EndedBy != onboard.EndedBySupporter || got.DeviceID != "923456789" || !got.TemporaryDevice {
				t.Errorf("%s: %+v %v", name, got, err)
			}
		}
		if note := c.note(); note != "" {
			t.Errorf("the device keeps the note of the session: %s", note)
		}
	})
}

// Time counts from the app's calls on every console: a session goes on
// while the app calls the other one, and its device is due for removal on
// the console that sweeps.
func TestTheSweepKnowsTheOtherConsolesSessions(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		c := twoConsoles(t, sdb)
		token, id := c.opened()
		c.allow(id)
		for range 5 {
			c.at = c.at.Add(time.Minute)
			if _, err := c.here.ByToken(ctx, token); err != nil {
				t.Fatalf("the app's call: %v", err)
			}
			if due, err := c.there.Sweep(ctx); err != nil || len(due) != 0 {
				t.Fatalf("sweep: %+v %v", due, err)
			}
		}
		if _, err := c.here.End(ctx, id, onboard.EndedByCustomer); err != nil {
			t.Fatal(err)
		}
		c.at = c.at.Add(onboard.DeviceRemoveAfter)
		if due, err := c.there.Sweep(ctx); err != nil || len(due) != 1 || due[0].DeviceID != "923456789" || !due[0].Granted {
			t.Fatalf("due: %+v %v", due, err)
		}
	})
}

// A session that ends while the server takes its device in keeps the device,
// so it is removed, whichever console ended it.
func TestADeviceReportedAfterTheEndIsRemoved(t *testing.T) {
	for _, same := range []bool{true, false} {
		storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
			ctx := context.Background()
			c := twoConsoles(t, sdb)
			_, id := c.opened()
			ending := c.there
			if same {
				ending = c.here
			}
			if _, err := ending.End(ctx, id, onboard.EndedBySupporter); err != nil {
				t.Fatal(err)
			}
			got, err := c.here.SetDevice(ctx, id, onboard.Device{DeviceID: "923456789"}, true, true)
			if !errors.Is(err, onboard.ErrState) || got.Open() || got.DeviceID != "923456789" {
				t.Fatalf("device after the end: %+v %v", got, err)
			}
			if err := c.here.SaveAgain(ctx); err != nil {
				t.Fatal(err)
			}
			c.at = c.at.Add(onboard.DeviceRemoveAfter)
			if due, err := c.console().Sweep(ctx); err != nil || len(due) != 1 || due[0].DeviceID != "923456789" || due[0].EndedBy != onboard.EndedBySupporter {
				t.Fatalf("due: %+v %v", due, err)
			}
		})
	}
}
