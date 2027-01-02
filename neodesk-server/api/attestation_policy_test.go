package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// attestOrg makes an organization with these devices.
func attestOrg(t *testing.T, database db.Database, id string, devices ...string) {
	t.Helper()
	if err := database.CreateOrganization(&db.Organization{ID: id, Name: id, Slug: id}); err != nil {
		t.Fatal(err)
	}
	for _, device := range devices {
		if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: id, DeviceID: device}); err != nil {
			t.Fatal(err)
		}
	}
}

func setSecurityPolicy(t *testing.T, database db.Database, orgID, policy string) {
	t.Helper()
	if err := database.SetOrgSetting(orgID, "policy_security", policy); err != nil {
		t.Fatal(err)
	}
}

func storeAttest(t *testing.T, database db.Database, deviceID string, rec attestRecord) {
	t.Helper()
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SetConfig(attestConfigPrefix+deviceID, string(data)); err != nil {
		t.Fatal(err)
	}
}

func refuses(t *testing.T, database db.Database, deviceID string) bool {
	t.Helper()
	refused, err := NewDeviceProofs(database).RefusesSession(deviceID)
	if err != nil {
		t.Fatal(err)
	}
	return refused
}

// attestStates has one stored record per display status; "" is a device
// that never reported.
func attestStates(now time.Time) map[string]*attestRecord {
	fresh, old := now.Format(time.RFC3339), now.Add(-attestStaleAfter-time.Hour).Format(time.RFC3339)
	return map[string]*attestRecord{
		"":                        nil,
		attestStateNone:           {},
		attestStateReportedNoChip: {ChipPub: "chip", LastVerified: fresh, Status: attestStateVerified, ReportedNoChip: true},
		attestStateVerified:       {ChipPub: "chip", LastVerified: fresh, Status: attestStateVerified},
		attestStateStale:          {ChipPub: "chip", LastVerified: old, Status: attestStateVerified},
		attestStatePending:        {ChipPub: "chip", Status: attestStatePending},
		attestStateFailed:         {ChipPub: "chip", LastVerified: fresh, Status: attestStateFailed},
		attestStateChipChanged:    {ChipPub: "chip", LastVerified: fresh, Status: attestStateChipChanged},
		attestStateTwoComputers:   {ChipPub: "chip", LastVerified: fresh, Status: attestStateVerified, TwoComputers: true},
		attestStateRevoked:        {ChipPub: "chip", LastVerified: fresh, Status: attestStateVerified, Revoked: true},
	}
}

// Each switch counts the devices it is about before it is on, and Refuse
// sessions then refuses exactly the devices it counted: every one but the
// verified. Require a security chip alone refuses none.
func TestChipSwitchesCountAndRefuseTheSameDevices(t *testing.T) {
	database := testSetupDB(t)
	srv := attestServer(t, database)
	byStatus := map[string]string{}
	var devices []string
	for status, rec := range attestStates(time.Now().UTC()) {
		id, _ := registerDevice(t, database)
		if rec != nil {
			storeAttest(t, database, id, *rec)
			if got := attStatusOf(t, srv, id); got != status {
				t.Fatalf("the record for %q shows as %q", status, got)
			}
		}
		byStatus[status] = id
		devices = append(devices, id)
	}
	deleted, _ := registerDevice(t, database)
	elsewhere, _ := registerDevice(t, database)
	attestOrg(t, database, "org-chip", append(devices, deleted)...)
	if err := database.DeletePeer(deleted); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/org/org-chip/policy/lockout", nil)
	req.SetPathValue("id", "org-chip")
	rec := httptest.NewRecorder()
	srv.handleOrgPolicyLockout(rec, req)
	var count map[string]int
	if err := json.Unmarshal(rec.Body.Bytes(), &count); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("lockout: %d %s", rec.Code, rec.Body)
	}
	// never reported, none, reported_no_chip; and everything but verified
	if count["devices"] != 10 || count["chipless_devices"] != 3 || count["unverified_devices"] != 9 {
		t.Fatalf("lockout counts: %v", count)
	}

	for _, policy := range []string{"", "{}", `{"refuse_unverified_sessions":false}`, `{"require_security_chip":true}`} {
		setSecurityPolicy(t, database, "org-chip", policy)
		for status, id := range byStatus {
			if refuses(t, database, id) {
				t.Errorf("policy %q refuses a session to a device that is %q", policy, status)
			}
		}
	}
	setSecurityPolicy(t, database, "org-chip", `{"refuse_unverified_sessions":true}`)
	for status, id := range byStatus {
		if got, want := refuses(t, database, id), status != attestStateVerified; got != want {
			t.Errorf("refuse sessions on, device %q: refused %v, want %v", status, got, want)
		}
	}
	if refuses(t, database, elsewhere) {
		t.Error("a device of no organization was refused")
	}
}

