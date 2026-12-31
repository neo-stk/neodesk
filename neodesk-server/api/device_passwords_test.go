package api

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/devicevault"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"golang.org/x/crypto/curve25519"
	"golang.org/x/crypto/nacl/box"
)

// devicePasswordTestPassword is made up and opens nothing.
const devicePasswordTestPassword = "Made-Up-Device-Pass-ä€"

// deviceBoxKeys are the X25519 keys libsodium makes from a device's
// Ed25519 key pair.
func deviceBoxKeys(t *testing.T, priv ed25519.PrivateKey) (pub, sec [32]byte) {
	t.Helper()
	h := sha512.Sum512(priv.Seed())
	copy(sec[:], h[:32])
	sec[0] &= 248
	sec[31] &= 127
	sec[31] |= 64
	out, err := curve25519.X25519(sec[:], curve25519.Basepoint)
	if err != nil {
		t.Fatal(err)
	}
	copy(pub[:], out)
	return pub, sec
}

// eventLog collects the audit entries the API hands to the console.
type eventLog struct {
	mu     sync.Mutex
	events []DevicePasswordEvent
}

func (l *eventLog) add(e DevicePasswordEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *eventLog) actions() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, e := range l.events {
		out = append(out, e.Action)
	}
	return strings.Join(out, ",")
}

func markCapable(t *testing.T, srv *Server, deviceID string) {
	t.Helper()
	payload, _ := json.Marshal(verifiedDeviceIdentity{ProductSKU: "neodesk-desktop", Capabilities: []string{devicevault.PasswordCapability}})
	srv.saveTelemetrySnapshot(deviceID, db.VerifiedIdentityKind, "", "ok", "", payload)
}

// TestDevicePasswordReachesTheDeviceAsItsHashOnly: a password set from
// the console goes out only in the sealed answer to a verified heartbeat,
// sealed once more to the device's key, as the salted hash with the
// device's ID and the serial; a plain heartbeat gets nothing. The
// device's report of applied stops the push and is audited; changed is
// audited and the password no longer answers a login.
func TestDevicePasswordReachesTheDeviceAsItsHashOnly(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, responsePriv := newConnectionModeFixture(t)
	if err := srv.InitDeviceVault(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	events := &eventLog{}
	srv.SetDevicePasswordEvents(events.add)
	identity := desktopIdentity(deviceID, deviceUUID, "normal")
	identity["capabilities"] = []string{"connection-mode.remote-control", devicevault.PasswordCapability}
	opened := openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, devicePriv, 1, identity, responsePub)), responsePriv)
	if _, ok := opened["device_password"]; ok {
		t.Fatal("a push before any password was set")
	}
	if got := srv.devicePasswordClient(deviceID); got != devicePasswordClientCapable {
		t.Fatalf("client %q after the capability", got)
	}

	row, err := srv.storeDevicePassword(deviceID, devicePasswordTestPassword, devicePasswordTyped, devicePasswordManual, "boss")
	if err != nil {
		t.Fatal(err)
	}

	if raw := plainHeartbeat(t, srv, map[string]any{"id": deviceID, "uuid": deviceUUID}); bytes.Contains(raw, []byte("device_password")) {
		t.Fatalf("a plain heartbeat got the push: %s", raw)
	}

	opened = openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, devicePriv, 2, identity, responsePub)), responsePriv)
	push, ok := opened["device_password"].(map[string]any)
	if !ok {
		t.Fatalf("no push in the sealed answer: %#v", opened)
	}
	sealed, err := base64.StdEncoding.DecodeString(push["packet"].(string))
	if err != nil {
		t.Fatal(err)
	}
	xPub, xSec := deviceBoxKeys(t, devicePriv)
	inner, ok := box.OpenAnonymous(nil, sealed, &xPub, &xSec)
	if !ok {
		t.Fatal("the device does not open the packet")
	}
	if bytes.Contains(inner, []byte("Made-Up")) {
		t.Fatal("the packet holds the password")
	}
	var packet devicevault.PasswordPacket
	if err := json.Unmarshal(inner, &packet); err != nil {
		t.Fatal(err)
	}
	wantH1 := base64.StdEncoding.EncodeToString(devicevault.PasswordH1(devicePasswordTestPassword, row.Salt))
	if packet.V != 1 || packet.DeviceID != deviceID || packet.Op != "set" || packet.Salt != row.Salt || packet.H1 != wantH1 || packet.Serial != row.Serial {
		t.Fatalf("packet %+v, want salt %s serial %d", packet, row.Salt, row.Serial)
	}
	if len(row.Salt) != devicePasswordSaltLen || packet.NotAfter <= time.Now().Unix() {
		t.Fatalf("salt %q, not_after %d", row.Salt, packet.NotAfter)
	}
	_, otherPriv, _ := ed25519.GenerateKey(nil)
	oPub, oSec := deviceBoxKeys(t, otherPriv)
	if _, ok := box.OpenAnonymous(nil, sealed, &oPub, &oSec); ok {
		t.Fatal("another key opens the packet")
	}

	report := func(seq uint64, state, reason string) map[string]any {
		body := desktopIdentity(deviceID, deviceUUID, "normal")
		body["capabilities"] = identity["capabilities"]
		body["device_password"] = map[string]any{"serial": row.Serial, "state": state, "reason": reason}
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, devicePriv, seq, body, responsePub)), responsePriv)
	}
	opened = report(3, "applied", "")
	if _, ok := opened["device_password"]; ok {
		t.Fatal("still pushed after the device took it")
	}
	stored, _ := srv.db.GetDevicePassword(deviceID)
	if stored == nil || stored.State != db.DevicePasswordApplied || stored.AppliedAt == "" {
		t.Fatalf("after applied: %+v", stored)
	}
	report(4, "applied", "")
	if got := events.actions(); got != "device_password_applied" {
		t.Fatalf("events %q", got)
	}
	if _, found, _ := srv.devicePasswordFor(deviceID, row.Salt); !found {
		t.Fatal("the applied password does not answer")
	}
	report(5, "changed", "")
	if got := events.actions(); got != "device_password_applied,device_password_changed_at_device" {
		t.Fatalf("events %q", got)
	}
	if _, found, _ := srv.devicePasswordFor(deviceID, row.Salt); found {
		t.Fatal("a password changed at the device still answers")
	}
}

