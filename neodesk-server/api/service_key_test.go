package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The person's app has the device's key. It can bring a key of its own for
// root's work, but gets none until somebody approved that key.
func TestRootsWorkWaitsForTheApprovalOfTheServicesKey(t *testing.T) {
	srv, id, uuid, key, pub, priv := newConnectionModeFixture(t)
	install := queueRootTestCommand(t, srv, id, "fleet.run", `{"run_id":2,"type":"install","script":"jq"}`)
	ask := func(raw json.RawMessage) map[string]any {
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, raw), priv)
	}
	results := map[string]any{"results": []map[string]any{{"id": install, "status": "ok", "result": map[string]any{}}}}
	beats := uint64(0)
	waits := func(when string) {
		t.Helper()
		if len(pendingCommands(t, srv.db, id)) != 1 {
			t.Fatalf("%s the task doesn't wait any more", when)
		}
		// Nor does the app get it, which would refuse it for good
		beats++
		app := openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, sealClientHeartbeat(t, srv, id, key, beats,
			map[string]any{"id": id, "product_sku": "neodesk-companion", "companion": true, "capabilities": []string{"telemetry"}}, pub)), priv)
		if len(commandIDs(app["telemetry_commands"])) != 0 {
			t.Fatalf("%s the app got %v", when, app)
		}
	}
	first, second := newRootService(t, srv, id, key), newRootService(t, srv, id, key)
	if got := ask(first.seal(10, results, pub)); got["service_key"] != serviceKeyWaiting || got["commands"] != nil {
		t.Fatalf("an unapproved key got %v", got)
	}
	waits("before the approval")

	// A newer request takes its place, and the console says so. Approving
	// what was shown before approves nothing
	ask(second.seal(11, nil, pub))
	request := srv.serviceKeyView(id)["request"].(map[string]any)
	if request["fingerprint"] != second.fingerprint() || request["changed"] != true || request["serial"] != "C02X" {
		t.Fatalf("the console shows %v", request)
	}
	if err := second.decide("approve", first.fingerprint()); !errors.Is(err, errServiceKeyChanged) {
		t.Fatalf("approving the replaced key: %v", err)
	}
	// Nor can the older request come back
	if got := postHeartbeat(t, srv, id, uuid, first.seal(9, nil, pub)); got["error"] != "root_channel_rejected" {
		t.Fatalf("an earlier request: %v", got)
	}

	if err := second.decide("approve", second.fingerprint()); err != nil {
		t.Fatal(err)
	}
	if got := ask(second.seal(12, nil, pub)); got["service_key"] != serviceKeyApproved || !commandIDs(got["commands"])[install] {
		t.Fatalf("the approved key got %v", got)
	}

	// Taken back it is off at once, stays off, and the task waits
	if err := second.decide("withdraw", second.fingerprint()); err != nil {
		t.Fatal(err)
	}
	for seq := uint64(13); seq < 15; seq++ {
		if got := ask(second.seal(seq, results, pub)); got["service_key"] != serviceKeyRefused || got["commands"] != nil {
			t.Fatalf("the key taken back got %v", got)
		}
	}
	waits("after it was taken back")
	// Until somebody allows that key again
	if err := second.decide("approve", second.fingerprint()); err != nil {
		t.Fatal(err)
	}
	if got := ask(second.seal(15, nil, pub)); got["service_key"] != serviceKeyApproved {
		t.Fatalf("approved again: %v", got)
	}
}

// Whoever has the device's key can ask with a key of their own beside the
// approved one. The console says that it would take that one's place.
func TestARequestBesideAnApprovedKeySaysSo(t *testing.T) {
	srv, id, uuid, key, pub, priv := newConnectionModeFixture(t)
	ask := func(raw json.RawMessage) map[string]any {
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, raw), priv)
	}
	listed := func() []any {
		rec := httptest.NewRecorder()
		srv.handleServiceKeys(rec, nil)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out["keys"].([]any)
	}
	service, other := newRootService(t, srv, id, key), newRootService(t, srv, id, key)
	ask(service.seal(1, nil, pub))
	if first := listed(); len(first) != 1 || first[0].(map[string]any)["replaces"] != false {
		t.Fatalf("the first key: %v", first)
	}
	if err := service.decide("approve", service.fingerprint()); err != nil {
		t.Fatal(err)
	}
	if got := ask(other.seal(2, nil, pub)); got["service_key"] != serviceKeyWaiting {
		t.Fatalf("the other key got %v", got)
	}
	view := srv.serviceKeyView(id)
	if request := view["request"].(map[string]any); request["replaces"] != true || view["approved"].(map[string]any)["fingerprint"] != service.fingerprint() {
		t.Fatalf("the device page: %v", view)
	}
	if second := listed(); len(second) != 1 || second[0].(map[string]any)["replaces"] != true {
		t.Fatalf("the list: %v", second)
	}
	// The approved one goes on until then, and not after it
	if got := ask(service.seal(3, nil, pub)); got["service_key"] != serviceKeyApproved {
		t.Fatalf("the approved key got %v", got)
	}
	if err := other.decide("approve", other.fingerprint()); err != nil {
		t.Fatal(err)
	}
	if got := ask(service.seal(4, nil, pub)); got["service_key"] == serviceKeyApproved {
		t.Fatal("two keys are approved")
	}
}

