package recordings_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
)

// TestAComputerPastItsShareIsAnsweredAsWithAFullStorage: its rule says that it
// can't record, "always" gets the audit entry of a full storage, and the usage
// names the computer to the accounts that see it. Another computer uploads on.
func TestAComputerPastItsShareIsAnsweredAsWithAFullStorage(t *testing.T) {
	w := newWorld(t, routetest.Overrides{"viewer": {"recording.view": true}})
	for _, q := range []string{ // PC1 is in a group that is closed to the viewer
		`INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g', 'Group', '', '', 'manual', '')`,
		`INSERT INTO device_group_user_access (device_group_id, user_id) SELECT g.id, u.id FROM device_groups g, users u WHERE u.username = 'e2e_operator'`,
		`INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'PC1' FROM device_groups`,
	} {
		if _, err := w.DB.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	admin := w.As("super_admin")
	for _, id := range []string{"PC1", "PC2"} {
		addDeviceToken(t, w, "tok-"+id, id)
		if got := admin.Do("PUT", "/api/recordings/rules", `{"scope":"device","scope_id":"`+id+`","mode":"always"}`); got.Status != 200 {
			t.Fatal(got.Body)
		}
	}
	if got := admin.Do("PUT", "/api/recordings/storage", `{"encrypt":false}`); got.Status != 200 {
		t.Fatal(got.Body)
	}
	for id, size := range map[string]int{"PC1": 80, "PC2": 10} {
		if status, body := clientPost(t, w, "tok-"+id, "type=new&file=one.webm", nil); status != 200 {
			t.Fatalf("%s new: %d %s", id, status, body)
		}
		if status, body := clientPost(t, w, "tok-"+id, fmt.Sprintf("type=part&file=one.webm&offset=0&length=%d", size), make([]byte, size)); status != 200 {
			t.Fatalf("%s part: %d %s", id, status, body)
		}
	}
	if _, err := w.DB.Exec(context.Background(), `UPDATE recording_recordings SET state = 'finished', ended_ms = 1`); err != nil {
		t.Fatal(err)
	}
	if got := admin.Do("PUT", "/api/recordings/storage", `{"cap_bytes":100}`); got.Status != 200 {
		t.Fatal(got.Body)
	}

	rule := func(id string) string {
		return w.SignedOut().Do("GET", "/api/nd/recording-rule", "", "Authorization", "Bearer tok-"+id).Body
	}
	if got := rule("PC1"); !strings.Contains(got, `"can_record":false`) || !strings.Contains(got, `"reason":"recording_storage_full"`) {
		t.Errorf("rule of PC1: %s", got)
	}
	if got := rule("PC2"); !strings.Contains(got, `"can_record":true`) {
		t.Errorf("rule of PC2: %s", got)
	}
	if status, body := clientPost(t, w, "tok-PC1", "type=new&file=two.webm", nil); status != 507 || !strings.Contains(body, `"error"`) {
		t.Errorf("PC1 new: %d %s", status, body)
	}
	if status, body := clientPost(t, w, "tok-PC2", "type=new&file=two.webm", nil); status != 200 {
		t.Errorf("PC2 new: %d %s", status, body)
	}
	if rows := audit(w, "recording_unavailable"); len(rows) != 1 || !strings.Contains(rows[0], "PC1") || !strings.Contains(rows[0], "recording_storage_full") {
		t.Errorf("audit: %v", rows)
	}

	fullFor := func(a *routetest.Agent) []string {
		var u struct {
			FullFor []struct {
				DeviceID string `json:"device_id"`
				Bytes    int64  `json:"bytes"`
			} `json:"full_for"`
		}
		if err := json.Unmarshal(read(t, a.Do("GET", "/api/recordings/usage", "")).Data, &u); err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, c := range u.FullFor {
			ids = append(ids, fmt.Sprint(c.DeviceID, " ", c.Bytes))
		}
		return ids
	}
	if got := fmt.Sprint(fullFor(admin)); got != "[PC1 80]" {
		t.Errorf("the usage names %s", got)
	}
	if got := fullFor(w.As("viewer")); len(got) != 0 {
		t.Errorf("the usage names %s to an account that doesn't see PC1", got)
	}
}
