package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Once a computer has sealed an upload, only sealed ones count as its own. That
// ends with a sealed heartbeat of an older app after one of the app that seals,
// or with a new key, and starts again with the next sealed upload.
func TestUploadsStaySealedAsLongAsTheAppSealsThem(t *testing.T) {
	srv, id, uuid, device, _, _ := newConnectionModeFixture(t)
	a := &recordingApp{hybridApp: newHybridApp(t, srv, id, device)}
	number, beat := uint64(0), uint64(100)
	upload := func() {
		t.Helper()
		number++
		if a.send(recordingPart, a.piece(number, recordingPart, webmPiece)); a.ran == "" {
			t.Fatal("a sealed upload was refused")
		}
	}
	seal := func(capabilities ...string) json.RawMessage {
		beat++
		payload, _ := json.Marshal(map[string]any{"id": id, "uuid": uuid, "capabilities": append(capabilities, "chat")})
		return a.seal(beat, "POST", "/api/heartbeat", "", string(payload))
	}
	want := func(when string, takes bool) {
		t.Helper()
		if got, err := srv.TakesRecordingUpload(httptest.NewRequest(http.MethodPost, recordingPart, nil), id); err != nil || got != takes {
			t.Errorf("%s: takes an upload that isn't sealed: %v %v, want %v", when, got, err, takes)
		}
	}
	want("before the first sealed one", true)
	early, late := seal(), seal()
	upload()
	want("after it", false)
	postHeartbeat(t, srv, id, uuid, early)
	want("a heartbeat without the capability, none with it yet", false)
	postHeartbeat(t, srv, id, uuid, seal(CapSealedRecordings))
	postHeartbeat(t, srv, id, uuid, late)
	want("one with a lower number than the last", false)
	plain, _ := json.Marshal(map[string]any{"id": id, "uuid": uuid, "ver": 1, "capabilities": []string{"chat"}})
	srv.handleClientHeartbeat(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(plain)))
	want("a heartbeat that isn't sealed", false)

	old := seal()
	postHeartbeat(t, srv, id, uuid, old)
	want("an older app", true)
	upload()
	want("the new app again", false)
	postHeartbeat(t, srv, id, uuid, seal())
	want("no heartbeat of the new app yet", false)
	postHeartbeat(t, srv, id, uuid, seal(CapSealedRecordings))
	want("the new app's heartbeat", false)

	postHeartbeat(t, srv, id, uuid, seal())
	want("an older app after the new one was online", true)
	upload()

	if err := srv.resetSecureDeviceState(id); err != nil {
		t.Fatal(err)
	}
	want("approved again", true)
	if note, err := srv.db.GetConfig(recordingSealConfigPrefix + id); err != nil || note != "" {
		t.Errorf("a note is left: %q %v", note, err)
	}
}