// TestDevicePasswordPlainHeartbeatReportIgnored: a report in a plain
// heartbeat changes nothing.
func TestDevicePasswordPlainHeartbeatReportIgnored(t *testing.T) {
	srv, deviceID, deviceUUID, _, _, _ := newConnectionModeFixture(t)
	if err := srv.InitDeviceVault(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	row, err := srv.storeDevicePassword(deviceID, devicePasswordTestPassword, devicePasswordTyped, devicePasswordManual, "boss")
	if err != nil {
		t.Fatal(err)
	}
	plainHeartbeat(t, srv, map[string]any{"id": deviceID, "uuid": deviceUUID, "device_password": map[string]any{"serial": row.Serial, "state": "applied"}})
	if stored, _ := srv.db.GetDevicePassword(deviceID); stored.State != db.DevicePasswordPending {
		t.Fatalf("a plain report changed the state: %+v", stored)
	}
}

// plainHeartbeat posts a heartbeat without the device's envelope and
// returns the answer.
func plainHeartbeat(t *testing.T, srv *Server, payload map[string]any) []byte {
	t.Helper()
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(body))
	req.RemoteAddr = "198.51.100.12:1234"
	rec := httptest.NewRecorder()
	srv.handleClientHeartbeat(rec, req)
	return rec.Body.Bytes()
}

var (
	pwAdmin    = Identity{Username: "pw_boss", Role: auth.RoleSuperAdmin, Actor: "pw_boss"}
	pwOperator = Identity{Username: "pw_op", Role: auth.RoleOperator, Actor: "pw_op"}
)

func devicePasswordServer(t *testing.T, database db.Database) *Server {
	t.Helper()
	srv := signinServer(t, database)
	for _, u := range []*db.User{
		{Username: pwAdmin.Username, PasswordHash: "hash", Role: pwAdmin.Role},
		{Username: pwOperator.Username, PasswordHash: "hash", Role: pwOperator.Role},
	} {
		if err := database.CreateUser(u); err != nil {
			t.Fatal(err)
		}
	}
	return srv
}

