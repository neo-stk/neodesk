package api

import (
	"bytes"
	"crypto/ed25519"
	cryptoRand "crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	bdcrypto "github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	"github.com/neodeskapp/neodesk/neodesk-server/telemetrykeys"
)

func TestTelemetryKeyPersistsAcrossServerInstances(t *testing.T) {
	database, err := db.OpenSQLite(t.TempDir() + "/telemetry.db")
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer database.Close()
	if err := database.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	keyPair, err := bdcrypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	keys := t.TempDir()
	start := func() *Server {
		srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
		if err := srv.InitDeviceVault(keys); err != nil {
			t.Fatalf("InitDeviceVault: %v", err)
		}
		srv.SetKeyPair(keyPair)
		return srv
	}
	if first, second := publishedTelemetryKey(t, start()), publishedTelemetryKey(t, start()); first != second {
		t.Fatalf("telemetry key changed across server instances")
	}
}

// An app holds the published key for up to an hour and refuses an answer
// that names another one, so the answer to a request sealed to the replaced
// key names that key.
func TestAnswerNamesTheKeyTheRequestWasSealedTo(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, _ := newConnectionModeFixture(t)
	if err := srv.InitDeviceVault(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	srv.openTelemetryKeys()
	before := publishedTelemetryKey(t, srv)
	envelope := sealClientHeartbeat(t, srv, deviceID, devicePriv, 1, map[string]any{"id": deviceID, "uuid": deviceUUID}, responsePub)

	// The row says the key is due, as it does a week later
	raw, err := srv.db.GetPrivate(telemetrykeys.StoreKey)
	if err != nil || raw == "" {
		t.Fatalf("no stored keys: %q %v", raw, err)
	}
	due := regexp.MustCompile(`"rotate_at":\d+`).ReplaceAllString(raw, `"rotate_at":1`)
	if done, err := srv.db.CompareAndSwapPrivate(telemetrykeys.StoreKey, raw, due); err != nil || !done {
		t.Fatalf("change the row: %v %v", done, err)
	}
	if err := srv.telemetryKeys.Refresh(); err != nil {
		t.Fatal(err)
	}
	if after := publishedTelemetryKey(t, srv); after.ID == before.ID {
		t.Fatal("the key that was due is still the published one")
	}

	answer := postHeartbeat(t, srv, deviceID, deviceUUID, envelope)
	sealed, ok := answer["neodesk_envelope"].(map[string]any)
	if !ok {
		t.Fatalf("a request sealed to the replaced key got no sealed answer: %#v", answer)
	}
	if sealed["server_key_id"] != before.ID {
		t.Fatalf("the answer names key %v, the request was sealed to %s", sealed["server_key_id"], before.ID)
	}
}

// An app that slept past the grace of its key hears that the key is gone. A
// request the device did not sign learns nothing.
func TestRejectedRequestSaysWhenItsKeyIsGone(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, _ := newConnectionModeFixture(t)
	_, stranger, err := ed25519.GenerateKey(cryptoRand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"id": deviceID, "uuid": deviceUUID}
	seal := func(signer ed25519.PrivateKey, sequence uint64) json.RawMessage {
		return sealClientHeartbeat(t, srv, deviceID, signer, sequence, payload, responsePub)
	}
	signed, second, forged := seal(devicePriv, 1), seal(devicePriv, 2), seal(stranger, 3)
	used := seal(devicePriv, 4)
	// Without a key file each start has another key: the old one is gone
	old := srv.telemetryKeys
	srv.openTelemetryKeys()

	secure := func(envelope json.RawMessage) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/peers", bytes.NewReader(envelope))
		req.Header.Set(secureHTTPEnvelopeHeader, "1")
		req.Header.Set("X-NeoDesk-Device", deviceID)
		rec := httptest.NewRecorder()
		srv.secureEnvelopeMiddleware(http.NotFoundHandler()).ServeHTTP(rec, req)
		var answer map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != http.StatusUnauthorized {
			t.Fatalf("answer %d %s", rec.Code, rec.Body)
		}
		return answer
	}
	if answer := postHeartbeat(t, srv, deviceID, deviceUUID, signed); answer[telemetryKeyUnknownField] != true {
		t.Fatalf("the heartbeat's answer does not say the key is gone: %#v", answer)
	}
	if answer := secure(second); answer[telemetryKeyUnknownField] != true {
		t.Fatalf("the request's answer does not say the key is gone: %#v", answer)
	}
	if answer := postHeartbeat(t, srv, deviceID, deviceUUID, forged); answer[telemetryKeyUnknownField] != nil {
		t.Fatalf("a request with a wrong signature hears about the key: %#v", answer)
	}
	// A format this server doesn't know, as after a step back from a newer one
	var newer map[string]any
	if err := json.Unmarshal(seal(devicePriv, 5), &newer); err != nil {
		t.Fatal(err)
	}
	newer["version"] = 3
	envelope, err := json.Marshal(newer)
	if err != nil {
		t.Fatal(err)
	}
	if answer := postHeartbeat(t, srv, deviceID, deviceUUID, envelope); answer[telemetryKeyUnknownField] != true {
		t.Fatalf("the answer to an unknown format does not say to fetch the key: %#v", answer)
	}
	// Refused for another reason: a replay
	srv.telemetryKeys = old
	if _, err := srv.openTelemetryEnvelope(deviceID, used, heartbeatCall); err != nil {
		t.Fatal(err)
	}
	if answer := secure(used); answer[telemetryKeyUnknownField] != nil {
		t.Fatalf("a replay is answered as a key that is gone: %#v", answer)
	}
}

