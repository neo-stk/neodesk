package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// isolatedMac is a computer isolated through its approved background service.
type isolatedMac struct {
	*responseDevice
	service *rootService
	seq     uint64
	report  map[string]any
}

func newIsolatedMac(t *testing.T) *isolatedMac {
	t.Helper()
	d := newResponseDevice(t, CapRootChannel, CapResponseIsolate, CapResponseLockScreen)
	m := &isolatedMac{responseDevice: d, service: newRootService(t, d.srv, d.id, d.priv), seq: 1}
	m.service.approved(func(raw json.RawMessage) map[string]any {
		return openSealedHeartbeat(t, d.srv, postHeartbeat(t, d.srv, d.id, d.uuid, raw), d.rpriv)
	}, d.rpub)
	m.report = map[string]any{"v": 1, "revision": 0, "outcome": "done", "isolated": false}
	m.ask(t)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate, By: "admin"}); err != nil {
		t.Fatal(err)
	}
	m.ask(t)
	m.report = map[string]any{"v": 1, "revision": 1, "outcome": "done", "isolated": true, "confirmed": true}
	if isolationIn(m.ask(t)) == nil {
		t.Fatal("the service was not told of the isolation")
	}
	return m
}

// answerOf is what a request of the service gets, sealed or not.
func (m *isolatedMac) answerOf(t *testing.T) map[string]any {
	t.Helper()
	m.seq++
	return postHeartbeat(t, m.srv, m.id, m.uuid, m.service.seal(m.seq, map[string]any{"response_report": m.report}, m.rpub))
}

// ask is a request of the service with its opened answer.
func (m *isolatedMac) ask(t *testing.T) map[string]any {
	t.Helper()
	return openSealedHeartbeat(t, m.srv, m.answerOf(t), m.rpriv)
}

func isolationIn(answer map[string]any) any {
	state, _ := answer["response_state"].(map[string]any)
	return state["isolation"]
}

