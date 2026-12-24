package api

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// sealRoot is a heartbeat envelope of the device moved to the root channel
// and signed again.
func sealRoot(t *testing.T, srv *Server, id string, key ed25519.PrivateKey, seq uint64, payload any, response *[32]byte) json.RawMessage {
	t.Helper()
	var env telemetryEnvelope
	if err := json.Unmarshal(sealClientHeartbeat(t, srv, id, key, seq, payload, response), &env); err != nil {
		t.Fatal(err)
	}
	env.Channel = envelopeChannelRoot
	env.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, telemetrySigningMessage(env)))
	raw, _ := json.Marshal(env)
	return raw
}

func queueRootTestCommand(t *testing.T, srv *Server, id, command, args string) int64 {
	t.Helper()
	cid, err := srv.db.QueueTelemetryCommand(&db.TelemetryCommand{DeviceID: id, Command: command, Args: args,
		ExpiresAt: httpx.TimeOf(time.Now().Add(time.Hour))})
	if err != nil {
		t.Fatal(err)
	}
	return cid
}

func commandIDs(list any) map[int64]bool {
	out := map[int64]bool{}
	entries, _ := list.([]any)
	for _, e := range entries {
		out[int64(e.(map[string]any)["id"].(float64))] = true
	}
	return out
}

// Work that needs root goes to the root service's own request alone. The
// app of the signed-in person learns that there is some, never what.
func TestRootWorkGoesOnlyOverTheRootChannel(t *testing.T) {
	srv, id, uuid, key, pub, priv := newConnectionModeFixture(t)
	script := queueRootTestCommand(t, srv, id, "fleet.run", `{"run_id":1,"type":"script","script":"id"}`)
	install := queueRootTestCommand(t, srv, id, "fleet.run", `{"run_id":2,"type":"install","script":"jq"}`)
	beat := func(seq uint64, caps ...string) map[string]any {
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, sealClientHeartbeat(t, srv, id, key, seq,
			map[string]any{"id": id, "product_sku": "neodesk-companion", "companion": true, "capabilities": caps}, pub)), priv)
	}

	// Without the channel nothing changes: the device gets both
	got := beat(1, "telemetry")
	if ids := commandIDs(got["telemetry_commands"]); !ids[script] || !ids[install] || got["root_check"] != nil {
		t.Fatalf("a device without the channel got %v", got)
	}
	got = beat(2, "telemetry", CapRootChannel)
	if ids := commandIDs(got["telemetry_commands"]); !ids[script] || ids[install] || got["root_check"] != true {
		t.Fatalf("the app got %v", got)
	}

	// Its own counter: 1 is fine although the app is at 2
	root := openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, sealRoot(t, srv, id, key, 1, map[string]any{"id": id}, pub)), priv)
	if ids := commandIDs(root["commands"]); ids[script] || !ids[install] {
		t.Fatalf("root got %v", root)
	}
	if root["device_id"] != id || root["key_fp"] != responseKeyFP(key.Public().(ed25519.PublicKey)) || root["root_channel"] != float64(1) {
		t.Fatalf("root's answer names %v", root)
	}

	// Its result ends the command
	postHeartbeat(t, srv, id, uuid, sealRoot(t, srv, id, key, 2, map[string]any{"id": id,
		"results": []map[string]any{{"id": install, "status": "ok", "result": map[string]any{"run_id": 2}}}}, pub))
	for _, c := range pendingCommands(t, srv.db, id) {
		if c.ID == install {
			t.Fatal("the answered command is still open")
		}
	}
	// Of the computer root reports the Wazuh agent alone
	postHeartbeat(t, srv, id, uuid, sealRoot(t, srv, id, key, 3, map[string]any{"id": id, "snapshots": []map[string]any{
		{"kind": "wazuh_agent", "status": "ok", "data": map[string]any{"v": 1, "installed": true}},
		{"kind": "hardware", "status": "ok", "data": map[string]any{"cpu": "made up"}}}}, pub))
	if snap, err := srv.db.GetTelemetrySnapshot(id, "wazuh_agent"); err != nil || snap == nil || !strings.Contains(snap.Payload, "installed") {
		t.Fatalf("root's Wazuh report: %v %v", snap, err)
	}
	if snap, _ := srv.db.GetTelemetrySnapshot(id, "hardware"); snap != nil {
		t.Fatal("root's request stored another kind of snapshot")
	}
	if got := beat(3, "telemetry", CapRootChannel); got["root_check"] != nil {
		t.Fatalf("root is asked for with nothing to do: %v", got)
	}
}

