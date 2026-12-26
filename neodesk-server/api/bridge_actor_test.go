package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	eventsModule "github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/meshcentral"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// TestWhoMadeItIsThePersonTheConsoleActsFor: what the API server stores
// as the creator or changer of a remote target, an organization's connect
// password or an enrollment decision is the person the console acts for,
// never the console's own API key; so is the actor in the details of
// their audit entries.
func TestWhoMadeItIsThePersonTheConsoleActsFor(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	if err := srv.InitDeviceVault(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	log := audit.NewLogger("")
	log.UseStore(database)
	t.Cleanup(func() { log.Close() })
	srv.SetAuditLogger(log)
	if err := database.CreateOrganization(&db.Organization{ID: "org-a", Name: "Acme", Slug: "acme", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	bridge := Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: "alice"}
	call := func(method, path, body string) string {
		t.Helper()
		status, answer := callAs(t, srv, bridge, method, path, body)
		if status >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, status, answer)
		}
		return answer
	}

	var target struct {
		ID        string `json:"id"`
		CreatedBy string `json:"created_by"`
	}
	if err := json.Unmarshal([]byte(call(http.MethodPost, "/api/remote-targets", `{"name":"Lab","protocol":"rdp","host":"10.0.0.5","port":3389}`)), &target); err != nil {
		t.Fatal(err)
	}
	if target.CreatedBy != "alice" {
		t.Errorf("remote target created by %q, want alice", target.CreatedBy)
	}
	call(http.MethodDelete, "/api/remote-targets/"+target.ID+"/credentials", ``)

	call(http.MethodPut, "/api/org/org-a/peer-credentials/PEER1001", `{"password":"door-1"}`)
	creds, err := database.ListOrgPeerCredentialFlags("org-a")
	if err != nil || len(creds) != 1 {
		t.Fatalf("credentials %v, %v", creds, err)
	}
	if creds[0].UpdatedBy != "alice" {
		t.Errorf("connect password set by %q, want alice", creds[0].UpdatedBy)
	}
	call(http.MethodDelete, "/api/org/org-a/peer-credentials/PEER1001", ``)

	if err := database.SetConfig(pendingDevicePrefix+"300100200", `{"device_id":"300100200","hostname":"kiosk","ip":"10.0.0.9"}`); err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, "/api/enrollment/approve/300100200", `{"sync_mode":"standard"}`)
	if history := srv.listEnrollmentHistory("approved"); len(history) != 1 || history[0].Actor != "alice" {
		t.Errorf("enrollment history %+v, want one approval by alice", history)
	}

	seen := map[string]bool{}
	for _, e := range log.Recent(50) {
		switch e.Action {
		case audit.ActionOrgPeerCredentialSet, audit.ActionOrgPeerCredentialClear, "remote_target_credential_cleared":
			seen[string(e.Action)] = true
			if e.Details["actor"] != "alice" {
				t.Errorf("%s with actor %q in its details, want alice", e.Action, e.Details["actor"])
			}
		}
	}
	if len(seen) != 3 {
		t.Errorf("audit entries seen: %v, want the two connect password ones and remote_target_credential_cleared", seen)
	}
}

// What the console asks of a MeshCentral device or of a device's agent is
// in the audit log with the person it acts for.
func TestDeviceActionsNameThePersonTheConsoleActsFor(t *testing.T) {
	dir := t.TempDir()
	srv, database := newInternalServer(t, func(cfg *config.Config) { cfg.DBPath = filepath.Join(dir, "server.db") })
	t.Chdir(t.TempDir()) // the gateway writes its agent certificate there
	gw, err := meshcentral.NewGateway(srv.cfg, database, peer.NewMap(), eventsModule.NewBus(), "test-jwt-secret-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Stop)
	srv.SetMeshGateway(gw)
	const recording = "PEERAAA1_desktop_20261201_120000.mcrec"
	if err := os.MkdirAll(filepath.Join(dir, "mesh-recordings"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mesh-recordings", recording), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	bridge := Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: "alice"}
	for _, c := range []struct {
		method, path, body, target string
		action                     audit.Action
	}{
		{http.MethodGet, "/api/mesh/recordings/" + recording, "", recording, audit.ActionPeerUpdated},
		{http.MethodPost, "/api/peers/PEERAAA1/telemetry/command", `{"command":"collect.metrics"}`, "PEERAAA1", audit.ActionTelemetryCommandQueued},
	} {
		if status, answer := callAs(t, srv, bridge, c.method, c.path, c.body); status >= 300 {
			t.Fatalf("%s %s: %d %s", c.method, c.path, status, answer)
		}
		events := srv.auditLog.RecentByAction(c.action, 1)
		if len(events) != 1 || events[0].Actor != "alice" || events[0].Target != c.target {
			t.Errorf("%s: %+v, want one by alice about %s", c.action, events, c.target)
		}
	}
}
