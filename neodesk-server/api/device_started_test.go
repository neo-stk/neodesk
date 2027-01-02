package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	eventsModule "github.com/neo-stk/neodesk/neodesk-server/events"
)

// A signed heartbeat that says the computer started a minute ago puts
// peer_started on the bus with that time, once per start: the restart
// notices take it as the device being back, also after a restart too fast
// for the signal server to see it offline (#769). A plain heartbeat
// proves nothing and announces nothing, nor does a computer that has been
// running for longer than a restart notice waits.
func TestTheSealedHeartbeatAnnouncesAFreshStart(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, _ := newConnectionModeFixture(t)
	bus := eventsModule.NewBus()
	srv.SetEventBus(bus)
	sub := bus.SubscribeBuffered(eventsModule.EventPeerStarted, 16)
	defer bus.Unsubscribe(sub)
	starts := func() []eventsModule.Event {
		var got []eventsModule.Event
		for {
			select {
			case ev := <-sub.Ch:
				got = append(got, ev)
			case <-time.After(100 * time.Millisecond):
				return got
			}
		}
	}
	identity := func(uptime int64) map[string]any {
		body := desktopIdentity(deviceID, deviceUUID, "normal")
		body["uptime_seconds"] = uptime
		return body
	}

	// Plain: nothing
	raw, _ := json.Marshal(identity(60))
	req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(raw))
	req.RemoteAddr = "198.51.100.10:1234"
	srv.handleClientHeartbeat(httptest.NewRecorder(), req)
	if got := starts(); len(got) != 0 {
		t.Fatalf("a plain heartbeat announced a start: %+v", got)
	}

	before := time.Now()
	postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, priv, 1, identity(60), responsePub))
	got := starts()
	if len(got) != 1 || got[0].Data["id"] != deviceID {
		t.Fatalf("events after the first signed heartbeat: %+v", got)
	}
	at, err := time.Parse(time.RFC3339Nano, got[0].Data["started_at"])
	if err != nil || at.Before(before.Add(-61*time.Second)) || at.After(time.Now().Add(-59*time.Second)) {
		t.Fatalf("started_at %q (%v), want about a minute ago", got[0].Data["started_at"], err)
	}

	// The next heartbeat of the same start: nothing new
	postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, priv, 2, identity(62), responsePub))
	if got := starts(); len(got) != 0 {
		t.Fatalf("the same start was announced again: %+v", got)
	}
	// A new start
	postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, priv, 3, identity(5), responsePub))
	if got := starts(); len(got) != 1 {
		t.Fatalf("a new start: %+v", got)
	}
	// Running for two hours: no fresh start
	srv.deviceStarts = deviceStarts{}
	postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, priv, 4, identity(7200), responsePub))
	if got := starts(); len(got) != 0 {
		t.Fatalf("an old start was announced: %+v", got)
	}
}
