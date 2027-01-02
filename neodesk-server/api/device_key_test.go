package api

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func deviceKey(t *testing.T) (string, []byte) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pub), pub
}

// rejoinWithKey redeems a join code for the reset lab computer with key.
func rejoinWithKey(t *testing.T, srv *Server, code, key string) (int, onboardAnswer) {
	t.Helper()
	return onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
		"code": code, "kind": "join",
		"device": map[string]any{"device_id": "289485454", "uuid": "machine-1", "hostname": "ndlab-win11", "platform": "windows", "public_key": key},
	})
}

// TestAResetComputerRejoinsOnceTheNewKeyIsApproved: a computer whose ID is
// enrolled with another key is refused with what to do, the invite is not
// spent, its new key waits for an administrator, and once approved the
// same invite lets it in (L334).
func TestAResetComputerRejoinsOnceTheNewKeyIsApproved(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		oldKey, _ := deviceKey(t)
		newJoin := newJoinKey(t)
		newKey := newJoin.b64
		newPK, _ := base64.StdEncoding.DecodeString(newKey)
		if status, out := rejoinWithKey(t, srv, makeOnboardCode(t, srv, map[string]any{"kind": "join"}).Code, oldKey); status != http.StatusOK {
			t.Fatalf("first join: %d %+v", status, out)
		}
		token, err := srv.issueEnrollmentDeviceToken("289485454")
		if err != nil {
			t.Fatal(err)
		}

		// Reset: the same machine and ID, a new key, a fresh invite
		code := makeOnboardCode(t, srv, map[string]any{"kind": "join"}).Code
		status, out := rejoinWithKey(t, srv, code, newKey)
		if status != http.StatusForbidden || out.Error != "device_refused" ||
			out.Message != "This computer's ID is already enrolled with another key. Ask your administrator to approve the new key or to delete the device in the console." {
			t.Fatalf("rejoin with a new key: %d %+v", status, out)
		}
		if status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/lookup", map[string]any{"code": code}); status != http.StatusOK || out.Record.UsesLeft != 1 {
			t.Fatalf("the refusal spent the invite: %d %+v", status, out)
		}
		status, raw := asConsole(t, srv, http.MethodGet, "/api/onboard/devices/289485454/key-request", "")
		if status != http.StatusOK || !strings.Contains(raw, `"hostname":"ndlab-win11"`) || !strings.Contains(raw, `"fingerprint":"`+keyFingerprint(newPK)+`"`) {
			t.Fatalf("key request: %d %s", status, raw)
		}
		// The signal server refuses the new key too (signal: refuseKey)
		if err := srv.db.SetConfig(keyRefusedNote+"289485454", "198.51.100.7"); err != nil {
			t.Fatal(err)
		}

		if status, raw := asConsole(t, srv, http.MethodPost, "/api/onboard/devices/289485454/key-request/approve", `{"key":"`+keyHash(newPK)+`","actor":"admin"}`); status != http.StatusOK {
			t.Fatalf("approve: %d %s", status, raw)
		}
		if bound, err := srv.loadNdMgmtPublicKey("289485454"); err != nil || !bytes.Equal(bound, newPK) {
			t.Errorf("the bound key is not the new one: %v", err)
		}
		if p, _ := srv.db.GetPeer("289485454"); p == nil || !bytes.Equal(p.PK, newPK) {
			t.Errorf("the signal server's key is not the new one: %+v", p)
		}
		if valid, _ := srv.db.ValidateToken(hashToken(token)); valid != nil {
			t.Error("the old key's device token still works")
		}
		if req := srv.loadDeviceKeyRequest("289485454"); req != nil {
			t.Error("the approved request is still there")
		}
		if srv.keyRefused("289485454") {
			t.Error("the approved key still counts as refused")
		}

		// The computer proves the new key with its join (a known ID)
		if status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
			"code": code, "kind": "join",
			"device": map[string]any{"device_id": "289485454", "uuid": "machine-1", "hostname": "ndlab-win11", "platform": "windows",
				"public_key": newKey, "proof": proofOf(newJoin, "289485454", joinPath, "rejoin", time.Now())},
		}); status != http.StatusOK || !out.Success {
			t.Fatalf("rejoin after the approval: %d %+v", status, out)
		}
	})
}

