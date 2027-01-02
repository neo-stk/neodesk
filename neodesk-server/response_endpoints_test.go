package main

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/api"
	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/serverinfo"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// With the default options the console names 127.0.0.1 as the server's
// address: isolation is refused (server_address_unknown) instead of
// sending a list a device can't reach the server with. With a public host
// an administrator set, it goes through.
func TestIsolationIsRefusedWithTheDefaultEndpoints(t *testing.T) {
	database, _ := openMigratedSQLite(t)
	srv := api.New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	if err := database.UpsertPeer(&db.Peer{ID: "ISODEF1", UUID: "dXVpZA", PK: make([]byte, 32)}); err != nil {
		t.Fatal(err)
	}
	if err := database.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: "ISODEF1", Kind: db.VerifiedIdentityKind, Status: "ok",
		Payload: `{"capabilities":["response_isolate_v1"]}`, CollectedAt: httpx.TimeOf(time.Now())}); err != nil {
		t.Fatal(err)
	}
	endpoints := func(env map[string]string, apiURL ...string) {
		address := "http://127.0.0.1:21114/api"
		if len(apiURL) > 0 {
			address = apiURL[0]
		}
		info := serverinfo.New(serverinfo.Options{APIURL: address, GoAPIPort: 21114, DataDir: t.TempDir(),
			EnvPath: filepath.Join(t.TempDir(), ".env"), Getenv: func(k string) string { return env[k] }})
		srv.SetResponseEndpoints(func() (api.ResponseEndpoints, bool) {
			return responseEndpointsOf(info.ResolveRustDeskEndpoints(nil, ""))
		})
	}
	endpoints(nil)
	if _, err := srv.IssueResponse(api.ResponseRequest{DeviceID: "ISODEF1", Kind: db.ResponseIsolate}); !errors.Is(err, api.ErrResponseServerAddress) {
		t.Fatalf("isolate with the default endpoints: %v, want server_address_unknown", err)
	}
	// A Docker-internal name nobody set counts as unknown
	endpoints(nil, "http://neodesk-server:21114/api")
	if _, err := srv.IssueResponse(api.ResponseRequest{DeviceID: "ISODEF1", Kind: db.ResponseIsolate}); !errors.Is(err, api.ErrResponseServerAddress) {
		t.Fatalf("isolate with an internal API name: %v, want server_address_unknown", err)
	}
	// A single-label name counts only when an administrator set it
	endpoints(map[string]string{serverinfo.PanelPublicHostKey: "deskhost"})
	if _, err := srv.IssueResponse(api.ResponseRequest{DeviceID: "ISODEF1", Kind: db.ResponseIsolate}); err != nil {
		t.Fatalf("isolate with a public host set: %v", err)
	}
}
