package api

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// A registration under an ID another device had waits for approval, and the
// enrollment token is not bound to that ID first: otherwise, if the operator
// then rejects the request, the token would be stuck on an ID nobody may use. A
// pending token is the one that binds on use, so the test uses one.
func TestEnrollmentTokenNotBoundToFormerID(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	cfg := config.DefaultConfig()
	cfg.EnrollmentMode = config.EnrollmentModeManaged
	srv := New(cfg, database, peer.NewMap(), nil, "test")

	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	tokenValue := base64.RawURLEncoding.EncodeToString(raw)
	if err := database.CreateDeviceToken(&db.DeviceToken{
		Token: tokenValue, TokenHash: hashToken(tokenValue),
		Name: "pending token", Status: db.TokenStatusPending, MaxUses: 1,
	}); err != nil {
		t.Fatalf("CreateDeviceToken: %v", err)
	}

	if err := database.UpsertPeer(&db.Peer{ID: "FORMERTOK1", UUID: "u", PK: []byte("k"), Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	if err := database.HardDeletePeerReserving("FORMERTOK1"); err != nil {
		t.Fatal(err)
	}

	rec := registerWithToken(t, srv, "FORMERTOK1", tokenValue)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("register under a former ID with a token = %d, want 202 (waiting); body %s", rec.Code, rec.Body.String())
	}
	tok, err := database.GetDeviceTokenByHash(hashToken(tokenValue))
	if err != nil {
		t.Fatal(err)
	}
	if tok != nil && tok.PeerID == "FORMERTOK1" {
		t.Error("the enrollment token was bound to an ID another device had")
	}
}
