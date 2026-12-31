package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/testports"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	sigServer "github.com/neodeskapp/neodesk/neodesk-server/signal"
)

// freeSignalPort is a signal port whose NAT port (one below) and WebSocket
// port (two above) are free on 127.0.0.1 too.
func freeSignalPort(t *testing.T) int {
	t.Helper()
	offsets := []int{-1, 0, 1, 2, 3}
	return testports.Block(t, offsets, offsets)
}

// registerOverUDP registers id with the signal server at port as a stock
// RustDesk client does and returns the RegisterPk result.
func registerOverUDP(t *testing.T, port int, id string, uuid, pk []byte) pb.RegisterPkResponse_Result {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	to := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	send := func(msg *pb.RendezvousMessage) {
		b, err := proto.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.WriteToUDP(b, to); err != nil {
			t.Fatal(err)
		}
	}
	await := func(match func(*pb.RendezvousMessage) bool) *pb.RendezvousMessage {
		deadline := time.Now().Add(20 * time.Second)
		buf := make([]byte, 65535)
		for time.Now().Before(deadline) {
			_ = conn.SetReadDeadline(deadline)
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				break
			}
			msg := &pb.RendezvousMessage{}
			if proto.Unmarshal(buf[:n], msg) == nil && match(msg) {
				return msg
			}
		}
		t.Fatalf("%s got no answer", id)
		return nil
	}
	send(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RegisterPeer{RegisterPeer: &pb.RegisterPeer{Id: id, Serial: 1}}})
	await(func(m *pb.RendezvousMessage) bool { return m.GetRegisterPeerResponse() != nil })
	send(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RegisterPk{RegisterPk: &pb.RegisterPk{Id: id, Uuid: uuid, Pk: pk}}})
	return await(func(m *pb.RendezvousMessage) bool { return m.GetRegisterPkResponse() != nil }).GetRegisterPkResponse().GetResult()
}

// startSignalAfterUpgrade starts a signal server on database with the
// enrollment mode a start without ENROLLMENT_MODE resolves.
func startSignalAfterUpgrade(t *testing.T, database db.Database, keyExisted bool) (*config.Config, *sigServer.Server) {
	t.Helper()
	t.Setenv("ENROLLMENT_MODE", "")
	t.Setenv("ENROLLMENT_MODE_ENV_OVERRIDE", "")
	cfg := config.DefaultConfig()
	cfg.LoadEnv()
	if _, err := startEnrollmentMode(cfg, database, keyExisted); err != nil {
		t.Fatal(err)
	}
	cfg.SignalPort = freeSignalPort(t)
	cfg.RelayPort = cfg.SignalPort + 1
	cfg.RelayServers = fmt.Sprintf("127.0.0.1:%d", cfg.RelayPort)
	kp, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	sig := sigServer.New(cfg, kp, database)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := sig.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sig.Stop)
	return cfg, sig
}

// After the upgrade an install that ran open still takes its known
// devices and new ones, as it did before.
func TestUpgradedOpenInstallStillAcceptsRegistrations(t *testing.T) {
	database, _ := openMigratedSQLite(t)
	ranBefore(t, database)
	cfg, _ := startSignalAfterUpgrade(t, database, true)
	port := cfg.SignalPort
	if cfg.EnrollmentMode != config.EnrollmentModeOpen {
		t.Fatalf("mode %q, want open", cfg.EnrollmentMode)
	}
	if got := registerOverUDP(t, port, "OLDDEV1", []byte("uuid"), []byte("old-device-key-0123456789abcdef!")); got != pb.RegisterPkResponse_OK {
		t.Fatalf("known device: RegisterPk = %v, want OK", got)
	}
	if got := registerOverUDP(t, port, "NEWDEV1", []byte("uuid-new"), bytes.Repeat([]byte{0x42}, 32)); got != pb.RegisterPkResponse_OK {
		t.Fatalf("new device: RegisterPk = %v, want OK", got)
	}
}

// A fresh install queues a new device for approval instead of taking it.
func TestFreshInstallQueuesNewDevices(t *testing.T) {
	database, _ := openMigratedSQLite(t)
	cfg, _ := startSignalAfterUpgrade(t, database, false)
	port := cfg.SignalPort
	if got := registerOverUDP(t, port, "NEWDEV2", []byte("uuid-new"), bytes.Repeat([]byte{0x42}, 32)); got != pb.RegisterPkResponse_NOT_DEPLOYED {
		t.Fatalf("new device on a fresh install: RegisterPk = %v, want NOT_DEPLOYED", got)
	}
	if pending, _ := database.GetConfig("pending_device_NEWDEV2"); pending == "" {
		t.Fatal("the new device is not waiting for approval")
	}
}