// The service of an isolated computer hears of the isolation with every
// answer, whatever the app of the signed-in person says or doesn't.
func TestTheServiceGetsTheStateWhateverTheAppLists(t *testing.T) {
	m := newIsolatedMac(t)
	app := func(payload map[string]any) map[string]any {
		payload["id"] = m.id
		m.responseDevice.seq++
		return openSealedHeartbeat(t, m.srv, postHeartbeat(t, m.srv, m.id, m.uuid,
			sealClientHeartbeat(t, m.srv, m.id, m.priv, m.responseDevice.seq, payload, m.rpub)), m.rpriv)
	}
	for name, payload := range map[string]map[string]any{
		"without the capability": {"product_sku": "neodesk-companion", "capabilities": []string{CapRootChannel}},
		"of an older version":    {"product_sku": "neodesk-companion", "version": "1.0.0", "capabilities": []string{"telemetry"}},
		"without any list":       {"product_sku": "neodesk-companion"},
		"of a paused app":        {"paused": true},
		"with a report of its own": {"product_sku": "neodesk-companion", "capabilities": []string{"telemetry"},
			"response_report": map[string]any{"v": 1, "revision": 1, "outcome": "done", "isolated": false, "released_by": "local_admin"}},
	} {
		if got := app(payload); got["response_state"] != nil {
			t.Errorf("a heartbeat %s got root's state: %v", name, got)
		}
		if isolationIn(m.ask(t)) == nil {
			t.Errorf("after a heartbeat %s the service was not told of the isolation", name)
		}
		if view := m.srv.responseCapabilities(m.id); view["isolate"] != true {
			t.Errorf("after a heartbeat %s the console shows %v", name, view)
		}
	}
	// One without a signature
	postHeartbeat(t, m.srv, m.id, m.uuid, nil)
	if isolationIn(m.ask(t)) == nil {
		t.Error("after a plain heartbeat the service was not told of the isolation")
	}

	// The release waits for the service's word, too, and the app learns that
	// there is something for the service
	release, err := m.srv.IssueResponse(ResponseRequest{DeviceID: m.id, Kind: db.ResponseRelease, By: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if got := action(t, m.srv, release.ActionID); !db.ResponseOpen(got.Status) {
		t.Fatalf("the release ended before the service took it: %+v", got)
	}
	if got := app(map[string]any{"product_sku": "neodesk-companion", "capabilities": []string{"telemetry"}}); got["root_check"] != true {
		t.Fatalf("the app heard of no work for the service: %v", got)
	}
	if st, _ := m.ask(t)["response_state"].(map[string]any); st == nil || st["isolation"] != nil || st["revision"] != float64(2) {
		t.Fatalf("the release as the service got it: %v", st)
	}
	m.report = map[string]any{"v": 1, "revision": 2, "outcome": "done", "isolated": false}
	m.ask(t)
	if got := action(t, m.srv, release.ActionID); got.Status != db.ResponseDone || got.Code != "" {
		t.Fatalf("the release %+v", got)
	}
	// It can be isolated again without the app's word
	if _, err := m.srv.IssueResponse(ResponseRequest{DeviceID: m.id, Kind: db.ResponseIsolate, By: "admin"}); err != nil {
		t.Fatalf("isolating again: %v", err)
	}
	// A service that no longer reports a state can't
	m.report = nil
	m.ask(t)
	var missing *ResponseCapabilityError
	if _, err := m.srv.IssueResponse(ResponseRequest{DeviceID: m.id, Kind: db.ResponseLockScreen}); !errors.As(err, &missing) {
		t.Fatalf("an action nobody on the computer takes: %v", err)
	}
}

// What the computer's own keys and ID go through leaves the service with the
// state, or without an answer that counts.
func TestTheServiceKeepsTheStateThroughNewKeysAndIDs(t *testing.T) {
	t.Run("a new key that waits", func(t *testing.T) {
		m := newIsolatedMac(t)
		other := newRootService(t, m.srv, m.id, m.priv)
		m.srv.storeDeviceKeyRequest(&EnrollmentRequest{DeviceID: m.id, UUID: m.uuid, PublicKey: other.text()}, "198.51.100.7")
		if m.srv.loadDeviceKeyRequest(m.id) == nil {
			t.Fatal("no key waits")
		}
		if isolationIn(m.ask(t)) == nil {
			t.Fatal("the service was not told of the isolation")
		}
	})
	t.Run("a new ID", func(t *testing.T) {
		m := newIsolatedMac(t)
		if err := m.srv.db.ChangePeerID(m.id, "renamed-2", "test"); err != nil {
			t.Fatal(err)
		}
		// Until root has the new ID, too, its request is answered in clear
		if got := m.answerOf(t); got["neodesk_envelope"] != nil {
			t.Fatalf("a request under the old ID: %v", got)
		}
		m.id, m.service.id = "renamed-2", "renamed-2"
		if isolationIn(m.ask(t)) == nil {
			t.Fatal("the service was not told of the isolation")
		}
	})
	t.Run("a computer that has not registered its key yet", func(t *testing.T) {
		m := newIsolatedMac(t)
		peer, err := m.srv.db.GetPeer(m.id)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.srv.storeNdMgmtPublicKey(m.id, base64.StdEncoding.EncodeToString(peer.PK)); err != nil {
			t.Fatal(err)
		}
		m.srv.db = withoutRegisteredKey{m.srv.db}
		if isolationIn(m.ask(t)) == nil {
			t.Fatal("the service was not told of the isolation")
		}
	})
	t.Run("a computer added again", func(t *testing.T) {
		m := newIsolatedMac(t)
		peer, err := m.srv.db.GetPeer(m.id)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.srv.db.HardDeletePeer(m.id); err != nil {
			t.Fatal(err)
		}
		if got := m.answerOf(t); got["neodesk_envelope"] != nil {
			t.Fatalf("a deleted computer's service: %v", got)
		}
		if err := m.srv.db.UpsertPeer(&db.Peer{ID: m.id, UUID: m.uuid, PK: peer.PK}); err != nil {
			t.Fatal(err)
		}
		if got := m.ask(t); got["service_key"] != serviceKeyWaiting || got["response_state"] != nil {
			t.Fatalf("before a new approval: %v", got)
		}
		if err := m.service.decide("approve", m.service.fingerprint()); err != nil {
			t.Fatal(err)
		}
		if isolationIn(m.ask(t)) == nil {
			t.Fatal("the service was not told of the isolation it reports")
		}
	})
}

// withoutRegisteredKey is a database whose devices never registered with the
// ID server.
type withoutRegisteredKey struct{ db.Database }

func (d withoutRegisteredKey) GetPeer(id string) (*db.Peer, error) {
	peer, err := d.Database.GetPeer(id)
	if peer != nil {
		peer.PK = nil
	}
	return peer, err
}

// An approval that was taken back ends the channel: the service hears that,
// and nothing about the state.
func TestTheStateGoesWithTheApproval(t *testing.T) {
	m := newIsolatedMac(t)
	if err := m.service.decide("withdraw", m.service.fingerprint()); err != nil {
		t.Fatal(err)
	}
	if got := m.ask(t); got["service_key"] != serviceKeyRefused || got["response_state"] != nil || got["commands"] != nil {
		t.Fatalf("after the approval was taken back: %v", got)
	}
	if err := m.service.decide("approve", m.service.fingerprint()); err != nil {
		t.Fatal(err)
	}
	if isolationIn(m.ask(t)) == nil {
		t.Fatal("approved again, the service was not told of the isolation")
	}
}

// A state that can't be built fails the service's answer.
func TestAServicesAnswerWithoutAStateFails(t *testing.T) {
	m := newIsolatedMac(t)
	whole := m.srv.db
	m.srv.db = failingStates{whole}
	if got := m.answerOf(t); got["neodesk_envelope"] != nil || got["error"] != "response_state_unavailable" {
		t.Fatalf("with an unreadable state: %v", got)
	}
	m.srv.db = whole
	// Nor without the device's key, as when its row can't be read
	if state, err := m.srv.serviceResponseState(m.id, nil); err == nil || state != nil {
		t.Fatalf("without a key: %v, %v", state, err)
	}
}

// failingServiceKeyReads is a database whose reads of the service-key record
// fail. The device-key row, the sequence counters and everything else work.
type failingServiceKeyReads struct {
	db.Database
	on bool
}

func (f *failingServiceKeyReads) GetConfig(key string) (string, error) {
	if f.on && strings.HasPrefix(key, "device_service_key_") {
		return "", errors.New("config read on fire")
	}
	return f.Database.GetConfig(key)
}

// A database fault reading the service-key record must not erase the
// approval: the request is refused and, once the fault clears, the service is
// still approved and gets the isolation.
func TestAReadFaultDoesNotDropTheApproval(t *testing.T) {
	m := newIsolatedMac(t)
	faulty := &failingServiceKeyReads{Database: m.srv.db, on: true}
	m.srv.db = faulty

	// The approved service's own request, and a different key arriving
	// meanwhile, are both refused while the fault lasts, and nothing is stored
	if got := m.answerOf(t); got["error"] != "root_channel_rejected" {
		t.Fatalf("the approved service's request during the fault: %v", got)
	}
	other := newRootService(t, m.srv, m.id, m.priv)
	if got := postHeartbeat(t, m.srv, m.id, m.uuid, other.seal(1, nil, m.rpub)); got["error"] != "root_channel_rejected" {
		t.Fatalf("another key's request during the fault: %v", got)
	}

	// The fault clears: the service is still approved and gets the isolation,
	// and no stray request took its place
	faulty.on = false
	if view := m.srv.serviceKeyView(m.id); view == nil || view["approved"] == nil || view["request"] != nil {
		t.Fatalf("after the fault the console shows %v", view)
	}
	if isolationIn(m.ask(t)) == nil {
		t.Fatal("after the fault the service was not told of the isolation")
	}
}

// Isolation and the lock on a device with a background service follow the
// service's own word, not the app's list. An app that lists them while no
// approved, reporting service stands behind them cannot have them issued:
// nobody would carry them out.
func TestARootServiceGovernsIsolateAndLock(t *testing.T) {
	d := newResponseDevice(t, CapRootChannel, CapResponseIsolate, CapResponseLockScreen)
	var missing *ResponseCapabilityError
	refused := func(when string) {
		t.Helper()
		if caps := d.srv.responseCapabilities(d.id); caps["isolate"] != false || caps["lock_screen"] != false {
			t.Fatalf("%s: the console shows %v", when, caps)
		}
		for _, kind := range []string{db.ResponseIsolate, db.ResponseLockScreen} {
			if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: kind, By: "admin"}); !errors.As(err, &missing) {
				t.Fatalf("%s: issuing %s: %v", when, kind, err)
			}
		}
	}
	// The app lists both (a Mac Companion reports its service's), but no
	// service stands behind them yet
	refused("no service")
	service := newRootService(t, d.srv, d.id, d.priv)
	postHeartbeat(t, d.srv, d.id, d.uuid, service.seal(1, nil, d.rpub))
	refused("a service that waits for approval")
	if err := service.decide("approve", service.fingerprint()); err != nil {
		t.Fatal(err)
	}
	refused("approved but before a report")

	// Once the service reports a state, both are the device's to do
	postHeartbeat(t, d.srv, d.id, d.uuid, service.seal(2, map[string]any{
		"response_report": map[string]any{"v": 1, "revision": 0, "outcome": "done", "isolated": false}}, d.rpub))
	if caps := d.srv.responseCapabilities(d.id); caps["isolate"] != true || caps["lock_screen"] != true {
		t.Fatalf("after a report the console shows %v", caps)
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate, By: "admin"}); err != nil {
		t.Fatalf("issuing isolate after a report: %v", err)
	}
}