func TestServerSaysWhenTheKeyFilesDiffer(t *testing.T) {
	srv, _, _, _, _, _ := newConnectionModeFixture(t)
	start := func(name, folder string) *Server {
		s := New(config.DefaultConfig(), srv.db, peer.NewMap(), nil, "test")
		s.SetInstanceName(name)
		if err := s.InitDeviceVault(folder); err != nil {
			t.Fatal(err)
		}
		s.SetKeyPair(srv.keyPair)
		now := time.Now()
		if err := srv.db.TouchServerInstance(db.ServerInstance{Name: name, StartedAt: now, LastSeen: now}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	want := func(what string, s *Server, problem string) {
		t.Helper()
		if got := s.keyFileProblem(); got != problem {
			t.Fatalf("%s: %q, want %q", what, got, problem)
		}
	}
	old, shared := t.TempDir(), t.TempDir()
	start("a", old)
	a := start("a", shared)
	want("a single server that lost its file", a, "")
	b := start("b", t.TempDir())
	want("the first of two servers with different files", a, "differs")
	want("the second", b, "differs")
	// The admin gives b the file of a: it is over at once
	b = start("b", shared)
	want("the first after the same file is on both", a, "")
	want("the second after it", b, "")
	// A server of an older version, or one that stopped, says nothing
	now := time.Now()
	if err := srv.db.TouchServerInstance(db.ServerInstance{Name: "older", StartedAt: now, LastSeen: now}); err != nil {
		t.Fatal(err)
	}
	want("next to an older version", a, "")
	a.noteKeyFile(now.Add(keyFileNoteKept + time.Minute))
	if _, notes, _ := a.readKeyFiles(); len(notes) != 1 {
		t.Fatalf("the notes of servers that are gone stay: %v", notes)
	}

	// The key file can't be made in a folder that is not there
	broken := New(config.DefaultConfig(), srv.db, peer.NewMap(), nil, "test")
	if err := broken.InitDeviceVault(t.TempDir() + "/missing"); err == nil {
		t.Fatal("a key file in a missing folder")
	}
	broken.SetKeyPair(srv.keyPair)
	want("a server without a key file", broken, "unreadable")
}

func TestHardDeleteAllowsSecureSequenceRestartWithNewIdentity(t *testing.T) {
	srv, deviceID, _, oldPriv, responsePub, _ := newConnectionModeFixture(t)
	oldEnvelope := sealClientHeartbeat(
		t,
		srv,
		deviceID,
		oldPriv,
		100,
		map[string]any{"generation": "old"},
		responsePub,
	)

	if err := srv.db.SetConfig("telemetry_seq_"+deviceID, "100"); err != nil {
		t.Fatalf("seed telemetry sequence: %v", err)
	}
	if err := srv.db.HardDeletePeer(deviceID); err != nil {
		t.Fatalf("HardDeletePeer: %v", err)
	}
	srv.forgetSecureDeviceState(deviceID)

	newPub, newPriv, err := ed25519.GenerateKey(cryptoRand.Reader)
	if err != nil {
		t.Fatalf("new device key: %v", err)
	}
	if err := srv.db.UpsertPeer(&db.Peer{ID: deviceID, PK: newPub}); err != nil {
		t.Fatalf("re-enroll peer: %v", err)
	}

	newEnvelope := sealClientHeartbeat(
		t,
		srv,
		deviceID,
		newPriv,
		1,
		map[string]any{"generation": "new"},
		responsePub,
	)
	if _, err := srv.openTelemetryEnvelope(deviceID, newEnvelope, heartbeatCall); err != nil {
		t.Fatalf("new identity sequence restart rejected: %v", err)
	}
	if _, err := srv.openTelemetryEnvelope(deviceID, oldEnvelope, heartbeatCall); err == nil {
		t.Fatal("old identity envelope accepted after re-enrollment")
	}
}

func TestFreshEnrollmentClearsOrphanedSecureSequence(t *testing.T) {
	srv, deviceID, deviceUUID, oldPriv, responsePub, _ := newConnectionModeFixture(t)
	oldEnvelope := sealClientHeartbeat(
		t,
		srv,
		deviceID,
		oldPriv,
		100,
		map[string]any{"generation": "old"},
		responsePub,
	)
	if _, err := srv.openTelemetryEnvelope(deviceID, oldEnvelope, heartbeatCall); err != nil {
		t.Fatalf("open old envelope: %v", err)
	}

	// Simulate a 3.5.201 permanent delete, which removed the peer but
	// retained the telemetry sequence row.
	if err := srv.db.HardDeletePeer(deviceID); err != nil {
		t.Fatalf("HardDeletePeer: %v", err)
	}
	if err := srv.db.SetConfig(telemetrySequenceConfigPrefix+deviceID, "100"); err != nil {
		t.Fatalf("seed orphaned telemetry sequence: %v", err)
	}

	newPub, newPriv, err := ed25519.GenerateKey(cryptoRand.Reader)
	if err != nil {
		t.Fatalf("new device key: %v", err)
	}
	if err := srv.createPeerFromEnrollment(&EnrollmentRequest{
		DeviceID: deviceID,
		UUID:     deviceUUID,
	}, "", true); err != nil {
		t.Fatalf("fresh enrollment: %v", err)
	}
	if stored, err := srv.db.GetConfig(telemetrySequenceConfigPrefix + deviceID); err != nil {
		t.Fatalf("read reset telemetry sequence: %v", err)
	} else if stored != "" {
		t.Fatalf("fresh enrollment retained telemetry sequence %q", stored)
	}
	if err := srv.db.UpsertPeer(&db.Peer{ID: deviceID, PK: newPub}); err != nil {
		t.Fatalf("register new device key: %v", err)
	}

	newEnvelope := sealClientHeartbeat(
		t,
		srv,
		deviceID,
		newPriv,
		1,
		map[string]any{"generation": "new"},
		responsePub,
	)
	if _, err := srv.openTelemetryEnvelope(deviceID, newEnvelope, heartbeatCall); err != nil {
		t.Fatalf("new identity sequence restart rejected: %v", err)
	}
	if _, err := srv.openTelemetryEnvelope(deviceID, oldEnvelope, heartbeatCall); err == nil {
		t.Fatal("old identity envelope accepted after fresh enrollment")
	}
}

func TestFreshEnrollmentDoesNotResetActiveOrDeletedPeerState(t *testing.T) {
	t.Run("active", func(t *testing.T) {
		srv, deviceID, deviceUUID, _, _, _ := newConnectionModeFixture(t)
		if err := srv.db.SetConfig(telemetrySequenceConfigPrefix+deviceID, "100"); err != nil {
			t.Fatalf("seed telemetry sequence: %v", err)
		}
		if err := srv.createPeerFromEnrollment(&EnrollmentRequest{
			DeviceID: deviceID,
			UUID:     deviceUUID,
		}, "", true); err != nil {
			t.Fatalf("active enrollment: %v", err)
		}
		if stored, err := srv.db.GetConfig(telemetrySequenceConfigPrefix + deviceID); err != nil {
			t.Fatalf("read active telemetry sequence: %v", err)
		} else if stored != "100" {
			t.Fatalf("active enrollment changed telemetry sequence to %q", stored)
		}
	})

	t.Run("soft_deleted", func(t *testing.T) {
		srv, deviceID, deviceUUID, _, _, _ := newConnectionModeFixture(t)
		if err := srv.db.SetConfig(telemetrySequenceConfigPrefix+deviceID, "100"); err != nil {
			t.Fatalf("seed telemetry sequence: %v", err)
		}
		if err := srv.db.DeletePeer(deviceID); err != nil {
			t.Fatalf("DeletePeer: %v", err)
		}
		if err := srv.createPeerFromEnrollment(&EnrollmentRequest{
			DeviceID: deviceID,
			UUID:     deviceUUID,
		}, "", true); !errors.Is(err, db.ErrPeerIDSoftDeleted) {
			t.Fatalf("soft-deleted enrollment error = %v, want %v", err, db.ErrPeerIDSoftDeleted)
		}
		if stored, err := srv.db.GetConfig(telemetrySequenceConfigPrefix + deviceID); err != nil {
			t.Fatalf("read deleted telemetry sequence: %v", err)
		} else if stored != "100" {
			t.Fatalf("soft-deleted enrollment changed telemetry sequence to %q", stored)
		}
	})
}

func TestClassifyNeoDeskDevice(t *testing.T) {
	tests := []struct {
		name, sku, mode, want string
	}{
		{"legacy rustdesk", "", "", ""},
		{"managed neodesk", "neodesk-desktop", "normal", "neodesk"},
		{"desktop incoming-only", "neodesk-desktop", "incoming-only", "neodesk"},
		{"support sku", "neodesk-support", "incoming-only", "neodesk-support"},
		{"support mode", "", "incoming-only", "neodesk-support"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := classifyNeoDeskDevice(test.sku, test.mode); got != test.want {
				t.Fatalf("classifyNeoDeskDevice(%q, %q) = %q, want %q",
					test.sku, test.mode, got, test.want)
			}
		})
	}
}