// install is a fresh install's ID server and API on one database.
type install struct {
	t        *testing.T
	database db.Database
	cfg      *config.Config
	port     int
	api      http.Handler
}

// newInstall starts one in managed mode. wrap puts something between the API
// and the database, nil nothing.
func newInstall(t *testing.T, wrap func(db.Database) db.Database) *install {
	t.Helper()
	database, _ := openMigratedSQLite(t)
	cfg, sig := startSignalAfterUpgrade(t, database, false)
	apiDatabase := database
	if wrap != nil {
		apiDatabase = wrap(database)
	}
	srv := api.New(cfg, apiDatabase, sig.PeerMap(), nil, "test")
	srv.SetAuditLogger(audit.NewLogger(""))
	return &install{t: t, database: database, cfg: cfg, port: cfg.SignalPort, api: srv.InternalHandler()}
}

// call sends a request to the API as an administrator and returns the answer.
func (in *install) call(method, path, body string) (int, string) {
	in.t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50000"
	in.api.ServeHTTP(rec, req.WithContext(api.WithIdentity(req.Context(), api.Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin})))
	return rec.Code, rec.Body.String()
}

// post is a POST that has to answer want.
func (in *install) post(path, body string, want int) {
	in.t.Helper()
	if code, answer := in.call(http.MethodPost, path, body); code != want {
		in.t.Fatalf("POST %s: %d %s, want %d", path, code, answer, want)
	}
}

// register registers the key at the ID server with the uuid of the computer
// id and has to get want.
func (in *install) register(id string, pk []byte, want pb.RegisterPkResponse_Result) {
	in.t.Helper()
	if got := registerOverUDP(in.t, in.port, id, []byte("uuid-"+id), pk); got != want {
		in.t.Errorf("%s with key %x: %v, want %v", id, pk[:1], got, want)
	}
}

// appBody is the registration of a NeoDesk app with the key.
func appBody(id string, pk []byte) string {
	return `{"device_id":"` + id + `","uuid":"uuid-` + id + `","device_type":"neodesk-desktop","public_key":"` + base64.StdEncoding.EncodeToString(pk) + `"}`
}

var ownKey, otherKey = bytes.Repeat([]byte{0x42}, 32), bytes.Repeat([]byte{0x43}, 32)

// approvalOf is the body that approves the new key of a device.
func approvalOf(key []byte) string {
	return fmt.Sprintf(`{"key":"%x"}`, sha256.Sum256(key))
}

// A computer comes online with the key it waited with, a stock RustDesk
// client that sends nothing but its key registration as well as a NeoDesk app
// that registers with the API too. A device without a key comes online once an
// administrator approves its key.
func TestApprovedComputersRegisterTheirKey(t *testing.T) {
	in := newInstall(t, nil)
	in.register("STOCKPC1", ownKey, pb.RegisterPkResponse_NOT_DEPLOYED)
	in.register("STOCKPC1", otherKey, pb.RegisterPkResponse_NOT_DEPLOYED)
	in.post("/api/enrollment/approve/STOCKPC1", `{}`, http.StatusOK)

	in.post("/api/devices/register", appBody("NEODESK1", ownKey), http.StatusAccepted)
	in.register("NEODESK1", ownKey, pb.RegisterPkResponse_NOT_DEPLOYED)
	in.post("/api/devices/register", appBody("NEODESK1", ownKey), http.StatusAccepted)
	in.post("/api/enrollment/approve/NEODESK1", `{}`, http.StatusOK)

	if err := in.database.UpsertPeer(&db.Peer{ID: "NOKEYPC1", DeviceType: "rustdesk", Status: "OFFLINE"}); err != nil {
		t.Fatal(err)
	}
	in.register("NOKEYPC1", ownKey, pb.RegisterPkResponse_NOT_SUPPORT)
	in.post("/api/onboard/devices/NOKEYPC1/key-request/approve", approvalOf(ownKey), http.StatusOK)

	for _, id := range []string{"STOCKPC1", "NEODESK1", "NOKEYPC1"} {
		in.register(id, otherKey, pb.RegisterPkResponse_NOT_SUPPORT)
		in.register(id, ownKey, pb.RegisterPkResponse_OK)
	}
}