// TestDevicePasswordRoutes: only the permissions reach the routes; a typed
// password is checked and stored sealed, the answers never hold it; a
// generated one is not in the answer and Show reads it; the viewer's
// login answer comes from the console's password for the salt the device
// gave, also from the one before while the device has not taken the new
// one; Remove asks a capable device to clear it and forgets it for a
// stock client. On SQLite and PostgreSQL.
func TestDevicePasswordRoutes(t *testing.T) {
	storetest.Each(t, func(t *testing.T, sdb *store.DB) {
		database := storetest.GoServer(t, sdb)
		srv := devicePasswordServer(t, database)
		markCapable(t, srv, "SIGNPEER1")

		for _, c := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/peers/SIGNPEER1/device-password", ""},
			{http.MethodPut, "/api/peers/SIGNPEER1/device-password", `{"generate":true}`},
			{http.MethodDelete, "/api/peers/SIGNPEER1/device-password", ""},
			{http.MethodPost, "/api/peers/SIGNPEER1/device-password/reveal", ""},
			{http.MethodPost, "/api/device-passwords/bulk", `{"target_type":"device","target_id":"SIGNPEER1","mode":"generate"}`},
			{http.MethodPut, "/api/device-password-policies", `{"target_type":"device","target_id":"SIGNPEER1","generate":true}`},
			{http.MethodPost, "/api/device-password/answer", `{"id":"SIGNPEER1","salt":"s","challenge":"c"}`},
		} {
			if status, body := callAs(t, srv, pwOperator, c.method, c.path, c.body); status != http.StatusForbidden {
				t.Errorf("operator %s %s: %d %s", c.method, c.path, status, body)
			}
		}

		status, body := callAs(t, srv, pwAdmin, http.MethodGet, "/api/peers/SIGNPEER1/device-password", "")
		if status != http.StatusOK || !strings.Contains(body, `"set":false`) || !strings.Contains(body, `"client":"capable"`) {
			t.Fatalf("status before: %d %s", status, body)
		}
		for _, bad := range []string{`{"password":"short"}`, `{"password":" spaced-out "}`, `{"password":"x","generate":true}`, `{}`} {
			if status, body := callAs(t, srv, pwAdmin, http.MethodPut, "/api/peers/SIGNPEER1/device-password", bad); status != http.StatusBadRequest {
				t.Errorf("%s: %d %s", bad, status, body)
			}
		}
		status, body = callAs(t, srv, pwAdmin, http.MethodPut, "/api/peers/SIGNPEER1/device-password", `{"password":"`+devicePasswordTestPassword+`"}`)
		if status != http.StatusOK || !strings.Contains(body, `"state":"pending"`) || !strings.Contains(body, `"set_by":"pw_boss"`) || strings.Contains(body, "Made-Up") {
			t.Fatalf("set: %d %s", status, body)
		}
		first, _ := database.GetDevicePassword("SIGNPEER1")
		if first == nil || strings.Contains(first.Cipher, "Made-Up") || first.Source != devicePasswordTyped {
			t.Fatalf("row: %+v", first)
		}

		answer := func(salt string) (int, string) {
			return callAs(t, srv, pwAdmin, http.MethodPost, "/api/peers/SIGNPEER1/connect-password/answer", `{"salt":"`+salt+`","challenge":"ch4ll"}`)
		}
		want := base64.StdEncoding.EncodeToString(devicevault.LoginAnswer(devicePasswordTestPassword, first.Salt, "ch4ll"))
		if status, body := answer(first.Salt); status != http.StatusOK || !strings.Contains(body, want) || !strings.Contains(body, `"source":"device_password"`) {
			t.Fatalf("answer: %d %s, want %s", status, body, want)
		}
		if status, body := answer("another-salt"); status != http.StatusNotFound {
			t.Fatalf("answer for another salt: %d %s", status, body)
		}
		if status, _ := callAs(t, srv, pwOperator, http.MethodPost, "/api/peers/SIGNPEER1/connect-password/answer", `{"salt":"`+first.Salt+`","challenge":"ch4ll"}`); status == http.StatusOK {
			t.Fatal("an account without Use device passwords got the answer")
		}
		if status, body := callAs(t, srv, pwAdmin, http.MethodPost, "/api/device-password/answer", `{"id":"SIGNPEER1","salt":"`+first.Salt+`","challenge":"ch4ll"}`); status != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("desktop answer: %d %s", status, body)
		}

		if _, changed, err := database.AckDevicePassword("SIGNPEER1", first.Serial, db.DevicePasswordApplied, "", "t"); err != nil || !changed {
			t.Fatal(err)
		}
		status, body = callAs(t, srv, pwAdmin, http.MethodPut, "/api/peers/SIGNPEER1/device-password", `{"generate":true}`)
		if status != http.StatusOK || strings.Contains(body, `"password"`) || !strings.Contains(body, `"source":"generated"`) {
			t.Fatalf("generate: %d %s", status, body)
		}
		second, _ := database.GetDevicePassword("SIGNPEER1")
		if second.PrevSalt != first.Salt || second.Serial <= first.Serial {
			t.Fatalf("the password before is not kept: %+v", second)
		}
		if status, body := answer(first.Salt); status != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("the device still has the first one, answer: %d %s", status, body)
		}
		status, body = callAs(t, srv, pwAdmin, http.MethodPost, "/api/peers/SIGNPEER1/device-password/reveal", "")
		var shown struct {
			Password string `json:"password"`
		}
		if err := json.Unmarshal([]byte(body), &shown); err != nil || status != http.StatusOK || len(shown.Password) != 19 || strings.Count(shown.Password, "-") != 3 {
			t.Fatalf("reveal: %d %s", status, body)
		}
		wantSecond := base64.StdEncoding.EncodeToString(devicevault.LoginAnswer(shown.Password, second.Salt, "ch4ll"))
		if status, body := answer(second.Salt); status != http.StatusOK || !strings.Contains(body, wantSecond) {
			t.Fatalf("answer with the new one: %d %s", status, body)
		}

		status, body = callAs(t, srv, pwAdmin, http.MethodDelete, "/api/peers/SIGNPEER1/device-password", "")
		if status != http.StatusOK || !strings.Contains(body, `"op":"clear"`) {
			t.Fatalf("remove: %d %s", status, body)
		}
		if status, _ := callAs(t, srv, pwAdmin, http.MethodPost, "/api/peers/SIGNPEER1/device-password/reveal", ""); status != http.StatusNotFound {
			t.Fatalf("reveal after remove: %d", status)
		}

		// SIGNPEER2 never said it takes passwords: a stock client
		status, body = callAs(t, srv, pwAdmin, http.MethodGet, "/api/peers/SIGNPEER2/device-password", "")
		if !strings.Contains(body, `"client":"stock"`) {
			t.Fatalf("stock client: %d %s", status, body)
		}
		// It can't take one, so a set or a generate is refused instead of
		// waiting for it forever (#615)
		for _, set := range []string{`{"password":"` + devicePasswordTestPassword + `"}`, `{"generate":true}`} {
			if status, body := callAs(t, srv, pwAdmin, http.MethodPut, "/api/peers/SIGNPEER2/device-password", set); status != http.StatusConflict || !strings.Contains(body, `"error":"stock_client"`) {
				t.Fatalf("set for a stock client: %d %s", status, body)
			}
		}
		if row, _ := database.GetDevicePassword("SIGNPEER2"); row != nil {
			t.Fatalf("a stock client's password was stored: %+v", row)
		}
		// One stored before (by an older server) is forgotten on removal
		if _, err := srv.storeDevicePassword("SIGNPEER2", devicePasswordTestPassword, devicePasswordTyped, devicePasswordManual, "t"); err != nil {
			t.Fatal(err)
		}
		if status, body := callAs(t, srv, pwAdmin, http.MethodDelete, "/api/peers/SIGNPEER2/device-password", ""); status != http.StatusOK || !strings.Contains(body, `"set":false`) {
			t.Fatalf("remove for a stock client: %d %s", status, body)
		}
		if row, _ := database.GetDevicePassword("SIGNPEER2"); row != nil {
			t.Fatalf("a stock client's password was not forgotten: %+v", row)
		}
	})
}

