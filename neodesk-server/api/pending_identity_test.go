package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// waitingKeyFixture is a managed server and a computer the ID server queued
// under id: with the uuid and key of its key registration when noted.
type waitingKeyFixture struct {
	t   *testing.T
	srv *Server
	mux *http.ServeMux
	id  string
}

func newWaitingKeyFixture(t *testing.T, id string, request map[string]any) *waitingKeyFixture {
	t.Helper()
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	cfg := config.DefaultConfig()
	cfg.EnrollmentMode = config.EnrollmentModeManaged
	f := &waitingKeyFixture{t: t, srv: New(cfg, database, peer.NewMap(), nil, "test"), mux: http.NewServeMux(), id: id}
	f.mux.HandleFunc("POST /api/devices/register", f.srv.handleDeviceRegister)
	f.mux.HandleFunc("GET /api/devices/register/status", f.srv.handleDeviceRegisterStatus)
	f.mux.HandleFunc("POST /api/enrollment/approve/{id}", f.srv.handleApproveDevice)
	request["device_id"], request["ip"], request["created_at"] = id, "198.51.100.7", "2026-12-20T09:00:00Z"
	data, _ := json.Marshal(request)
	if err := database.SetConfig(pendingDevicePrefix+id, string(data)); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *waitingKeyFixture) do(method, path string, header http.Header, body map[string]any) *httptest.ResponseRecorder {
	f.t.Helper()
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(data))
	for name, values := range header {
		req.Header[name] = values
	}
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	return rec
}

// register sends the registration of an app with the key and uuid.
func (f *waitingKeyFixture) register(private ed25519.PrivateKey, uuid string) int {
	f.t.Helper()
	public := private.Public().(ed25519.PublicKey)
	return f.do("POST", "/api/devices/register", signedEnrollmentHeaders(f.t, private, "POST", "/api/devices/register", f.id, public), map[string]any{
		"device_id": f.id, "uuid": uuid, "hostname": "front-desk", "platform": "linux", "device_type": "neodesk-desktop",
		"public_key": base64.StdEncoding.EncodeToString(public),
	}).Code
}

// statusToken is the device token of a status poll signed with the key.
func (f *waitingKeyFixture) statusToken(private ed25519.PrivateKey) string {
	f.t.Helper()
	header := signedEnrollmentHeaders(f.t, private, "GET", "/api/devices/register/status", f.id, private.Public().(ed25519.PublicKey))
	var answer EnrollmentResponse
	_ = json.Unmarshal(f.do("GET", "/api/devices/register/status?device_id="+f.id, header, nil).Body.Bytes(), &answer)
	return answer.DeviceToken
}

func (f *waitingKeyFixture) approve() {
	f.t.Helper()
	if rec := f.do("POST", "/api/enrollment/approve/"+f.id, nil, map[string]any{}); rec.Code != http.StatusOK {
		f.t.Fatalf("approval: %d %s", rec.Code, rec.Body)
	}
}

func (f *waitingKeyFixture) request() map[string]any {
	f.t.Helper()
	raw, _ := f.srv.db.GetConfig(pendingDevicePrefix + f.id)
	request := map[string]any{}
	if err := json.Unmarshal([]byte(raw), &request); err != nil {
		f.t.Fatalf("waiting request %q: %v", raw, err)
	}
	return request
}

