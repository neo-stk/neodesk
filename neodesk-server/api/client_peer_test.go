package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// An app that seals its call for one device on the client API port gets the
// answer sealed too, as for its device list.
func TestOneDeviceOnTheClientPortIsAnsweredSealed(t *testing.T) {
	srv, deviceID, _, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	user := &db.User{Username: "tech", PasswordHash: "x", Role: auth.RoleOperator}
	if err := srv.db.CreateUser(user); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("ab", 32)
	if err := srv.db.CreateClientSession(&db.ClientSession{TokenHash: hashClientToken(token), UserID: user.ID, ClientID: deviceID,
		ExpiresAt: httpx.TimeOf(time.Now().Add(time.Hour)), LastUsed: httpx.TimeOf(time.Now())}); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]json.RawMessage{"neodesk_envelope": sealClientHeartbeat(t, srv, deviceID, priv, 1, map[string]any{}, responsePub)})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/peers/"+deviceID, bytes.NewReader(body))
	r.Header.Set("X-NeoDesk-Envelope", "1")
	r.Header.Set("X-NeoDesk-Device", deviceID)
	r.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	srv.ClientPortHandler().ServeHTTP(rec, r)
	var answer map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != http.StatusOK || len(answer) != 1 {
		t.Fatalf("answer %d %s, %v", rec.Code, rec.Body, err)
	}
	opened := openSealedHeartbeat(t, srv, answer, responsePriv)
	text, _ := opened["body"].(string)
	device, err := base64.StdEncoding.DecodeString(text)
	if err != nil || !strings.Contains(string(device), `"id":"`+deviceID+`"`) {
		t.Errorf("the sealed answer says %v, %s", opened, device)
	}
}