// One of several organizations is enough, and a state that can't be read is
// an error, which every caller refuses on.
func TestRefuseSessionsOfSeveralOrganizationsAndUnreadableState(t *testing.T) {
	database := testSetupDB(t)
	id, _ := registerDevice(t, database)
	attestOrg(t, database, "org-open", id)
	attestOrg(t, database, "org-strict", id)
	setSecurityPolicy(t, database, "org-open", `{"refuse_unverified_sessions":false}`)
	setSecurityPolicy(t, database, "org-strict", `{"refuse_unverified_sessions":true}`)
	if !refuses(t, database, id) {
		t.Error("the strict organization's switch does not count beside another one's")
	}
	if err := database.SetConfig(attestConfigPrefix+id, "{broken"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewDeviceProofs(database).RefusesSession(id); err == nil {
		t.Error("an unreadable record was taken for an answer")
	}
	if err := NewDeviceProofs(database).RequireFreshProof(id); err != nil {
		t.Errorf("an unreadable record keeps the device from registering: %v", err)
	}
}

// A new registration takes the verified state away until the chip answers a
// challenge from after it; an answer to an older one changes nothing.
func TestNewRegistrationNeedsAFreshProof(t *testing.T) {
	srv, id, identity := newAttestFixture(t)
	chip := newSoftChip(t)
	attestOrg(t, srv.db, "org-fresh", id)
	setSecurityPolicy(t, srv.db, "org-fresh", `{"refuse_unverified_sessions":true}`)
	attReport(t, srv, id, identity, chip)
	if got := attProve(t, srv, id, identity, chip); got != attestStateVerified {
		t.Fatalf("first proof: %s", got)
	}
	if refuses(t, srv.db, id) {
		t.Fatal("a verified device was refused")
	}

	before, _ := attGetChallenge(t, srv, id)
	if err := NewDeviceProofs(srv.db).RequireFreshProof(id); err != nil {
		t.Fatal(err)
	}
	if got := attStatusOf(t, srv, id); got != attestStatePending || !refuses(t, srv.db, id) {
		t.Fatalf("after a new registration: %s, refused %v", got, refuses(t, srv.db, id))
	}
	if verified, status, _ := attAnswer(t, srv, id, identity, chip, before); verified || status != attestStatePending {
		t.Fatalf("a challenge from before the registration counted: %v %s", verified, status)
	}
	if got := attProve(t, srv, id, identity, chip); got != attestStateVerified || refuses(t, srv.db, id) {
		t.Fatalf("after the fresh proof: %s", got)
	}
}

// Enrolling an ID again and replacing its key are new registrations too. A
// device that never showed a chip gets no record out of it.
func TestEnrollmentAndKeyReplacementNeedAFreshProof(t *testing.T) {
	verified := attestRecord{ChipPub: "chip", LastVerified: time.Now().UTC().Format(time.RFC3339), Status: attestStateVerified}
	for name, register := range map[string]func(srv *Server, id string, key []byte) error{
		"enrollment": func(srv *Server, id string, key []byte) error {
			return srv.createPeerFromEnrollment(&EnrollmentRequest{DeviceID: id, UUID: "u-" + id}, "198.51.100.7", true, false)
		},
		"key replaced": func(srv *Server, id string, key []byte) error {
			return srv.replaceDeviceKey(id, base64.StdEncoding.EncodeToString(key))
		},
	} {
		srv, id, key := newAttestFixture(t)
		storeAttest(t, srv.db, id, verified)
		if err := register(srv, id, key); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := attStatusOf(t, srv, id); got != attestStatePending {
			t.Errorf("%s: %s, want pending", name, got)
		}
		plain, plainKey := registerDevice(t, srv.db)
		if err := register(srv, plain, plainKey); err != nil {
			t.Fatalf("%s without a chip: %v", name, err)
		}
		if value, _ := srv.db.GetConfig(attestConfigPrefix + plain); value != "" {
			t.Errorf("%s made a record for a device that never reported: %s", name, value)
		}
	}
}

// The interactive API routes refuse an unverified device with a reason, the
// device's detail says so for the console's tools, and the list marks the
// devices whose organization requires a chip.
func TestUnverifiedDeviceOnTheAPIRoutes(t *testing.T) {
	srv, id, _ := newAttestFixture(t)
	storeAttest(t, srv.db, id, attestRecord{})
	attestOrg(t, srv.db, "org-api", id)
	open := srv.unblocked("id", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	call := func(handler http.HandlerFunc) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		handler(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	marked := func() any {
		t.Helper()
		_, out := call(srv.handleListAttestations)
		return out["records"].([]any)[0].(map[string]any)["chip_required"]
	}
	if code, _ := call(open); code != http.StatusTeapot || marked() != nil {
		t.Fatalf("without a switch: %d, marked %v", code, marked())
	}
	setSecurityPolicy(t, srv.db, "org-api", `{"require_security_chip":true,"refuse_unverified_sessions":true}`)
	if code, out := call(open); code != http.StatusConflict || out["error"] != "device_not_verified" {
		t.Errorf("refuse sessions on: %d %v", code, out)
	}
	if _, out := call(srv.handleGetPeer); out["unverified_refused"] != true {
		t.Errorf("the device's detail doesn't say it is refused: %v", out)
	}
	if marked() != true {
		t.Error("a device without a chip isn't marked where one is required")
	}
}