// A computer the ID server queued is approved with the key and uuid of its
// key registration, and the registration of its app completes the request.
func TestWaitingComputerKeepsItsKeyUntilTheApproval(t *testing.T) {
	const machine = "4c4c4544-0042-3010-8052-b4c04f564231"
	ownPublic, own, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	f := newWaitingKeyFixture(t, "WAITKEY1", map[string]any{
		"register_uuid": rendezvousUUIDHex([]byte(machine)),
		"register_pk":   base64.StdEncoding.EncodeToString(ownPublic),
	})

	before := f.request()
	if got := f.register(other, "another-machine"); got != http.StatusConflict {
		t.Errorf("a registration with another key: %d, want 409", got)
	}
	if got := f.register(other, machine); got != http.StatusConflict {
		t.Errorf("a registration with another key and the uuid: %d, want 409", got)
	}
	if after := f.request(); len(after) != len(before) || after["public_key"] != nil || after["uuid"] != nil || after["hostname"] != nil {
		t.Errorf("request after registrations with another key: %v, want %v", after, before)
	}

	if got := f.register(own, machine); got != http.StatusAccepted {
		t.Errorf("the computer's own registration: %d, want 202", got)
	}
	after := f.request()
	if after["public_key"] != before["register_pk"] || after["uuid"] != machine || after["hostname"] != "front-desk" ||
		after["register_uuid"] != before["register_uuid"] || after["register_pk"] != before["register_pk"] {
		t.Errorf("request after its own registration: %v", after)
	}

	f.approve()
	device, err := f.srv.db.GetPeer("WAITKEY1")
	if err != nil || device == nil || !bytes.Equal(device.PK, ownPublic) || device.UUID != before["register_uuid"] {
		t.Fatalf("approved device: %+v, %v, want the key and uuid it waited with", device, err)
	}
	if f.statusToken(other) != "" {
		t.Error("a status poll signed with another key: want no device token")
	}
	if f.statusToken(own) == "" {
		t.Error("the computer got no device token")
	}
}

// A computer that sent only its key registration, as a stock RustDesk client
// does, is approved with that key and uuid.
func TestApprovalBindsTheKeyTheIDServerNoted(t *testing.T) {
	public, _, _ := ed25519.GenerateKey(nil)
	f := newWaitingKeyFixture(t, "WAITKEY2", map[string]any{
		"register_uuid": rendezvousUUIDHex([]byte("stock-machine")),
		"register_pk":   base64.StdEncoding.EncodeToString(public),
	})
	f.approve()
	device, err := f.srv.db.GetPeer("WAITKEY2")
	if err != nil || device == nil || !bytes.Equal(device.PK, public) || device.UUID != rendezvousUUIDHex([]byte("stock-machine")) {
		t.Fatalf("approved device: %+v, %v", device, err)
	}
}

// A request gets its key from the key registration at the ID server. Before
// that one it has none.
func TestWaitingRequestGetsItsKeyFromTheIDServer(t *testing.T) {
	_, app, _ := ed25519.GenerateKey(nil)
	f := newWaitingKeyFixture(t, "WAITKEY3", map[string]any{})
	if got := f.register(app, "some-machine"); got != http.StatusAccepted {
		t.Fatalf("registration: %d, want 202", got)
	}
	if after := f.request(); after["public_key"] != nil || after["uuid"] != nil {
		t.Fatalf("request: %v, want no key and no uuid", after)
	}
	f.approve()
	if f.statusToken(app) != "" {
		t.Error("a status poll after an approval without a noted key: want no device token")
	}
}

// The approval takes the uuid the ID server noted, and leaves out a uuid and
// key that don't belong to it.
func TestApprovalTakesTheUUIDTheIDServerNoted(t *testing.T) {
	public, app, _ := ed25519.GenerateKey(nil)
	f := newWaitingKeyFixture(t, "WAITKEY4", map[string]any{
		"register_uuid": rendezvousUUIDHex([]byte("the-machine")),
		"uuid":          "another-machine", "public_key": base64.StdEncoding.EncodeToString(public),
	})
	f.approve()
	if device, _ := f.srv.db.GetPeer("WAITKEY4"); device == nil || device.UUID != rendezvousUUIDHex([]byte("the-machine")) || len(device.PK) != 0 {
		t.Fatalf("approved device: %+v", device)
	}
	if f.statusToken(app) != "" {
		t.Error("a status poll with the key that was left out: want no device token")
	}
}