// A computer whose key changed while it waited is approved with the key it
// waited with. Its new one waits on the device's page and is in after an
// administrator approves it.
func TestComputerWithANewKeyIsInAfterItsApproval(t *testing.T) {
	in := newInstall(t, nil)
	in.register("RESETPC1", otherKey, pb.RegisterPkResponse_NOT_DEPLOYED)
	in.register("RESETPC1", ownKey, pb.RegisterPkResponse_NOT_DEPLOYED)
	in.post("/api/enrollment/approve/RESETPC1", `{}`, http.StatusOK)

	if got := registerOverUDP(t, in.port, "RESETPC1", []byte("another-machine"), bytes.Repeat([]byte{0x44}, 32)); got != pb.RegisterPkResponse_UUID_MISMATCH {
		t.Errorf("another machine: %v, want UUID_MISMATCH", got)
	}
	if waiting, _ := in.database.GetConfig("device_key_request_RESETPC1"); waiting != "" {
		t.Errorf("the key of another machine waits: %s", waiting)
	}
	in.register("RESETPC1", ownKey, pb.RegisterPkResponse_NOT_SUPPORT)
	in.register("RESETPC1", bytes.Repeat([]byte{0x44}, 32), pb.RegisterPkResponse_NOT_SUPPORT)
	in.post("/api/onboard/devices/RESETPC1/key-request/approve", approvalOf(ownKey), http.StatusOK)
	in.register("RESETPC1", ownKey, pb.RegisterPkResponse_OK)
}

// A waiting request is approved or banned as an ordinary computer, whatever
// type it names, and its first key waits for an administrator.
func TestWaitingRequestBecomesAnOrdinaryComputer(t *testing.T) {
	in := newInstall(t, nil)
	for _, id := range []string{"WAITTYPE1", "WAITTYPE2"} {
		// A request without a noted key
		if err := in.database.SetConfig("pending_device_"+id, fmt.Sprintf(`{"device_id":"%s","ip":"198.51.100.7","register_uuid":"%x"}`, id, "uuid-"+id)); err != nil {
			t.Fatal(err)
		}
		in.post("/api/devices/register", `{"device_id":"`+id+`","uuid":"uuid-`+id+`","device_type":"quick_support"}`, http.StatusAccepted)
	}
	in.post("/api/enrollment/approve/WAITTYPE1", `{}`, http.StatusOK)
	in.post("/api/enrollment/reject/WAITTYPE2", `{"ban":true}`, http.StatusOK)

	for id, want := range map[string]string{"WAITTYPE1": "rustdesk", "WAITTYPE2": "neodesk"} {
		if device, err := in.database.GetPeer(id); err != nil || device == nil || device.DeviceType != want {
			t.Errorf("%s: %+v, %v, want the type %s", id, device, err, want)
		}
	}
	in.register("WAITTYPE1", otherKey, pb.RegisterPkResponse_NOT_SUPPORT)
	if waiting, _ := in.database.GetConfig("device_key_request_WAITTYPE1"); waiting == "" {
		t.Error("the first key doesn't wait for an administrator")
	}
}

// The app of a quick support session registers its key whatever it told the
// API about itself before, and its temporary device goes with the session.
func TestQuickSupportAppRegistersItsKey(t *testing.T) {
	uuid := base64.StdEncoding.EncodeToString([]byte("uuid-1234567890"))
	about := `{"id":"1234567890","uuid":"` + uuid + `","hostname":"pc","os":"windows","version":"1.0.1","product_sku":"neodesk-support","conn_mode":"incoming-only"}`
	for name, path := range map[string]string{"its key first": "", "system information first": "/api/sysinfo", "a heartbeat first": "/api/heartbeat"} {
		t.Run(name, func(t *testing.T) {
			in := newInstall(t, nil)
			in.post("/api/onboard/devices", `{"device_id":"1234567890","uuid":"uuid-1234567890","temporary":true}`, http.StatusOK)
			if code, answer := in.call(http.MethodPut, "/api/onboard/sessions/0123456789abcdef", `{"id":"0123456789abcdef","status":"asking","device_id":"1234567890"}`); code != http.StatusOK {
				t.Fatalf("session: %d %s", code, answer)
			}
			if path != "" {
				in.post(path, about, http.StatusOK)
			}
			in.register("1234567890", ownKey, pb.RegisterPkResponse_OK)
			if code, answer := in.call(http.MethodDelete, "/api/onboard/devices/1234567890", ""); code != http.StatusOK {
				t.Fatalf("end of the session: %d %s", code, answer)
			}
			if device, err := in.database.GetPeer("1234567890"); err != nil || device != nil {
				t.Errorf("the temporary device stays: %+v, %v", device, err)
			}
		})
	}
}

// failsOnce is a database that fails one write, once: of a device's key, or
// of the device itself.
type failsOnce struct {
	db.Database
	device bool
	failed bool
}

func (f *failsOnce) SetConfig(key, value string) error {
	if !f.failed && !f.device && strings.HasPrefix(key, "device_public_key_") {
		f.failed = true
		return errors.New("database is locked")
	}
	return f.Database.SetConfig(key, value)
}

func (f *failsOnce) UpsertPeer(p *db.Peer) error {
	if !f.failed && f.device {
		f.failed = true
		return errors.New("database is locked")
	}
	return f.Database.UpsertPeer(p)
}

