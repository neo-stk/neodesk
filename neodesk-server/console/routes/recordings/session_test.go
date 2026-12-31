package recordings_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
)

// addSessionTable makes the server's table of sessions, which the console's
// migrations don't have.
func addSessionTable(t *testing.T, w *routetest.World) {
	t.Helper()
	if _, err := w.DB.Exec(context.Background(), `CREATE TABLE IF NOT EXISTS peer_connection_sessions (id INTEGER PRIMARY KEY, host_id TEXT NOT NULL,
		peer_id TEXT NOT NULL DEFAULT '', username TEXT NOT NULL DEFAULT '', ended_at TEXT)`); err != nil {
		t.Fatal(err)
	}
}

// A browser recording belongs to the device's session from the console's
// browser viewer, not to the newest open session of any kind: another
// person's app session to the same device, or one whose end was never
// written, stays out. When the viewer starts recording before the
// session's row is written, a later piece links it. Before, the recording
// took the newest open session (#701).
func TestBrowserRecordingTakesTheBrowserSession(t *testing.T) {
	w := newWorld(t, nil)
	ctx := context.Background()
	addSessionTable(t, w)
	// An app session that is still open (or never got its end), and an
	// older browser session that ended
	if _, err := w.DB.Exec(ctx, `INSERT INTO peer_connection_sessions (id, host_id, peer_id, username, ended_at) VALUES
		(298, 'PC1', 'panel-web-remote', 'web_remote', '2026-12-03 02:20:00'),
		(299, 'PC1', '123456789', 'lab_admin', NULL)`); err != nil {
		t.Fatal(err)
	}
	session := func(id string) *int64 {
		t.Helper()
		got := w.As("super_admin").Do("GET", "/api/recordings/"+id, "")
		var data struct {
			Recording struct {
				SessionID *int64 `json:"session_id"`
			} `json:"recording"`
		}
		if err := json.Unmarshal(read(t, got).Data, &data); err != nil {
			t.Fatalf("get %s: %d %s", id, got.Status, got.Body)
		}
		return data.Recording.SessionID
	}
	operator := w.As("operator")
	rec := startRecording(t, operator, "PC1", "screen")
	if got := session(rec.ID); got != nil {
		t.Fatalf("started before the browser's session row: session %d, want none yet", *got)
	}
	// The signal server writes the browser's session
	if _, err := w.DB.Exec(ctx, `INSERT INTO peer_connection_sessions (id, host_id, peer_id, username) VALUES (300, 'PC1', 'panel-web-remote', 'web_remote')`); err != nil {
		t.Fatal(err)
	}
	if got := upload(operator, rec.ID, 0, "frame", 1000); got.Status != 200 {
		t.Fatalf("piece: %d %s", got.Status, got.Body)
	}
	if got := session(rec.ID); got == nil || *got != 300 {
		t.Fatalf("after a piece: session %v, want 300", got)
	}
	// A recording started once the row is there takes it at once
	if got := session(startRecording(t, operator, "PC1", "screen").ID); got == nil || *got != 300 {
		t.Fatalf("second recording: session %v, want 300", got)
	}
}
