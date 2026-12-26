package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// adminPolicy is a policy as an admin saved it.
func adminPolicy(id string) *db.AccessPolicy {
	return &db.AccessPolicy{
		PeerID: id, UnattendedEnabled: true, ScheduleEnabled: true, ScheduleDays: "mon,tue,wed,thu,fri",
		ScheduleStartTime: "08:00", ScheduleEndTime: "18:00", ScheduleTimezone: "Europe/Berlin",
		AllowedOperators: "anna,ben", UpdatedBy: "admin", UpdatedAt: httpx.StoredTime("2026-11-01T10:00:00Z"),
	}
}

// TestDeviceSelfAccessPolicyKeepsTheAdminsPolicy: a device that says
// whether it keeps a local password changes only that marker. The
// admin's unattended switch, schedule, allowed operators and who saved
// them stay as they are, whatever the device sends for unattended_enabled.
func TestDeviceSelfAccessPolicyKeepsTheAdminsPolicy(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	const deviceID = "BD-SELF-KEEPS"
	if err := database.UpsertPeer(&db.Peer{ID: deviceID, Status: "ONLINE", DeviceType: "os_agent"}); err != nil {
		t.Fatal(err)
	}
	if err := database.SaveAccessPolicy(adminPolicy(deviceID)); err != nil {
		t.Fatal(err)
	}
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	token, err := srv.issueEnrollmentDeviceToken(deviceID)
	if err != nil {
		t.Fatal(err)
	}
	post := func(passwordSet, unattended bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"device_id": deviceID, "device_token": token, "password_set": passwordSet, "unattended_enabled": unattended})
		rec := httptest.NewRecorder()
		srv.handleDeviceSelfAccessPolicy(rec, httptest.NewRequest(http.MethodPost, "/api/devices/self/access-policy", bytes.NewReader(raw)))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("self route: %d %s", rec.Code, rec.Body.String())
		}
	}
	check := func(when string, passwordSet bool) {
		t.Helper()
		got, err := database.GetAccessPolicy(deviceID)
		if err != nil {
			t.Fatal(err)
		}
		want := adminPolicy(deviceID)
		if got.UnattendedEnabled != want.UnattendedEnabled || got.ScheduleEnabled != want.ScheduleEnabled || got.ScheduleDays != want.ScheduleDays ||
			got.ScheduleStartTime != want.ScheduleStartTime || got.ScheduleEndTime != want.ScheduleEndTime || got.ScheduleTimezone != want.ScheduleTimezone ||
			got.AllowedOperators != want.AllowedOperators || got.UpdatedBy != want.UpdatedBy {
			t.Errorf("%s: the admin's policy changed: %+v", when, got)
		}
		if got.PasswordSet != passwordSet {
			t.Errorf("%s: password_set %v, want %v", when, got.PasswordSet, passwordSet)
		}
	}
	post(true, false)
	check("after a device with a password", true)
	post(false, false)
	check("after a device without a password", false)

	// A device without a policy that keeps no password gets none; one
	// with a password gets a policy that only carries the marker
	const bare = "BD-SELF-BARE"
	if err := database.UpsertPeer(&db.Peer{ID: bare, Status: "ONLINE", DeviceType: "os_agent"}); err != nil {
		t.Fatal(err)
	}
	if err := database.SetAccessPolicyPasswordMarker(bare, false); err != nil {
		t.Fatal(err)
	}
	if p, err := database.GetAccessPolicy(bare); err == nil {
		t.Fatalf("a device without a password got a policy: %+v", p)
	} else if !db.IsNoRows(err) {
		t.Fatalf("no policy must be no rows: %v", err)
	}
	if err := database.SetAccessPolicyPasswordMarker(bare, true); err != nil {
		t.Fatal(err)
	}
	if p, err := database.GetAccessPolicy(bare); err != nil || !p.PasswordSet || p.UnattendedEnabled || p.ScheduleEnabled {
		t.Fatalf("marker only: %+v %v", p, err)
	}
}