// keyHash is what an approval names a key by.
func keyHash(key []byte) string { return fmt.Sprintf("%x", sha256.Sum256(key)) }

// TestAnApprovalIsForTheKeyTheAdministratorSaw: the approval names the key
// by the hash of all of it. When another one waits by now, the old key stays, and
// the request says where the earlier one came from.
func TestAnApprovalIsForTheKeyTheAdministratorSaw(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		const request = "/api/onboard/devices/289485454/key-request"
		oldKey, oldPK := deviceKey(t)
		seenKey, seenPK := deviceKey(t)
		laterKey, laterPK := deviceKey(t)
		if status, out := rejoinWithKey(t, srv, makeOnboardCode(t, srv, map[string]any{"kind": "join"}).Code, oldKey); status != http.StatusOK {
			t.Fatalf("first join: %d %+v", status, out)
		}
		code := makeOnboardCode(t, srv, map[string]any{"kind": "join"}).Code
		rejoinWithKey(t, srv, code, seenKey)
		if _, raw := asConsole(t, srv, http.MethodGet, request, ""); !strings.Contains(raw, keyFingerprint(seenPK)) || !strings.Contains(raw, keyHash(seenPK)) || !strings.Contains(raw, `"earlier_ip":""`) {
			t.Errorf("the first request: %s", raw)
		}
		rejoinWithKey(t, srv, code, laterKey)
		rejoinWithKey(t, srv, code, laterKey)
		if _, raw := asConsole(t, srv, http.MethodGet, request, ""); !strings.Contains(raw, keyFingerprint(laterPK)) || strings.Contains(raw, `"earlier_ip":""`) {
			t.Errorf("the request that took its place: %s", raw)
		}
		for body, want := range map[string]int{
			`{}`: http.StatusBadRequest, `{"key":"` + keyFingerprint(laterPK) + `"}`: http.StatusBadRequest, `{"key":"` + keyHash(seenPK) + `"}`: http.StatusConflict,
		} {
			if status, raw := asConsole(t, srv, http.MethodPost, request+"/approve", body); status != want {
				t.Errorf("approve with %s: %d %s, want %d", body, status, raw, want)
			}
		}
		if p, _ := srv.db.GetPeer("289485454"); p == nil || !bytes.Equal(p.PK, oldPK) && len(p.PK) > 0 {
			t.Errorf("the device's key changed: %+v", p)
		}
		if bound, err := srv.loadNdMgmtPublicKey("289485454"); err != nil || !bytes.Equal(bound, oldPK) {
			t.Errorf("the bound key changed: %v", err)
		}
		if status, raw := asConsole(t, srv, http.MethodPost, request+"/approve", `{"key":"`+strings.ToUpper(keyHash(laterPK))+`"}`); status != http.StatusOK {
			t.Errorf("approve the key that waits: %d %s", status, raw)
		}
	})
}

