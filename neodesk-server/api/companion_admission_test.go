package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
)

// admission asks for an admission of a quick support session as the
// console does.
func admission(t *testing.T, srv *Server) string {
	t.Helper()
	status, raw := asConsole(t, srv, http.MethodPost, "/api/onboard/admissions", `{"session":"0123456789abcdef"}`)
	var out struct {
		Success   bool   `json:"success"`
		Admission string `json:"admission"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || status != http.StatusOK || !out.Success || len(out.Admission) != companionAdmissionLen {
		t.Fatalf("admission: %d %s", status, raw)
	}
	end, err := time.Parse(time.RFC3339, out.ExpiresAt)
	if err != nil || end.Sub(srv.clock()) > CompanionAdmissionLifetime || end.Sub(srv.clock()) < CompanionAdmissionLifetime-time.Minute {
		t.Fatalf("admission ends at %q, want 24 hours from now", out.ExpiresAt)
	}
	return out.Admission
}

// An admission admits one device in managed and locked mode without a join
// request, and no second one.
func TestQuickSupportAdmissionAdmitsOnce(t *testing.T) {
	for _, mode := range []string{config.EnrollmentModeManaged, config.EnrollmentModeLocked} {
		t.Run(mode, func(t *testing.T) {
			placementStores(t, mode, func(t *testing.T, f *placementFixture) {
				secret := admission(t, f.srv)
				first := f.register(t, map[string]any{"device_id": "ADMIT0001", "admission": secret})
				if first.Status != "approved" || first.DeviceToken == "" {
					t.Fatalf("first device: %+v, want approved with a device token", first)
				}
				if p, _ := f.srv.db.GetPeer("ADMIT0001"); p == nil {
					t.Fatal("the admitted device has no peer row")
				}
				if got := f.folderOf(t, "ADMIT0001"); got != 0 {
					t.Errorf("admitted device is in folder %d, want none", got)
				}
				second := f.register(t, map[string]any{"device_id": "ADMIT0002", "admission": secret})
				if second.Status != "rejected" || second.Error != "admission_rejected" {
					t.Fatalf("second device: %+v, want admission_rejected", second)
				}
				if p, _ := f.srv.db.GetPeer("ADMIT0002"); p != nil {
					t.Fatal("a used admission admitted a second device")
				}
			})
		})
	}
}

// An admission whose 24 hours are up admits nothing, and an unknown one
// neither; a device without one still waits for approval.
func TestQuickSupportAdmissionExpires(t *testing.T) {
	placementStores(t, config.EnrollmentModeManaged, func(t *testing.T, f *placementFixture) {
		now := time.Now()
		f.srv.admissionNow = func() time.Time { return now }
		secret := admission(t, f.srv)
		now = now.Add(CompanionAdmissionLifetime + time.Second)
		late := f.register(t, map[string]any{"device_id": "ADMIT0003", "admission": secret})
		if late.Status != "rejected" || late.Error != "admission_rejected" {
			t.Fatalf("expired admission: %+v, want admission_rejected", late)
		}
		unknown := f.register(t, map[string]any{"device_id": "ADMIT0004", "admission": "0123456789abcdef0123456789abcdef0123456789abcdef"})
		if unknown.Status != "rejected" {
			t.Fatalf("unknown admission: %+v, want rejected", unknown)
		}
		if waiting := f.register(t, map[string]any{"device_id": "ADMIT0005"}); waiting.Status != "pending" {
			t.Fatalf("no admission: %+v, want pending", waiting)
		}
		// Making a new admission drops the expired ones
		admission(t, f.srv)
		rows, err := f.srv.db.ListConfigByPrefix(companionAdmissionPrefix)
		if err != nil || len(rows) != 1 {
			t.Fatalf("stored admissions after the prune: %d %v, want only the new one", len(rows), err)
		}
	})
}

// Admissions come only from the console in the same process.
func TestQuickSupportAdmissionIsInProcessOnly(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	srv := onboardServer(database)
	req := httptest.NewRequest(http.MethodPost, "/api/onboard/admissions", strings.NewReader(`{"session":"0123456789abcdef"}`))
	req.RemoteAddr = "127.0.0.1:5000"
	rec := httptest.NewRecorder()
	srv.mux.get(srv).ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("from the listener: %d %s, want 404", rec.Code, rec.Body.String())
	}
	if rows, _ := srv.db.ListConfigByPrefix(companionAdmissionPrefix); len(rows) != 0 {
		t.Fatal("a listener request made an admission")
	}
}

// A computer the ID server queued when it checked in leaves the queue once
// the admission of its quick support session admits it.
func TestQuickSupportAdmissionClosesTheQueuedRequest(t *testing.T) {
	placementStores(t, config.EnrollmentModeManaged, func(t *testing.T, f *placementFixture) {
		secret := admission(t, f.srv)
		queueLikeTheIDServer(t, f.srv, "ADMITQ001", "machine-ADMITQ001")
		if got := f.register(t, map[string]any{"device_id": "ADMITQ001", "admission": secret}); got.Status != "approved" {
			t.Fatalf("register: %+v", got)
		}
		assertRequestClosedBy(t, f.srv, "ADMITQ001", "quick_support:0123456789abcdef")
	})
}

// An admission doesn't take the ID of another computer that waits for
// approval. That one goes on waiting, and the admission stays good for a free
// ID.
func TestQuickSupportAdmissionLeavesAnotherComputersRequestAlone(t *testing.T) {
	placementStores(t, config.EnrollmentModeManaged, func(t *testing.T, f *placementFixture) {
		secret := admission(t, f.srv)
		queueLikeTheIDServer(t, f.srv, "ADMITW001", "another-machine")
		if got := f.register(t, map[string]any{"device_id": "ADMITW001", "admission": secret}); got.Status != "rejected" || got.Error != enrollmentIDTaken {
			t.Fatalf("under the ID of a computer that waits: %+v", got)
		}
		if waiting, err := f.srv.db.GetConfig(pendingDevicePrefix + "ADMITW001"); err != nil || waiting == "" {
			t.Errorf("the request of the other computer: %s %v", waiting, err)
		}
		if p, err := f.srv.db.GetPeer("ADMITW001"); err != nil || p != nil {
			t.Errorf("the device is there: %+v %v", p, err)
		}
		if got := f.register(t, map[string]any{"device_id": "ADMITW002", "admission": secret}); got.Status != "approved" {
			t.Errorf("under a free ID: %+v, want approved", got)
		}
	})
}

// An admission a server made before the rename, kept under
// receiver_admission_<hash>, still admits its one device, and the prune
// drops old ones whose time is up.
func TestQuickSupportAdmissionFromBeforeTheRenameAdmits(t *testing.T) {
	placementStores(t, config.EnrollmentModeManaged, func(t *testing.T, f *placementFixture) {
		secret := "00112233445566778899aabbccddeeff0011223344556677"
		end := f.srv.clock().Add(time.Hour).UTC().Format(time.RFC3339)
		if err := f.srv.db.SetConfig("receiver_admission_"+hashToken(secret), `{"session":"0123456789abcdef","expires_at":"`+end+`"}`); err != nil {
			t.Fatal(err)
		}
		stale := "ffeeddccbbaa99887766554433221100ffeeddccbbaa9988"
		past := f.srv.clock().Add(-time.Hour).UTC().Format(time.RFC3339)
		if err := f.srv.db.SetConfig("receiver_admission_"+hashToken(stale), `{"session":"0123456789abcdef","expires_at":"`+past+`"}`); err != nil {
			t.Fatal(err)
		}
		if got := f.register(t, map[string]any{"device_id": "ADMITOLD1", "admission": secret}); got.Status != "approved" {
			t.Fatalf("old admission: %+v, want approved", got)
		}
		if got := f.register(t, map[string]any{"device_id": "ADMITOLD2", "admission": secret}); got.Status != "rejected" {
			t.Fatalf("old admission used twice: %+v, want rejected", got)
		}
		admission(t, f.srv)
		if rows, _ := f.srv.db.ListConfigByPrefix("receiver_admission_"); len(rows) != 0 {
			t.Fatalf("%d admissions left under the old prefix, want the expired one pruned", len(rows))
		}
	})
}
