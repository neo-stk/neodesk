package cdap

import (
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// dbPermissions answers like the API's permission check: the role
// overrides stored in the database, else the built-in map.
type dbPermissions struct{ db db.Database }

func (p dbPermissions) RoleHasPermission(role, permission string) (bool, error) {
	overrides, err := p.db.ListRolePermissions(role)
	if err != nil {
		return false, err
	}
	for _, o := range overrides {
		if o != nil && o.Permission == permission {
			return o.Granted, nil
		}
	}
	return auth.RoleHasPermission(role, permission), nil
}

// TestDisabledAccountRegistersNoDevice: an account that may enroll
// devices registers none on the CDAP port while it is disabled.
func TestDisabledAccountRegistersNoDevice(t *testing.T) {
	w := newCDAPWorld(t)
	hash, err := auth.HashPassword("right-anna")
	if err != nil {
		t.Fatal(err)
	}
	user := &db.User{Username: "anna", PasswordHash: hash, Role: auth.RoleGlobalAdmin}
	if err := w.db.CreateUser(user); err != nil {
		t.Fatal(err)
	}
	signIn := func() Message {
		t.Helper()
		c := w.dial(t)
		defer func() {
			c.conn.CloseNow()
			w.settle(t, 0)
		}()
		c.send("auth", AuthPayload{Method: "user_password", Username: "anna", Password: "right-anna", DeviceID: "plc-1"})
		return c.read()
	}
	if m := signIn(); m.Type != "auth_result" {
		t.Fatalf("before: %s %s, want auth_result", m.Type, m.Payload)
	}
	if err := w.db.SetUserDisabled(user.ID, true); err != nil {
		t.Fatal(err)
	}
	if m := signIn(); m.Type != "error" || !strings.Contains(string(m.Payload), "disabled") {
		t.Errorf("a disabled account: %s %s, want an error naming it", m.Type, m.Payload)
	}
}

// TestPasswordAndKeyRegistrationNeedEnrollmentApprove: registering on the
// CDAP port with an API key or an account's password needs
// enrollment.approve, as the role overrides decide it; a device token
// registers its own device as before (RV157, A95).
func TestPasswordAndKeyRegistrationNeedEnrollmentApprove(t *testing.T) {
	w := newCDAPWorld(t)
	createAPIKey(t, w.db, "apikey-operator-0123456789abcdef", "op", auth.RoleOperator, "")
	createAPIKey(t, w.db, "apikey-global-0123456789abcdef", "ga", auth.RoleGlobalAdmin, "")
	hash, err := auth.HashPassword("right-anna")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.db.CreateUser(&db.User{Username: "anna", PasswordHash: hash, Role: auth.RoleOperator}); err != nil {
		t.Fatal(err)
	}
	signIn := func(payload AuthPayload) Message {
		t.Helper()
		c := w.dial(t)
		defer func() {
			c.conn.CloseNow()
			w.settle(t, 0)
		}()
		c.send("auth", payload)
		return c.read()
	}
	refused := func(what string, payload AuthPayload) {
		t.Helper()
		m := signIn(payload)
		if m.Type != "error" || !strings.Contains(string(m.Payload), "enrollment.approve") {
			t.Errorf("%s: %s %s, want an error naming enrollment.approve", what, m.Type, m.Payload)
		}
	}

	refused("an operator's API key", AuthPayload{Method: "api_key", Key: "apikey-operator-0123456789abcdef", DeviceID: "plc-1"})
	refused("an operator's password", AuthPayload{Method: "user_password", Username: "anna", Password: "right-anna", DeviceID: "plc-1"})
	if p, _ := w.db.GetPeer("plc-1"); p != nil {
		t.Fatalf("a refused registration left the device %+v", p)
	}

	c := w.connect(t, "apikey-global-0123456789abcdef", "plc-2")
	c.drain()
	c.conn.Close(websocket.StatusNormalClosure, "")
	w.settle(t, 0)

	if err := w.db.SetRolePermission(auth.RoleOperator, auth.PermEnrollmentApprove, true); err != nil {
		t.Fatal(err)
	}
	if m := signIn(AuthPayload{Method: "api_key", Key: "apikey-operator-0123456789abcdef", DeviceID: "plc-3"}); m.Type != "auth_result" {
		t.Errorf("an operator's API key with enrollment.approve granted: %s %s, want auth_result", m.Type, m.Payload)
	}
	if err := w.db.SetRolePermission(auth.RoleGlobalAdmin, auth.PermEnrollmentApprove, false); err != nil {
		t.Fatal(err)
	}
	refused("a global admin's API key with enrollment.approve taken away", AuthPayload{Method: "api_key", Key: "apikey-global-0123456789abcdef", DeviceID: "plc-4"})

	// Without a permission check attached nothing registers with a key.
	w.g.SetPermissionChecker(nil)
	refused("an API key without a permission check", AuthPayload{Method: "api_key", Key: "apikey-operator-0123456789abcdef", DeviceID: "plc-5"})
}

// TestManifestSetsUpOnlyANewDevice: tags, type, linked device and owner of
// the manifest count when the device is new. A known device keeps what the
// server has; the stored manifest shows what the device says.
func TestManifestSetsUpOnlyANewDevice(t *testing.T) {
	w := newCDAPWorld(t)
	createAPIKey(t, w.db, "apikey-global-0123456789abcdef", "ga", auth.RoleGlobalAdmin, "")
	register := func(id, typ, linked, version string, tags ...string) *db.Peer {
		t.Helper()
		c := w.dial(t)
		if m := c.authWith("apikey-global-0123456789abcdef", id); m.Type != "auth_result" {
			t.Fatalf("auth: %s %s", m.Type, m.Payload)
		}
		c.send("register", map[string]any{"manifest": map[string]any{
			"device":  map[string]any{"name": "PLC", "type": typ, "tags": tags, "linked_peer_id": linked},
			"bridge":  map[string]any{"protocol": "modbus", "version": version},
			"widgets": []any{},
		}})
		if m := c.read(); m.Type != "registered" {
			t.Fatalf("register: %s %s", m.Type, m.Payload)
		}
		p, err := w.db.GetPeer(id)
		if err != nil || p == nil {
			t.Fatalf("device: %+v %v", p, err)
		}
		if manifest, _ := w.db.GetConfig("cdap_manifest_" + id); len(tags) > 0 && !strings.Contains(manifest, tags[0]) {
			t.Errorf("the stored manifest: %s", manifest)
		}
		c.conn.CloseNow()
		w.settle(t, 0)
		return p
	}
	state := func(p *db.Peer) string {
		return strings.Join([]string{p.DeviceType, p.Tags, p.LinkedPeerID, p.User, p.Version}, "|")
	}
	if got := state(register("plc-1", "scada", "PC1", "1", "line-1")); got != "scada|line-1|PC1|apikey:ga|1" {
		t.Errorf("a new device: %s", got)
	}
	if got := state(register("plc-1", "custom", "PC2", "2", "prod", "line-1")); got != "scada|line-1|PC1|apikey:ga|2" {
		t.Errorf("a known device: %s", got)
	}
	// One that enrolled without a type gets it from its manifest, no tags
	if err := w.db.UpsertPeer(&db.Peer{ID: "plc-2", DeviceType: "neodesk", User: "apikey:ga", Status: "OFFLINE"}); err != nil {
		t.Fatal(err)
	}
	if got := state(register("plc-2", "iot", "PC2", "1", "prod")); got != "iot|||apikey:ga|1" {
		t.Errorf("an enrolled device: %s", got)
	}
}