// TestANewKeyNeedsAnInviteAndAnApproval: without a usable invite no key
// request is made, and a key nobody approved does not get in by
// registering (L334).
func TestANewKeyNeedsAnInviteAndAnApproval(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		oldKey, _ := deviceKey(t)
		attackerKey, _ := deviceKey(t)
		if status, out := rejoinWithKey(t, srv, makeOnboardCode(t, srv, map[string]any{"kind": "join"}).Code, oldKey); status != http.StatusOK {
			t.Fatalf("first join: %d %+v", status, out)
		}
		if status, _ := rejoinWithKey(t, srv, "AAAA-AAAA", attackerKey); status != http.StatusNotFound {
			t.Errorf("a wrong code: %d", status)
		}
		if req := srv.loadDeviceKeyRequest("289485454"); req != nil {
			t.Errorf("a wrong code left a key request: %+v", req)
		}
		if status, _ := asConsole(t, srv, http.MethodPost, "/api/onboard/devices/289485454/key-request/approve", `{}`); status != http.StatusNotFound {
			t.Errorf("approve without a request: %d", status)
		}
		body, _ := json.Marshal(map[string]any{"device_id": "289485454", "uuid": "machine-1", "public_key": attackerKey})
		rec := httptest.NewRecorder()
		srv.handleDeviceRegister(rec, httptest.NewRequest(http.MethodPost, "/api/devices/register", bytes.NewReader(body)))
		if rec.Code != http.StatusForbidden {
			t.Errorf("register with another key: %d %s", rec.Code, rec.Body.String())
		}
		if bound, _ := srv.loadNdMgmtPublicKey("289485454"); base64.StdEncoding.EncodeToString(bound) != oldKey {
			t.Error("the bound key changed")
		}
	})
}

// The audit entries of codes and keys name the account that acted and the
// device or the code it was about, with the address in the details; a
// computer that joins has no account and stands with its address.
func TestEntriesOfCodesAndKeysNameTheAccountAndTheDevice(t *testing.T) {
	srv := onboardServer(storetest.GoServer(t, storetest.Migrated(t)))
	auditLog := audit.NewLogger("")
	t.Cleanup(func() { auditLog.Close() })
	srv.SetAuditLogger(auditLog)
	alice := consoleBridge
	alice.Actor = "alice"
	as := func(method, path, body string) onboardAnswer {
		t.Helper()
		status, raw := callAs(t, srv, alice, method, path, body)
		var out onboardAnswer
		if err := json.Unmarshal([]byte(raw), &out); err != nil || status >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, status, raw)
		}
		return out
	}
	entry := func(action audit.Action, actor, target string) {
		t.Helper()
		events := auditLog.RecentByAction(action, 1)
		if len(events) != 1 || events[0].Actor != actor || events[0].Target != target || events[0].Details["ip"] != "127.0.0.1" {
			t.Errorf("%s: %+v, want it by %q about %q", action, events, actor, target)
		}
	}
	const device = "289485454"

	revoked := as(http.MethodPost, "/api/onboard/codes", `{"kind":"join","ttl_seconds":3600,"max_uses":1}`)
	entry("onboard_code_created", "alice", revoked.Record.ID)
	as(http.MethodDelete, "/api/onboard/codes/"+revoked.Record.ID, "")
	entry("onboard_code_revoked", "alice", revoked.Record.ID)

	oldKey, _ := deviceKey(t)
	if status, out := rejoinWithKey(t, srv, makeOnboardCode(t, srv, map[string]any{"kind": "join"}).Code, oldKey); status != http.StatusOK {
		t.Fatalf("join: %d %+v", status, out)
	}
	entry("device_enrolled", "127.0.0.1", device)
	entry("onboard_code_redeemed", "127.0.0.1", device)

	newKey, newPK := deviceKey(t)
	if status, out := rejoinWithKey(t, srv, makeOnboardCode(t, srv, map[string]any{"kind": "join"}).Code, newKey); status != http.StatusForbidden {
		t.Fatalf("join with a new key: %d %+v", status, out)
	}
	as(http.MethodPost, "/api/onboard/devices/"+device+"/key-request/approve", `{"key":"`+keyHash(newPK)+`"}`)
	entry("device_key_replaced", "alice", device)

	service := &serviceKey{Key: newKey, DeviceKey: srv.deviceKeyOf(device)}
	if err := srv.storeServiceKey(device, serviceKeyRecord{Request: service}); err != nil {
		t.Fatal(err)
	}
	as(http.MethodPost, "/api/onboard/devices/"+device+"/service-key/approve", `{"fingerprint":"`+fingerprintOf(service.Key)+`"}`)
	entry("device_service_key_approved", "alice", device)
}
