package console

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// A device whose API address is https://<host>/client-api signs its
// registration for that path and gets its token there, at the console's
// port. The longer path counts at no other port and with nothing but
// exactly the prefix, whatever a client writes into the request.
func TestADeviceProvesItsKeyUnderClientAPI(t *testing.T) {
	sdb := storetest.Migrated(t)
	gdb := storetest.GoServer(t, sdb)
	cfg := config.DefaultConfig()
	cfg.EnrollmentMode = "open"
	apiSrv := api.New(cfg, gdb, peer.NewMap(), nil, "test")
	w := newWorld(t, setup{db: sdb, listener: apiSrv.ListenerHandler(), configure: func(c *consoleconfig.Config) { c.APIEnabled, c.ClientAPIProxy = true, true }})
	apiSrv.SetOutsideHandler(w.s.ClientAPIHandler())
	ports := map[string]http.Handler{"console": w.s, "21121": w.s.ClientAPIHandler(), "21114": apiSrv.PortHandler()}

	n := 0
	send := func(port, method, target, signed, id string, key ed25519.PrivateKey) (int, string) {
		t.Helper()
		n++
		public := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
		nonce := make([]byte, 16)
		_, _ = rand.Read(nonce)
		at, text := time.Now().UTC().Format(time.RFC3339), hex.EncodeToString(nonce)
		body := ""
		if method == http.MethodPost {
			raw, _ := json.Marshal(map[string]any{"device_id": id, "uuid": "machine-" + id, "public_key": public, "hostname": "pc", "platform": "linux"})
			body = string(raw)
		}
		r := httptest.NewRequest(method, "/", strings.NewReader(body))
		// the request line as a client writes it
		r.RequestURI = target
		if u, err := r.URL.Parse(target); err == nil {
			r.URL = u
		}
		r.RemoteAddr = fmt.Sprintf("203.0.113.%d:40000", n%200+1)
		r.Header.Set("Content-Type", "application/json")
		if body != "" {
			r.Header.Set("Content-Length", strconv.Itoa(len(body))) // as the listener keeps it
		}
		// what somebody might try to pass the longer path with elsewhere
		r.Header.Set("X-Forwarded-Prefix", ClientAPIPath)
		r.Header.Set("X-Original-Uri", ClientAPIPath+signed)
		if signed != "" {
			payload := strings.Join([]string{"nd-enrollment-v1", method, signed, id, public, at, text}, "\n")
			r.Header.Set("X-ND-Enrollment-Timestamp", at)
			r.Header.Set("X-ND-Enrollment-Nonce", text)
			r.Header.Set("X-ND-Enrollment-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(payload))))
		}
		rec := httptest.NewRecorder()
		ports[port].ServeHTTP(rec, r)
		var answer struct {
			Token string `json:"device_token"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		return rec.Code, answer.Token
	}

	const register, status = "/api/devices/register", "/api/devices/register/status"
	for i, tt := range []struct {
		port, target, signed string
		token                bool
	}{
		{"console", ClientAPIPath + register, ClientAPIPath + register, true},
		{"console", ClientAPIPath + register, register, true},
		{"21121", register, register, true},
		{"21114", register, register, true},
		{"21121", register, ClientAPIPath + register, false},
		{"21114", register, ClientAPIPath + register, false},
		{"21121", ClientAPIPath + register, ClientAPIPath + register, false},
		{"21114", ClientAPIPath + register, ClientAPIPath + register, false},
		{"console", ClientAPIPath + ClientAPIPath + register, ClientAPIPath + ClientAPIPath + register, false},
		{"console", ClientAPIPath + register, ClientAPIPath + ClientAPIPath + register, false},
		{"console", "/client-api%2Fapi/devices/register", "/client-api%2Fapi/devices/register", false},
		{"console", "/client-api//api/devices/register", "/client-api//api/devices/register", false},
		{"console", "//client-api/api/devices/register", "//client-api/api/devices/register", false},
		{"console", "/Client-API/api/devices/register", "/Client-API/api/devices/register", false},
		{"console", "/client-api/../client-api/api/devices/register", "/client-api/../client-api/api/devices/register", false},
	} {
		_, key, _ := ed25519.GenerateKey(rand.Reader)
		code, token := send(tt.port, http.MethodPost, tt.target, tt.signed, fmt.Sprintf("DEV%05d", i), key)
		if (token != "") != tt.token {
			t.Errorf("%s: POST %s signed for %s: %d, token %v, want %v", tt.port, tt.target, tt.signed, code, token != "", tt.token)
		}
	}

	// the status of a device that has none yet
	for i, tt := range []struct {
		port, prefix, signed string
		token                bool
	}{
		{"console", ClientAPIPath, ClientAPIPath + status, true}, {"21121", "", ClientAPIPath + status, false}, {"21114", "", ClientAPIPath + status, false}, {"21121", "", status, true},
	} {
		_, key, _ := ed25519.GenerateKey(rand.Reader)
		id := fmt.Sprintf("STA%05d", i)
		if code, token := send("21121", http.MethodPost, register, "", id, key); code != http.StatusOK || token != "" {
			t.Fatalf("a registration without a proof: %d, token %v", code, token != "")
		}
		code, token := send(tt.port, http.MethodGet, tt.prefix+status+"?device_id="+id, tt.signed, id, key)
		if (token != "") != tt.token {
			t.Errorf("%s: GET status signed for %s: %d, token %v, want %v", tt.port, tt.signed, code, token != "", tt.token)
		}
	}
}