// Whoever knows only the ID can't ask for approval in the computer's name,
// and a service's key ends with the device's key that vouched for it.
func TestAServicesKeyBelongsToItsDevice(t *testing.T) {
	srv, id, uuid, key, pub, priv := newConnectionModeFixture(t)
	ask := func(raw json.RawMessage) map[string]any {
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, raw), priv)
	}
	_, stranger, _ := ed25519.GenerateKey(nil)
	if got := postHeartbeat(t, srv, id, uuid, newRootService(t, srv, id, stranger).seal(1, nil, pub)); got["error"] != "root_channel_rejected" {
		t.Fatalf("a stranger's request: %v", got)
	}
	if srv.serviceKeyView(id) != nil {
		t.Fatal("a stranger's request is shown")
	}

	service := newRootService(t, srv, id, key).approved(ask, pub)
	newID := "renamed-1"
	if err := srv.db.ChangePeerID(id, newID, "test"); err != nil {
		t.Fatal(err)
	}
	if srv.serviceKeyView(id) != nil || srv.serviceKeyView(newID)["approved"] == nil {
		t.Fatal("the key didn't move with the ID")
	}
	if err := srv.replaceDeviceKey(newID, base64.StdEncoding.EncodeToString(stranger.Public().(ed25519.PublicKey))); err != nil {
		t.Fatal(err)
	}
	if view := srv.serviceKeyView(newID); view != nil {
		t.Fatalf("another computer took the ID and its service's key: %v", view)
	}
	service.id = newID
	if err := service.decide("approve", service.fingerprint()); !errors.Is(err, errNoServiceKey) {
		t.Fatalf("approving it then: %v", err)
	}
	if err := srv.storeServiceKey(newID, serviceKeyRecord{Request: &serviceKey{Key: service.text()}}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.HardDeletePeer(newID); err != nil {
		t.Fatal(err)
	}
	if srv.serviceKeyView(newID) != nil {
		t.Fatal("the key outlived the device")
	}
}

// A new Mac waits with both keys. One approval takes both, the ones that
// were shown.
func TestAComputerAndItsServiceAreApprovedTogether(t *testing.T) {
	srv, _, _, _, pub, priv := newConnectionModeFixture(t)
	_, device, _ := ed25519.GenerateKey(nil)
	id, uuid := "new-mac-1", "uuid-new-mac"
	pending, _ := json.Marshal(pendingEnrollmentMeta{DeviceID: id, UUID: uuid, Hostname: "front-desk", Platform: "macos",
		DeviceType: "neodesk-companion", PublicKey: base64.StdEncoding.EncodeToString(device.Public().(ed25519.PublicKey))})
	if err := srv.db.SetConfig(pendingDevicePrefix+id, string(pending)); err != nil {
		t.Fatal(err)
	}
	service := newRootService(t, srv, id, device)
	ask := func(raw json.RawMessage) map[string]any {
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, raw), priv)
	}
	if got := ask(service.seal(1, nil, pub)); got["service_key"] != serviceKeyWaiting {
		t.Fatalf("the service of a waiting computer got %v", got)
	}
	listed := srv.listPendingDevices(true)
	if len(listed) != 1 || listed[0].ServiceKey != service.fingerprint() {
		t.Fatalf("the list names %+v", listed)
	}
	// Not on its own: the computer isn't known yet
	if err := service.decide("approve", service.fingerprint()); !errors.Is(err, errServiceKeyChanged) {
		t.Fatalf("the service before its computer: %v", err)
	}
	approve := func(fingerprint string) int {
		body, _ := json.Marshal(map[string]any{"service_key": fingerprint})
		r := httptest.NewRequest(http.MethodPost, "/api/enrollment/approve/"+id, bytes.NewReader(body))
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		srv.handleApproveDevice(w, r)
		return w.Code
	}
	if code := approve(strings.Repeat("00:", 7) + "00"); code != http.StatusConflict {
		t.Fatalf("with another key than the one that waits: %d", code)
	}
	if code := approve(service.fingerprint()); code != http.StatusOK {
		t.Fatalf("both together: %d", code)
	}
	if got := ask(service.seal(2, nil, pub)); got["service_key"] != serviceKeyApproved {
		t.Fatalf("after the approval of both: %v", got)
	}
}