// The channel is part of what the device signed, so neither side's request
// passes for the other's, and a request is taken once.
func TestRootChannelTakesOnlyItsOwnEnvelopes(t *testing.T) {
	srv, id, uuid, key, pub, _ := newConnectionModeFixture(t)
	post := func(raw json.RawMessage) int {
		body, _ := json.Marshal(map[string]any{"id": id, "uuid": uuid, "neodesk_envelope": raw})
		r := httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(string(body)))
		r.RemoteAddr = "198.51.100.10:1234"
		w := httptest.NewRecorder()
		srv.handleClientHeartbeat(w, r)
		return w.Code
	}
	relabel := func(raw json.RawMessage, channel string) json.RawMessage {
		var env telemetryEnvelope
		_ = json.Unmarshal(raw, &env)
		env.Channel = channel
		out, _ := json.Marshal(env)
		return out
	}
	app := sealClientHeartbeat(t, srv, id, key, 5, map[string]any{"id": id}, pub)
	if code := post(relabel(app, envelopeChannelRoot)); code != http.StatusUnauthorized {
		t.Fatalf("an app's envelope passed as root's: %d", code)
	}
	root := sealRoot(t, srv, id, key, 5, map[string]any{"id": id}, pub)
	if _, err := srv.openTelemetryEnvelope(id, relabel(root, ""), heartbeatCall); err == nil {
		t.Fatal("root's envelope passed as the app's")
	}
	if _, err := srv.openTelemetryEnvelope(id, root, heartbeatCall); err == nil {
		t.Fatal("the app's opener took root's envelope")
	}
	if code := post(root); code != http.StatusOK {
		t.Fatalf("root's own envelope: %d", code)
	}
	if code := post(root); code != http.StatusUnauthorized {
		t.Fatalf("a request sent again: %d", code)
	}
	if code := post(sealRoot(t, srv, id, key, 6, map[string]any{"id": "other-device"}, pub)); code != http.StatusUnauthorized {
		t.Fatalf("a payload of another device: %d", code)
	}
	if code := post(sealRoot(t, srv, id, key, 7, map[string]any{"id": id}, nil)); code != http.StatusUnauthorized {
		t.Fatalf("a request without a response key: %d", code)
	}
	_, other, _ := ed25519.GenerateKey(nil)
	if code := post(sealRoot(t, srv, id, other, 8, map[string]any{"id": id}, pub)); code != http.StatusUnauthorized {
		t.Fatalf("a request signed with another key: %d", code)
	}
}

// Whoever saw one request of the root service can move its channel into
// another field. That is no request of the app: the app's own next one still
// counts, in both formats.
func TestARootRequestIsNoRequestOfTheApp(t *testing.T) {
	srv, id, uuid, key, pub, _ := newConnectionModeFixture(t)
	first := func(seq uint64) json.RawMessage {
		return sealClientHeartbeat(t, srv, id, key, seq, map[string]any{"id": id}, pub)
	}
	if _, err := srv.openTelemetryEnvelope(id, first(1), heartbeatCall); err != nil {
		t.Fatal(err)
	}
	now := uint64(time.Now().UnixMilli())
	var env telemetryEnvelope
	_ = json.Unmarshal(sealRoot(t, srv, id, key, now, map[string]any{"id": id}, pub), &env)
	env.Channel = ""
	for name, response := range map[string]string{"as it was": env.ResponsePublicKey,
		"with the channel after the key": env.ResponsePublicKey + "|" + envelopeChannelRoot} {
		env.ResponsePublicKey = response
		moved, _ := json.Marshal(env)
		if _, err := srv.openTelemetryEnvelope(id, moved, heartbeatCall); err == nil || !strings.Contains(err.Error(), "signature") {
			t.Fatalf("%s: %v", name, err)
		}
	}

	app := newHybridApp(t, srv, id, key)
	second := app.sealRoot(now+1, `{"id":"`+id+`"}`)
	var hybridEnv map[string]any
	_ = json.Unmarshal(second, &hybridEnv)
	delete(hybridEnv, "channel")
	moved, _ := json.Marshal(hybridEnv)
	if _, err := srv.openTelemetryEnvelope(id, moved, heartbeatCall); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("format 2: %v", err)
	}
	if _, err := srv.openTelemetryEnvelope(id, first(2), heartbeatCall); err != nil {
		t.Fatalf("the app's next request after that: %v", err)
	}
	// And as what it is, root's request of format 2 is taken and answered
	// in that format
	r := httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(`{"id":"`+id+`","uuid":"`+uuid+`","neodesk_envelope":`+string(second)+`}`))
	r.RemoteAddr = "198.51.100.10:1234"
	w := httptest.NewRecorder()
	srv.handleClientHeartbeat(w, r)
	answer := app.open(w.Body.Bytes())
	if answer["root_channel"] != json.Number("1") || answer["device_id"] != id {
		t.Fatalf("root's answer in format 2: %v", answer)
	}
}