// A managed Linux desktop whose service can't isolate (so it never reports
// state) still locks its own signed-in session: the lock is offered from the
// device's own capability and its command reaches the app's channel, while
// isolation stays the service's and is refused (neo-stk/neodesk#1475). A Mac's
// app does not lock on its own: see TestARootServiceGovernsIsolateAndLock.
func TestALinuxDesktopLocksWithoutAServiceReport(t *testing.T) {
	d := newResponseDevice(t, CapRootChannel, CapResponseIsolate, CapResponseLockScreen)
	// The server knows this computer as Linux.
	peer, err := d.srv.db.GetPeer(d.id)
	if err != nil || peer == nil {
		t.Fatalf("peer: %v", err)
	}
	peer.OS = "Linux"
	if err := d.srv.db.UpsertPeer(peer); err != nil {
		t.Fatal(err)
	}

	// A service that is approved but never reports a state (it cannot isolate).
	service := newRootService(t, d.srv, d.id, d.priv)
	postHeartbeat(t, d.srv, d.id, d.uuid, service.seal(1, nil, d.rpub))
	if err := service.decide("approve", service.fingerprint()); err != nil {
		t.Fatal(err)
	}
	if d.srv.serviceTakesState(d.id) {
		t.Fatal("the service was set up to report no state")
	}

	// The console offers the lock but not isolation.
	if caps := d.srv.responseCapabilities(d.id); caps["lock_screen"] != true || caps["isolate"] != false {
		t.Fatalf("the console shows %v", caps)
	}
	var missing *ResponseCapabilityError
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate, By: "admin"}); !errors.As(err, &missing) {
		t.Fatalf("isolate should be refused without a service state: %v", err)
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen, By: "admin"}); err != nil {
		t.Fatalf("issuing the lock: %v", err)
	}

	// The lock reaches the app: the app's heartbeat is signed by the device's
	// pinned key, and the command comes back on it.
	queued, err := d.srv.db.PendingTelemetryCommandsAfter(d.id, 0, 10)
	if err != nil || len(queued) != 1 {
		t.Fatalf("queued %v (%v)", queued, err)
	}
	in := []queuedTelemetryCommand{{ID: queued[0].ID, Command: queued[0].Command, Args: json.RawMessage(queued[0].Args)}}
	if out := d.srv.responseCommands(d.id, in, peer.PK); len(out) != 1 {
		t.Fatalf("the lock did not reach the app's channel: %v", out)
	}
}