// A write that fails while a computer enrolls stops the enrollment, and the
// next try gets it in with its key.
func TestEnrollmentAfterAFailedWrite(t *testing.T) {
	keyFails := func(d db.Database) db.Database { return &failsOnce{Database: d} }
	deviceFails := func(d db.Database) db.Database { return &failsOnce{Database: d, device: true} }

	t.Run("registration", func(t *testing.T) {
		in := newInstall(t, keyFails)
		in.cfg.EnrollmentMode = config.EnrollmentModeOpen
		in.post("/api/devices/register", appBody("FAILED001", ownKey), http.StatusInternalServerError)
		in.post("/api/devices/register", appBody("FAILED001", ownKey), http.StatusOK)
		in.register("FAILED001", ownKey, pb.RegisterPkResponse_OK)
	})
	t.Run("approval", func(t *testing.T) {
		in := newInstall(t, keyFails)
		in.post("/api/devices/register", appBody("FAILED002", ownKey), http.StatusAccepted)
		in.post("/api/enrollment/approve/FAILED002", `{}`, http.StatusInternalServerError)
		in.post("/api/enrollment/approve/FAILED002", `{}`, http.StatusOK)
		in.register("FAILED002", ownKey, pb.RegisterPkResponse_OK)
	})
	t.Run("join after quick support", func(t *testing.T) {
		in := newInstall(t, keyFails)
		in.post("/api/onboard/devices", `{"device_id":"FAILED003","uuid":"uuid-FAILED003","temporary":true}`, http.StatusOK)
		in.post("/api/onboard/devices", appBody("FAILED003", ownKey), http.StatusInternalServerError)
		in.post("/api/onboard/devices", appBody("FAILED003", ownKey), http.StatusOK)
		in.register("FAILED003", ownKey, pb.RegisterPkResponse_OK)
	})
	t.Run("admission of a quick support session", func(t *testing.T) {
		in := newInstall(t, keyFails)
		_, answer := in.call(http.MethodPost, "/api/onboard/admissions", `{"session":"0123456789abcdef"}`)
		var made struct{ Admission string }
		if err := json.Unmarshal([]byte(answer), &made); err != nil || made.Admission == "" {
			t.Fatalf("admission: %s, %v", answer, err)
		}
		body := strings.Replace(appBody("FAILED004", ownKey), "{", `{"admission":"`+made.Admission+`",`, 1)
		in.post("/api/devices/register", body, http.StatusServiceUnavailable)
		in.post("/api/devices/register", body, http.StatusOK)
		in.register("FAILED004", ownKey, pb.RegisterPkResponse_OK)
	})
	// The key of a device that wasn't made goes with it, and is nobody's when
	// it couldn't be removed
	t.Run("another computer after a device that wasn't made", func(t *testing.T) {
		in := newInstall(t, deviceFails)
		in.cfg.EnrollmentMode = config.EnrollmentModeOpen
		in.post("/api/devices/register", appBody("FAILED005", otherKey), http.StatusInternalServerError)
		if left, err := in.database.GetConfig("device_public_key_FAILED005"); err != nil || left != "" {
			t.Errorf("the key of the device that wasn't made stays: %s, %v", left, err)
		}
		in.post("/api/devices/register", appBody("FAILED005", ownKey), http.StatusOK)
		in.register("FAILED005", otherKey, pb.RegisterPkResponse_NOT_SUPPORT)
		in.register("FAILED005", ownKey, pb.RegisterPkResponse_OK)
		if waiting, _ := in.database.GetConfig("device_key_request_FAILED005"); waiting != "" {
			t.Errorf("a key waits although the computer registered its own: %s", waiting)
		}
	})
	t.Run("a stock client after a device that wasn't made", func(t *testing.T) {
		for _, mode := range []string{config.EnrollmentModeOpen, config.EnrollmentModeManaged} {
			in := newInstall(t, nil)
			in.cfg.EnrollmentMode = mode
			if err := in.database.SetConfig("device_public_key_FAILED006", base64.StdEncoding.EncodeToString(otherKey)); err != nil {
				t.Fatal(err)
			}
			if mode == config.EnrollmentModeManaged {
				in.register("FAILED006", ownKey, pb.RegisterPkResponse_NOT_DEPLOYED)
				in.post("/api/enrollment/approve/FAILED006", `{}`, http.StatusOK)
			}
			in.register("FAILED006", ownKey, pb.RegisterPkResponse_OK)
			if left, _ := in.database.GetConfig("device_public_key_FAILED006"); left != "" {
				t.Errorf("%s: the key of the device that wasn't made stays: %s", mode, left)
			}
		}
	})
}
