package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The app of the signed-in person may not set up resources, so the lists go
// to the root service that can, once its key is approved. Until then none
// counts as applied. A service that has another list in place than the server
// sent, as after a reinstall, gets the current one again.
func TestResourceListsGoToTheRootService(t *testing.T) {
	srv, id, uuid, key, pub, priv := newConnectionModeFixture(t)
	if err := srv.db.CreateOrganization(&db.Organization{ID: "org-a", Name: "a", Slug: "a", CreatedAt: httpx.TimeOf(time.Now())}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-a", DeviceID: id}); err != nil {
		t.Fatal(err)
	}
	if status, body := asConsole(t, srv, http.MethodPost, "/api/fleet/resources/org-a", `{"name":"DNS","type":"dns","address":"192.0.2.53","scope":"org"}`); status != http.StatusCreated {
		t.Fatalf("create resource: %d %s", status, body)
	}
	listed := func() map[string]any {
		_, body := asConsole(t, srv, http.MethodGet, "/api/fleet/resources/org-a", "")
		return decode(t, body)["resources"].([]any)[0].(map[string]any)
	}
	appSeq, rootSeq := uint64(0), uint64(1)
	app := func(caps ...string) map[string]any {
		appSeq++
		delete(srv.fleet.synced, id)
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, sealClientHeartbeat(t, srv, id, key, appSeq,
			map[string]any{"id": id, "product_sku": "neodesk-desktop", "capabilities": caps}, pub)), priv)
	}
	ask := func(raw json.RawMessage) map[string]any {
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, id, uuid, raw), priv)
	}
	service := newRootService(t, srv, id, key)
	lists := func(more map[string]any) []db.TelemetryCommand {
		t.Helper()
		rootSeq++
		var out []db.TelemetryCommand
		for cid := range commandIDs(ask(service.seal(rootSeq, more, pub))["commands"]) {
			for _, c := range commandsNamed(t, srv.db, id, fleetResourcesCommand) {
				if c.ID == cid {
					out = append(out, *c)
				}
			}
		}
		return out
	}

	// An app from before it gets the list itself
	if got := commandIDs(app(CapRootChannel)["telemetry_commands"]); len(got) != 1 {
		t.Fatalf("an older app got %v", got)
	}
	got := app(CapRootChannel, CapRootResources)
	if len(commandIDs(got["telemetry_commands"])) != 0 || got["root_check"] != true {
		t.Fatalf("the app got %v", got)
	}
	service.approved(func(raw json.RawMessage) map[string]any {
		answer := ask(raw)
		if r := listed(); r["waiting"] != float64(1) || r["applied"] != float64(0) {
			t.Fatalf("while the key waits the console says %v", r)
		}
		return answer
	}, pub)

	revision := func() string {
		state, err := srv.db.Fleet().GetFleetDeviceResources(id)
		if err != nil || state == nil {
			t.Fatal(state, err)
		}
		return state.Sent
	}
	first := lists(map[string]any{"fleet_revision": ""})
	if len(first) != 1 || !strings.Contains(first[0].Args, "192.0.2.53") {
		t.Fatalf("the service got %+v", first)
	}
	// Its app has no say in it, neither by an answer nor by what it lists
	deviceAnswers(t, srv, id, map[string]any{"id": first[0].ID, "status": "ok", "result": map[string]any{"items": []any{}}})
	if got := app(CapRootChannel); len(commandIDs(got["telemetry_commands"])) != 0 || listed()["applied"] != float64(0) {
		t.Fatalf("the app got %v", got)
	}
	in := revision()
	if again := lists(map[string]any{"fleet_revision": in, "results": []map[string]any{{"id": first[0].ID, "status": "ok",
		"result": map[string]any{"items": []any{}}}}}); len(again) != 0 {
		t.Fatalf("a list in place goes again: %+v", again)
	}
	if r := listed(); r["applied"] != float64(1) || r["waiting"] != nil {
		t.Fatalf("applied, the console says %v", r)
	}

	// The record is gone: once, not again while it is on its way or within
	// the hour
	second := lists(map[string]any{"fleet_revision": ""})
	if len(second) != 1 || second[0].ID == first[0].ID || listed()["applied"] != float64(0) {
		t.Fatalf("after a reinstall the service got %+v", second)
	}
	if again := lists(map[string]any{"fleet_revision": ""}); len(again) != 1 || again[0].ID != second[0].ID {
		t.Fatalf("with a list on its way it got %+v", again)
	}
	lists(map[string]any{"fleet_revision": "", "results": []map[string]any{{"id": second[0].ID, "status": "ok", "result": map[string]any{"items": []any{}}}}})
	if again := commandsNamed(t, srv.db, id, fleetResourcesCommand); len(again) != 0 {
		t.Fatalf("within the hour it got %+v", again)
	}
	srv.noteFleetRevision(id, "", time.Now().Add(fleetResentEvery+time.Minute))
	if third := lists(nil); len(third) != 0 {
		t.Fatalf("a service that takes no lists got %+v", third)
	}
	if third := lists(map[string]any{"fleet_revision": ""}); len(third) != 1 {
		t.Fatalf("an hour later it got %+v", third)
	}

	// Without the approval nothing counts as applied any more
	if err := service.decide("withdraw", service.fingerprint()); err != nil {
		t.Fatal(err)
	}
	if r := listed(); r["applied"] != float64(0) {
		t.Fatalf("without the key the console says %v", r)
	}
}

// A service with resources the server knows nothing of, as after a restored
// backup, gets the empty list. One without any gets nothing.
func TestResourcesTheServerDoesNotKnowGo(t *testing.T) {
	srv, database := fleetServer(t)
	srv.noteFleetRevision("PEERAAA1", "", time.Now())
	srv.noteFleetRevision("PEERBBB2", "unknown", time.Now())
	for device, want := range map[string]int{"PEERAAA1": 0, "PEERBBB2": 1} {
		srv.fleetHeartbeat(device)
		lists := commandsNamed(t, database, device, fleetResourcesCommand)
		if len(lists) != want || want == 1 && !strings.Contains(lists[0].Args, `"resources":[]`) {
			t.Fatalf("%s got %+v", device, lists)
		}
	}
}