// TestSaveAccessPolicyRecordsTheAccountAndTime: the admin's save stores
// the account that saved it and when, not the caller's address, and
// refuses a time zone the caller check does not know.
func TestSaveAccessPolicyRecordsTheAccountAndTime(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	const deviceID = "BD-ADMIN-PUT"
	if err := database.UpsertPeer(&db.Peer{ID: deviceID, Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	put := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/api/peers/"+deviceID+"/access-policy", bytes.NewBufferString(body))
		req.SetPathValue("id", deviceID)
		req.RemoteAddr = "203.0.113.9:4444"
		req = req.WithContext(context.WithValue(req.Context(), ctxKeyUsername, "alice"))
		rec := httptest.NewRecorder()
		srv.handleSaveAccessPolicy(rec, req)
		return rec
	}
	before := time.Now().UTC().Add(-time.Second)
	rec := put(`{"unattended_enabled":true,"schedule_enabled":true,"schedule_days":"mon","schedule_start_time":"08:00","schedule_end_time":"18:00","schedule_timezone":"Europe/Berlin","allowed_operators":"anna"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	got, err := database.GetAccessPolicy(deviceID)
	if err != nil {
		t.Fatal(err)
	}
	if got.UpdatedBy != "alice" {
		t.Errorf("updated_by %q, want the account alice", got.UpdatedBy)
	}
	at := got.UpdatedAt.Time
	if at.Before(before.Truncate(time.Second)) {
		t.Errorf("updated_at %q (%v), want the time of the save", got.UpdatedAt, err)
	}

	for _, tz := range []string{"Europe/Atlantis", "Local", "+01:00"} {
		rec = put(`{"unattended_enabled":true,"schedule_enabled":true,"schedule_days":"mon","schedule_start_time":"08:00","schedule_end_time":"18:00","schedule_timezone":"` + tz + `"}`)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("time zone %q: %d %s, want 400", tz, rec.Code, rec.Body.String())
		}
	}
	if got, _ := database.GetAccessPolicy(deviceID); got.ScheduleTimezone != "Europe/Berlin" {
		t.Errorf("a refused save changed the time zone to %q", got.ScheduleTimezone)
	}
}

// TestAccessPolicyOnlyInTheSealedHeartbeat: the plain heartbeat answer
// carries no access policy; the sealed one carries all of it, with the
// days and the operators as lists, and the defaults for a device without
// a policy.
func TestAccessPolicyOnlyInTheSealedHeartbeat(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	if err := srv.db.SaveAccessPolicy(adminPolicy(deviceID)); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.SetAccessPolicyPasswordMarker(deviceID, true); err != nil {
		t.Fatal(err)
	}

	// Plain: an unsealed heartbeat of the same device
	raw, _ := json.Marshal(map[string]any{"id": deviceID, "uuid": deviceUUID})
	req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(raw))
	req.RemoteAddr = "198.51.100.10:1234"
	rec := httptest.NewRecorder()
	srv.handleClientHeartbeat(rec, req)
	if bytes.Contains(rec.Body.Bytes(), []byte("access_policy")) {
		t.Fatalf("the plain answer carries the access policy: %s", rec.Body.String())
	}

	sealed := openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
		sealClientHeartbeat(t, srv, deviceID, priv, 1, desktopIdentity(deviceID, deviceUUID, "normal"), responsePub)), responsePriv)
	got, _ := json.Marshal(sealed["access_policy"])
	want := `{"allowed_operators":["anna","ben"],"password_set":true,"schedule_days":["mon","tue","wed","thu","fri"],"schedule_enabled":true,"schedule_end":"18:00","schedule_start":"08:00","schedule_timezone":"Europe/Berlin","unattended_enabled":true}`
	if string(got) != want {
		t.Fatalf("sealed access_policy\n got %s\nwant %s", got, want)
	}

	if err := srv.db.DeleteAccessPolicy(deviceID); err != nil {
		t.Fatal(err)
	}
	sealed = openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
		sealClientHeartbeat(t, srv, deviceID, priv, 2, desktopIdentity(deviceID, deviceUUID, "normal"), responsePub)), responsePriv)
	got, _ = json.Marshal(sealed["access_policy"])
	want = `{"allowed_operators":[],"password_set":false,"schedule_days":[],"schedule_enabled":false,"schedule_end":"","schedule_start":"","schedule_timezone":"","unattended_enabled":false}`
	if string(got) != want {
		t.Fatalf("sealed access_policy without a policy\n got %s\nwant %s", got, want)
	}
}

// TestGetAccessPolicyNamesTheOrganization: the policy read names the
// device's organization, with a policy and without one, so the console
// can read the organization's connection mode for the device.
func TestGetAccessPolicyNamesTheOrganization(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	for _, id := range []string{"BD-ORG-1", "BD-ORG-2", "BD-ORG-3"} {
		if err := database.UpsertPeer(&db.Peer{ID: id, Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.CreateOrganization(&db.Organization{ID: "org-ap", Name: "Org AP", Slug: "org-ap"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"BD-ORG-1", "BD-ORG-2"} {
		if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-ap", DeviceID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.SaveAccessPolicy(adminPolicy("BD-ORG-1")); err != nil {
		t.Fatal(err)
	}
	get := func(id string) map[string]any {
		req := httptest.NewRequest(http.MethodGet, "/api/peers/"+id+"/access-policy", nil)
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		srv.handleGetAccessPolicy(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: %d %s", id, rec.Code, rec.Body.String())
		}
		return out
	}
	if got := get("BD-ORG-1"); got["org_id"] != "org-ap" || got["unattended_enabled"] != true || got["schedule_timezone"] != "Europe/Berlin" {
		t.Errorf("with a policy: %v", got)
	}
	if got := get("BD-ORG-2"); got["org_id"] != "org-ap" || got["unattended_enabled"] != false {
		t.Errorf("without a policy: %v", got)
	}
	if got := get("BD-ORG-3"); got["org_id"] != "" {
		t.Errorf("without an organization: %v", got)
	}
	// A policy that can't be read is an error: with the defaults in the
	// form, the next save would replace it
	srv.db = failingReads{database, "access"}
	for _, id := range []string{"BD-ORG-1", "BD-ORG-2"} {
		req := httptest.NewRequest(http.MethodGet, "/api/peers/"+id+"/access-policy", nil)
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		srv.handleGetAccessPolicy(rec, req)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "unattended_enabled") {
			t.Errorf("%s with a failed read: %d %s, want 500 without a policy", id, rec.Code, rec.Body.String())
		}
	}
}

// TestUnattendedAccessOnlyInTheSealedHeartbeat: the sealed heartbeat
// answer tells the device whether anyone gets in without the person at
// the computer (#1017), from the organization's connection mode first and
// then the device's access policy row; the plain answer never says it.
func TestUnattendedAccessOnlyInTheSealedHeartbeat(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	raw, _ := json.Marshal(map[string]any{"id": deviceID, "uuid": deviceUUID})
	req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(raw))
	req.RemoteAddr = "198.51.100.10:1234"
	rec := httptest.NewRecorder()
	srv.handleClientHeartbeat(rec, req)
	if bytes.Contains(rec.Body.Bytes(), []byte("unattended_access")) {
		t.Fatalf("the plain answer carries unattended_access: %s", rec.Body.String())
	}

	seq := uint64(0)
	sealedAnswer := func() map[string]any {
		seq++
		return openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
			sealClientHeartbeat(t, srv, deviceID, priv, seq, desktopIdentity(deviceID, deviceUUID, "normal"), responsePub)), responsePriv)
	}
	sealed := func() any { return sealedAnswer()["unattended_access"] }
	check := func(what, want string) {
		t.Helper()
		if got := sealed(); got != want {
			t.Errorf("%s: unattended_access %v, want %q", what, got, want)
		}
	}
	setRow := func(on bool) {
		t.Helper()
		p := adminPolicy(deviceID)
		p.UnattendedEnabled = on
		if err := srv.db.SaveAccessPolicy(p); err != nil {
			t.Fatal(err)
		}
	}
	setMode := func(value string) {
		t.Helper()
		if err := srv.db.SetOrgSetting("org-ua", "policy_connection", value); err != nil {
			t.Fatal(err)
		}
	}

	check("no organization, no access policy", "none")
	// The device's own password report makes a row with unattended access
	// off; no administrator saved it, so it is no rule (#1017)
	if err := srv.db.SetAccessPolicyPasswordMarker(deviceID, true); err != nil {
		t.Fatal(err)
	}
	if p, err := srv.db.GetAccessPolicy(deviceID); err != nil || p.UnattendedEnabled {
		t.Fatalf("the marker made no row with unattended access off: %+v %v", p, err)
	}
	check("only the device's own password marker", "none")
	setRow(true)
	check("access policy on", "on")
	setRow(false)
	check("access policy off", "off")

	if err := srv.db.CreateOrganization(&db.Organization{ID: "org-ua", Name: "Org UA", Slug: "org-ua"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-ua", DeviceID: deviceID}); err != nil {
		t.Fatal(err)
	}
	setMode(`{"mode":"unattended"}`)
	check("unattended mode over the row off", "on")
	setRow(true)
	setMode(`{"mode":"ask_always"}`)
	check("ask_always over the row on", "off")
	setMode(`{"mode":"attended"}`)
	check("attended with the row on", "on")
	if err := srv.db.DeleteAccessPolicy(deviceID); err != nil {
		t.Fatal(err)
	}
	check("attended without a row", "off")
	setMode(`{"mode":7}`)
	check("a mode of another shape", "off")
	setMode(`not json`)
	check("a policy that is no JSON", "off")

	// A second organization: off in any of them wins, on needs none off
	setMode(`{"mode":"unattended"}`)
	if err := srv.db.CreateOrganization(&db.Organization{ID: "org-ub", Name: "Org UB", Slug: "org-ub"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-ub", DeviceID: deviceID}); err != nil {
		t.Fatal(err)
	}
	check("unattended in one organization, none in the other", "on")
	if err := srv.db.SetOrgSetting("org-ub", "policy_connection", `{"mode":"ask_always"}`); err != nil {
		t.Fatal(err)
	}
	check("unattended in one organization, ask_always in the other", "off")
	setMode(`{"mode":"ask_always"}`)
	if err := srv.db.SetOrgSetting("org-ub", "policy_connection", `{"mode":"unattended"}`); err != nil {
		t.Fatal(err)
	}
	check("the other way round", "off")

	// A database that can't be read: no decision, the device keeps its last
	real := srv.db
	for _, fail := range []string{"access", "orgs", "setting"} {
		srv.db = failingReads{Database: real, fail: fail}
		if got, present := sealedAnswer()["unattended_access"]; present {
			t.Errorf("%s can't be read: unattended_access %v, want none sent", fail, got)
		}
	}
	srv.db = real
	check("readable again", "off")
}

// failingReads is a database whose read of one kind fails.
type failingReads struct {
	db.Database
	fail string
}

var errReadFailed = errors.New("read failed")

func (f failingReads) GetAccessPolicy(id string) (*db.AccessPolicy, error) {
	if f.fail == "access" {
		return nil, errReadFailed
	}
	return f.Database.GetAccessPolicy(id)
}

func (f failingReads) DeviceMembershipsOf(id string) (db.DeviceMemberships, error) {
	if f.fail == "orgs" {
		return db.DeviceMemberships{}, errReadFailed
	}
	return f.Database.DeviceMembershipsOf(id)
}

func (f failingReads) GetOrgSetting(orgID, key string) (string, error) {
	if f.fail == "setting" {
		return "", errReadFailed
	}
	return f.Database.GetOrgSetting(orgID, key)
}

// TestHeadlessGetsNoUnattendedDecision: NeoDesk Headless is not under the
// rule (W108): its sealed answer says "none" even in an "Ask always"
// organization with its access rule off.
func TestHeadlessGetsNoUnattendedDecision(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	if err := srv.db.CreateOrganization(&db.Organization{ID: "org-hl", Name: "Org HL", Slug: "org-hl"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-hl", DeviceID: deviceID}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.SetOrgSetting("org-hl", "policy_connection", `{"mode":"ask_always"}`); err != nil {
		t.Fatal(err)
	}
	identity := desktopIdentity(deviceID, deviceUUID, "normal")
	identity["product_sku"] = headlessSKU
	var got any
	for seq := uint64(1); seq <= 2; seq++ {
		answer := openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
			sealClientHeartbeat(t, srv, deviceID, priv, seq, identity, responsePub)), responsePriv)
		got = answer["unattended_access"]
	}
	if got != "none" {
		t.Fatalf("Headless in an ask_always organization: unattended_access %v, want none", got)
	}
	if p, _ := srv.db.GetPeer(deviceID); p == nil || p.DeviceType != headlessSKU {
		t.Fatalf("the device is no Headless device: %+v", p)
	}
}

// TestHeadlessOnlyByTheVerifiedIdentity: a stored device type that says
// Headless (an enrolment request or an unverified heartbeat can write it)
// doesn't take a Desktop out of the rule; its verified identity decides.
func TestHeadlessOnlyByTheVerifiedIdentity(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	if err := srv.db.CreateOrganization(&db.Organization{ID: "org-hv", Name: "Org HV", Slug: "org-hv"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-hv", DeviceID: deviceID}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.SetOrgSetting("org-hv", "policy_connection", `{"mode":"ask_always"}`); err != nil {
		t.Fatal(err)
	}
	// A signed heartbeat of NeoDesk Desktop: its verified identity
	openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
		sealClientHeartbeat(t, srv, deviceID, priv, 1, desktopIdentity(deviceID, deviceUUID, "normal"), responsePub)), responsePriv)
	if err := srv.db.UpdatePeerFields(deviceID, map[string]string{"device_type": headlessSKU}); err != nil {
		t.Fatal(err)
	}
	if got, ok := srv.unattendedAccessWire(deviceID); !ok || got != "off" {
		t.Fatalf("a Desktop whose stored type says Headless: %q (%v), want off", got, ok)
	}
}
