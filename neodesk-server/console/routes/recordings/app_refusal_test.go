package recordings_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAppRefusalIsInTheAuditLog: the NeoDesk app refuses a session under
// "always" when its recording can't start and says so; the server writes
// "recording_unavailable" with the reason it sees, as for the browser's
// refusal (#672). Under another rule nothing is written.
func TestAppRefusalIsInTheAuditLog(t *testing.T) {
	w := newWorld(t, nil)
	admin := w.As("super_admin")
	addDeviceToken(t, w, "tok-pc1", "PC1")
	if status, body := clientPost(t, w, "tok-pc1", "type=refused&reason=recording_storage_full", nil); status != 200 {
		t.Fatalf("refused without always: %d %s", status, body)
	}
	if rows := audit(w, "recording_unavailable"); len(rows) != 0 {
		t.Fatalf("an entry without always: %v", rows)
	}
	blocker := filepath.Join(w.DataDir, "a-file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"folder": filepath.Join(blocker, "under")})
	if got := admin.Do("PUT", "/api/recordings/storage", string(body)); got.Status != 200 {
		t.Fatalf("storage: %d %s", got.Status, got.Body)
	}
	if got := admin.Do("PUT", "/api/recordings/rules", `{"scope":"device","scope_id":"PC1","mode":"always"}`); got.Status != 200 {
		t.Fatalf("rule: %d %s", got.Status, got.Body)
	}
	if status, body := clientPost(t, w, "tok-pc1", "type=refused&reason=recording_storage_full", nil); status != 200 {
		t.Fatalf("refused: %d %s", status, body)
	}
	rows := audit(w, "recording_unavailable")
	if len(rows) != 1 || !strings.Contains(rows[0], "Session to device PC1 refused on the computer") || !strings.Contains(rows[0], "(recording_storage_unreachable)") {
		t.Fatalf("audit: %v", rows)
	}
	if status, _ := clientPost(t, w, "", "type=refused", nil); status != 401 {
		t.Fatalf("without a device token: %d", status)
	}
}

// TestAppRefusalWithoutAReadableRule: when the server can't read the computer's
// policy, or not all of it, the refusal is in the audit log too.
func TestAppRefusalWithoutAReadableRule(t *testing.T) {
	w := newWorld(t, nil)
	for i, id := range []string{"PC4", "PC5"} {
		addDeviceToken(t, w, "tok-"+id, id)
		if status, body := clientPost(t, w, "tok-"+id, "type=refused&reason=recording_storage_full", nil); status != 200 {
			t.Fatalf("%s: %d %s", id, status, body)
		}
		rows := audit(w, "recording_unavailable")
		if len(rows) != i+1 || !strings.Contains(strings.Join(rows, "\n"), "Session to device "+id+" refused on the computer: it must be recorded and the recording can't start (recording_storage_full)") {
			t.Fatalf("%s, audit: %v", id, rows)
		}
	}
}
