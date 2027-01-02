package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/cdap"
	"github.com/neo-stk/neodesk/neodesk-server/config"
	eventsModule "github.com/neo-stk/neodesk/neodesk-server/events"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// TestDelegationRefusesTheOldDurationName: a delegation that sends its
// length as duration is refused with a message that names
// duration_seconds, instead of being refused for a missing length.
func TestDelegationRefusesTheOldDurationName(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetCDAPGateway(cdap.New(config.DefaultConfig(), database, peer.NewMap(), eventsModule.NewBus()))
	bridge := Identity{Username: "apikey:console-bridge", Role: auth.RoleSuperAdmin, Actor: "alice"}
	status, body := callAs(t, srv, bridge, http.MethodPost, "/api/cdap/delegate", `{"grantee":"bob","device_id":"CDAP-0A0B0C","role":"operator","duration":600}`)
	if status != http.StatusBadRequest || !strings.Contains(body, "duration_seconds") || !strings.Contains(body, "now named") {
		t.Errorf("delegate with duration: %d %s, want 400 that says duration_seconds is its name now", status, body)
	}
}