// Commands that wait for one side don't hide the other side's.
func TestWaitingScriptsDoNotHideRootsWork(t *testing.T) {
	srv, id, uuid, key, pub, priv := newConnectionModeFixture(t)
	for range telemetryCommandsAtOnce + 55 {
		queueRootTestCommand(t, srv, id, "fleet.run", `{"run_id":1,"type":"script","script":"id"}`)
	}
	install := queueRootTestCommand(t, srv, id, "fleet.run", `{"run_id":2,"type":"install","script":"jq"}`)
	app := openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, sealClientHeartbeat(t, srv, id, key, 1,
		map[string]any{"id": id, "product_sku": "neodesk-companion", "companion": true, "capabilities": []string{"telemetry", CapRootChannel}}, pub)), priv)
	if app["root_check"] != true || len(commandIDs(app["telemetry_commands"])) != telemetryCommandsAtOnce {
		t.Fatalf("the app got %v", app)
	}
	root := openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid,
		sealRoot(t, srv, id, key, 1, map[string]any{"id": id}, pub)), priv)
	if ids := commandIDs(root["commands"]); !ids[install] || len(ids) != 1 {
		t.Fatalf("root got %v", root)
	}
}

// Each side answers its own commands only.
func TestTheAppCannotAnswerForTheRootService(t *testing.T) {
	srv, id, uuid, key, pub, _ := newConnectionModeFixture(t)
	script := queueRootTestCommand(t, srv, id, "fleet.run", `{"run_id":1,"type":"script","script":"id"}`)
	install := queueRootTestCommand(t, srv, id, "fleet.run", `{"run_id":2,"type":"install","script":"jq"}`)
	results := []map[string]any{{"id": script, "status": "ok", "result": map[string]any{}}, {"id": install, "status": "ok", "result": map[string]any{}}}
	open := func() map[int64]bool {
		ids := map[int64]bool{}
		for _, c := range pendingCommands(t, srv.db, id) {
			ids[c.ID] = true
		}
		return ids
	}
	postHeartbeat(t, srv, id, uuid, sealClientHeartbeat(t, srv, id, key, 1, map[string]any{"id": id, "product_sku": "neodesk-companion",
		"companion": true, "capabilities": []string{"telemetry", CapRootChannel}, "telemetry": map[string]any{"schema": 1, "results": results}}, pub))
	if left := open(); left[script] || !left[install] {
		t.Fatalf("after the app's answer these wait: %v", left)
	}
	again := queueRootTestCommand(t, srv, id, "fleet.run", `{"run_id":3,"type":"script","script":"id"}`)
	results[0]["id"] = again
	postHeartbeat(t, srv, id, uuid, sealRoot(t, srv, id, key, 1, map[string]any{"id": id, "results": results}, pub))
	if left := open(); !left[again] || left[install] {
		t.Fatalf("after root's answer these wait: %v", left)
	}
}

// One request can't use up the numbers of the years to come.
func TestARootRequestFromTheFutureIsRefused(t *testing.T) {
	srv, id, _, key, pub, _ := newConnectionModeFixture(t)
	at := func(ahead time.Duration) error {
		seq := uint64(time.Now().Add(ahead).UnixMilli())
		_, err := srv.openTelemetryEnvelope(id, sealRoot(t, srv, id, key, seq, map[string]any{"id": id}, pub), rootCall)
		return err
	}
	if err := at(rootClockLead + time.Hour); err == nil {
		t.Fatal("a number far ahead of the clock was taken")
	}
	if err := at(0); err != nil {
		t.Fatalf("the next request after it: %v", err)
	}
	if err := at(rootClockLead - time.Hour); err != nil {
		t.Fatalf("a device whose clock is ahead: %v", err)
	}
}
