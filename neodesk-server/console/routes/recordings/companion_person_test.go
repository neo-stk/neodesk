package recordings_test

import (
	"context"
	"encoding/json"
	"testing"
)

// TestCompanionRecordingOfABrowserSessionNamesThePerson: a session from
// the console's browser viewer is "web_remote" in the session list; the
// Companion's recording of it names the person whose browser recording
// runs on that computer (#664).
func TestCompanionRecordingOfABrowserSessionNamesThePerson(t *testing.T) {
	w := newWorld(t, nil)
	addDeviceToken(t, w, "tok-pc1", "PC1")
	addSessionTable(t, w)
	if _, err := w.DB.Exec(context.Background(), `INSERT INTO peer_connection_sessions (id, host_id, peer_id, username) VALUES (300, 'PC1', 'panel-web-remote', 'web_remote')`); err != nil {
		t.Fatal(err)
	}
	browser := startRecording(t, w.As("operator"), "PC1", "screen")
	if status, body := clientPost(t, w, "tok-pc1", "type=new&file=incoming_PC1_20261203033141681_display0_vp9.webm", nil); status != 200 {
		t.Fatalf("new: %d %s", status, body)
	}
	list := w.As("super_admin").Do("GET", "/api/recordings?device_id=PC1", "")
	var data struct {
		Recordings []recording `json:"recordings"`
	}
	_ = json.Unmarshal(read(t, list).Data, &data)
	for _, r := range data.Recordings {
		if r.Source == "client" && r.Username != browser.Username {
			t.Errorf("the Companion's recording names %q, want %q", r.Username, browser.Username)
		}
	}
	if len(data.Recordings) != 2 {
		t.Fatalf("list: %s", list.Body)
	}
}