// TestDevicePasswordBulkAndPolicies: a bulk set on an organization gives
// every device in it that can take passwords its own generated one and
// counts stock clients; a policy generates for capable devices without
// one, changes a password on schedule and after a session ended, and
// leaves a password changed at the device alone.
func TestDevicePasswordBulkAndPolicies(t *testing.T) {
	storetest.Each(t, func(t *testing.T, sdb *store.DB) {
		database := storetest.GoServer(t, sdb)
		srv := devicePasswordServer(t, database)
		events := &eventLog{}
		srv.SetDevicePasswordEvents(events.add)
		if err := database.CreateOrganization(&db.Organization{ID: "org-pw", Name: "Org", Slug: "org-pw", Settings: "{}"}); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"SIGNPEER1", "SIGNPEER2"} {
			if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-pw", DeviceID: id}); err != nil {
				t.Fatal(err)
			}
		}
		markCapable(t, srv, "SIGNPEER1")
		status, body := callAs(t, srv, pwAdmin, http.MethodPost, "/api/device-passwords/bulk", `{"target_type":"org","target_id":"org-pw","mode":"generate"}`)
		if status != http.StatusOK || !strings.Contains(body, `"set":1`) || !strings.Contains(body, `"stock":1`) || strings.Contains(body, "password\"") {
			t.Fatalf("bulk: %d %s", status, body)
		}
		if row, _ := database.GetDevicePassword("SIGNPEER1"); row == nil || row.Source != devicePasswordGenerated {
			t.Fatalf("bulk row: %+v", row)
		}
		if _, err := database.DeleteDevicePassword("SIGNPEER1"); err != nil {
			t.Fatal(err)
		}

		status, body = callAs(t, srv, pwAdmin, http.MethodPut, "/api/device-password-policies", `{"target_type":"org","target_id":"org-pw","generate":true,"rotate_days":7,"rotate_after_session":true}`)
		if status != http.StatusOK || !strings.Contains(body, `"rotate_days":7`) {
			t.Fatalf("policy: %d %s", status, body)
		}
		if n := srv.applyDevicePasswordPolicies(); n != 1 {
			t.Fatalf("the policy set %d passwords, want 1 (the capable device)", n)
		}
		row, _ := database.GetDevicePassword("SIGNPEER1")
		if row == nil || row.Reason != devicePasswordPolicy {
			t.Fatalf("generated by policy: %+v", row)
		}
		if n := srv.applyDevicePasswordPolicies(); n != 0 {
			t.Fatalf("a second round set %d", n)
		}
		// After a session: only once the device took it
		if _, err := database.StartPeerConnectionSession(&db.PeerConnectionSession{HostID: "SIGNPEER1", PeerID: "V", Transport: "relay", RelayUUID: "r-pw", StartedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
			t.Fatal(err)
		}
		if err := database.EndPeerConnectionSessionByRelay("r-pw"); err != nil {
			t.Fatal(err)
		}
		row.SetAt = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
		if err := database.SaveDevicePassword(row); err != nil {
			t.Fatal(err)
		}
		if n := srv.applyDevicePasswordPolicies(); n != 0 {
			t.Fatalf("changed after a session before the device took it: %d", n)
		}
		if _, _, err := database.AckDevicePassword("SIGNPEER1", row.Serial, db.DevicePasswordApplied, "", "t"); err != nil {
			t.Fatal(err)
		}
		if n := srv.applyDevicePasswordPolicies(); n != 1 {
			t.Fatalf("not changed after the session: %d", n)
		}
		row, _ = database.GetDevicePassword("SIGNPEER1")
		if row.Reason != devicePasswordAfterSession {
			t.Fatalf("reason %q", row.Reason)
		}
		// On schedule
		row.SetAt = time.Now().UTC().Add(-8 * 24 * time.Hour).Format(time.RFC3339)
		if err := database.SaveDevicePassword(row); err != nil {
			t.Fatal(err)
		}
		if n := srv.applyDevicePasswordPolicies(); n != 1 {
			t.Fatalf("not changed on schedule: %d", n)
		}
		row, _ = database.GetDevicePassword("SIGNPEER1")
		if row.Reason != devicePasswordSchedule {
			t.Fatalf("reason %q", row.Reason)
		}
		// Changed at the device: left alone
		row.State = db.DevicePasswordChanged
		row.SetAt = time.Now().UTC().Add(-30 * 24 * time.Hour).Format(time.RFC3339)
		if err := database.SaveDevicePassword(row); err != nil {
			t.Fatal(err)
		}
		if n := srv.applyDevicePasswordPolicies(); n != 0 {
			t.Fatalf("a password changed at the device was replaced: %d", n)
		}
		if got := events.actions(); got != "device_password_rotated,device_password_rotated,device_password_rotated" {
			t.Fatalf("events %q", got)
		}
		// A device's own policy wins over its organization's
		status, _ = callAs(t, srv, pwAdmin, http.MethodPut, "/api/device-password-policies", `{"target_type":"device","target_id":"SIGNPEER1","rotate_days":30}`)
		if status != http.StatusOK {
			t.Fatal(status)
		}
		p, _ := srv.effectiveDevicePasswordPolicy("SIGNPEER1")
		if p == nil || p.TargetType != "device" || p.Generate || p.RotateAfterSession {
			t.Fatalf("effective: %+v", p)
		}
		status, body = callAs(t, srv, pwAdmin, http.MethodPut, "/api/device-password-policies", `{"target_type":"device","target_id":"SIGNPEER1"}`)
		if status != http.StatusOK || !strings.Contains(body, `"policy":null`) {
			t.Fatalf("an empty policy is deleted: %d %s", status, body)
		}
		if status, _ := callAs(t, srv, pwAdmin, http.MethodPut, "/api/device-password-policies", `{"target_type":"org","target_id":"org-pw","rotate_days":400}`); status != http.StatusBadRequest {
			t.Fatalf("400 days: %d", status)
		}
	})
}