// A stale request of a service key replaced since does not flip the new key's
// state, and only a valid report sets it.
func TestServiceStateBindsToTheApprovedKey(t *testing.T) {
	m := newIsolatedMac(t)
	// The approved key reports no state (a malformed report counts as none):
	// a report the server can't read must not mark it as taking state
	m.report = map[string]any{"v": 2, "revision": 1}
	m.ask(t)
	if m.srv.serviceTakesState(m.id) {
		t.Fatal("a malformed report marked the service as taking state")
	}
	// A real report sets it again
	m.report = map[string]any{"v": 1, "revision": 1, "outcome": "done", "isolated": true, "confirmed": true}
	m.ask(t)
	if !m.srv.serviceTakesState(m.id) {
		t.Fatal("a valid report did not mark the service as taking state")
	}
	// A different key's word never writes onto the approved record
	if err := m.srv.noteServiceState(m.id, "AA==", false); err != nil {
		t.Fatal(err)
	}
	if !m.srv.serviceTakesState(m.id) {
		t.Fatal("another key's word cleared the approved service's state")
	}
}

// A flood of self-signed root-channel envelopes for a known id, with keys
// that are not the approved one, does not use up the approved service's budget:
// it spends a smaller one of its own.
func TestAFloodDoesNotStarveTheApprovedService(t *testing.T) {
	m := newIsolatedMac(t)
	_, stranger, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	flood := newRootService(t, m.srv, m.id, stranger) // its device_proof won't verify
	limited := false
	for i := uint64(1); i <= 45; i++ {
		if got := postHeartbeat(t, m.srv, m.id, m.uuid, flood.seal(i, nil, m.rpub)); got["error"] == "rate_limited" {
			limited = true
		}
	}
	if !limited {
		t.Fatal("the flood of self-signed envelopes was never rate limited")
	}
	// The approved service, from the same address, still gets its answer
	if got := m.ask(t); got["service_key"] != serviceKeyApproved || isolationIn(got) == nil {
		t.Fatalf("the approved service after the flood got %v", got)
	}
}

