package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
)

// TestFleetResourcesAComputerCantRemove: a resource that was deleted and that
// the computer couldn't remove is in the computer's details with its name and
// the reason, the computer is asked again after a while, and once it is gone
// there the details no longer name it (#1453).
func TestFleetResourcesAComputerCantRemove(t *testing.T) {
	srv, database := fleetServer(t)
	create := func(name, kind, address string) int64 {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"name": name, "type": kind, "address": address, "scope": "device", "scope_value": "PEERAAA1"})
		status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-a", string(raw))
		if status != http.StatusCreated {
			t.Fatalf("create %s: %d %s", name, status, body)
		}
		return int64(decode(t, body)["id"].(float64))
	}
	remove := func(id int64) {
		t.Helper()
		if status, body := asConsole(t, srv, http.MethodDelete, "/api/fleet/resources/org-a/"+strconv.FormatInt(id, 10), ""); status >= 300 {
			t.Fatalf("delete %d: %d %s", id, status, body)
		}
	}
	// Two lists may wait, the newest one counts
	newest := int64(0)
	sent := func() bool {
		t.Helper()
		before := newest
		for _, c := range commandsNamed(t, database, "PEERAAA1", fleetResourcesCommand) {
			newest = max(newest, c.ID)
		}
		return newest != before
	}
	answer := func(status string, result map[string]any) {
		t.Helper()
		sent()
		deviceAnswers(t, srv, "PEERAAA1", map[string]any{"id": newest, "status": status, "result": result})
	}
	left := func() string {
		t.Helper()
		_, body := asConsole(t, srv, http.MethodGet, "/api/peers/PEERAAA1", "")
		raw, _ := json.Marshal(decode(t, body)["resources_left"])
		return string(raw)
	}
	look := func() bool {
		t.Helper()
		srv.fleet.syncMu.Lock()
		delete(srv.fleet.synced, "PEERAAA1")
		srv.fleet.syncMu.Unlock()
		srv.fleetHeartbeat("PEERAAA1")
		return sent()
	}
	type entries = []map[string]any
	done := func(id int64) map[string]any { return map[string]any{"id": id, "status": "ok"} }

	drive := create("Shared", "network_drive", `\\files.example.org\share`)
	printer := create("Front desk", "printer", `\\print.example.org\front`)
	dns := create("Office DNS", "dns", "192.0.2.53")
	answer("ok", map[string]any{"items": entries{done(drive), done(printer), done(dns)}})
	if got := left(); got != "null" {
		t.Fatalf("with everything in place: %s", got)
	}

	remove(printer)
	remove(dns)
	answer("error", map[string]any{"items": entries{done(drive)}, "removed": entries{
		{"id": printer, "status": "error", "message": "Access is denied."},
		{"id": 0, "status": "error", "message": "The adapter is gone."},
	}})
	want := `[{"id":` + strconv.FormatInt(printer, 10) + `,"message":"Access is denied.","name":"Front desk","type":"printer"},` +
		`{"id":` + strconv.FormatInt(dns, 10) + `,"message":"The adapter is gone.","name":"Office DNS","type":"dns"}]`
	if got := left(); got != want {
		t.Fatalf("what stayed on the computer:\n got %s\nwant %s", got, want)
	}
	if look() {
		t.Fatal("asked again at once")
	}

	every := fleetLeftEvery
	fleetLeftEvery = 0
	t.Cleanup(func() { fleetLeftEvery = every })
	if !look() {
		t.Fatal("not asked again after a while")
	}
	if got := left(); got != want {
		t.Fatalf("while it is asked again: %s", got)
	}
	answer("error", map[string]any{})
	if got := left(); got != want {
		t.Fatalf("after an answer without a list: %s", got)
	}
	look()
	answer("ok", map[string]any{"items": entries{done(drive)}, "removed": entries{done(printer), done(0)}})
	if got := left(); got != "null" {
		t.Fatalf("once it is gone: %s", got)
	}
	if look() {
		t.Fatal("asked again although all is well")
	}
}