// deviceKeyLookup tells a read fault of the management key from a device that
// has none, so a blip never lets the approval be dropped.
func TestDeviceKeyLookupTellsAFaultFromNoKey(t *testing.T) {
	srv, id, _, _, _, _ := newConnectionModeFixture(t)
	// A peer key that is not Ed25519 sends the lookup to the management key
	if err := srv.db.UpsertPeer(&db.Peer{ID: id, PK: bytes.Repeat([]byte{1}, 16)}); err != nil {
		t.Fatal(err)
	}
	if key, ok := srv.deviceKeyLookup(id); key != "" || !ok {
		t.Fatalf("a device with no management key: %q %v, want \"\" true", key, ok)
	}
	srv.db = faultyMgmtRead{srv.db}
	if key, ok := srv.deviceKeyLookup(id); key != "" || ok {
		t.Fatalf("a read fault of the management key: %q %v, want \"\" false", key, ok)
	}
}

type faultyMgmtRead struct{ db.Database }

func (f faultyMgmtRead) GetConfig(key string) (string, error) {
	if strings.HasPrefix(key, ndMgmtPublicKeyConfigPref) {
		return "", errors.New("management key read on fire")
	}
	return f.Database.GetConfig(key)
}

// A replayed approved root-channel envelope is rejected for its stale sequence
// before it can spend the approved service's own budget, so a captured request
// replayed in bulk can't 429 the real service.
func TestAReplayedApprovedEnvelopeKeepsTheServiceBudget(t *testing.T) {
	m := newIsolatedMac(t)
	seq := uint64(9000)
	raw := m.service.seal(seq, map[string]any{"response_report": m.report}, m.rpub)
	if got := openSealedHeartbeat(t, m.srv, postHeartbeat(t, m.srv, m.id, m.uuid, raw), m.rpriv); got["service_key"] != serviceKeyApproved {
		t.Fatalf("the first request: %v", got)
	}
	if got := postHeartbeat(t, m.srv, m.id, m.uuid, raw); got["error"] != "root_channel_rejected" {
		t.Fatalf("a replay should be rejected: %v", got)
	}
	for i := 0; i < 45; i++ {
		postHeartbeat(t, m.srv, m.id, m.uuid, raw)
	}
	// The real service, at a fresh sequence, still gets its answer
	fresh := m.service.seal(seq+1, map[string]any{"response_report": m.report}, m.rpub)
	resp := postHeartbeat(t, m.srv, m.id, m.uuid, fresh)
	if resp["error"] != nil {
		t.Fatalf("the service after the replays was refused: %v", resp)
	}
	if got := openSealedHeartbeat(t, m.srv, resp, m.rpriv); got["service_key"] != serviceKeyApproved || isolationIn(got) == nil {
		t.Fatalf("the service after the replays: %v", got)
	}
}
