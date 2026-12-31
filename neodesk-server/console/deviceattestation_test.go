package console

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
)

// TestAttestationOnTheComputersPorts: the apps prove their security chip
// where they send their other calls (#1465): at the server's API port and at
// the client API port. The challenge is signed there too, since the app
// takes no other.
func TestAttestationOnTheComputersPorts(t *testing.T) {
	w, front, apiSrv := computerChatWorld(t, func(c *consoleconfig.Config) { c.ClientAPIProxy = true })
	key, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	apiSrv.SetKeyPair(key)
	w.s.Deps().SignAnswer = apiSrv.SignAnswer
	clientAPI := httptest.NewServer(w.s.ClientAPIHandler())
	t.Cleanup(clientAPI.Close)

	const report, challenge = "/api/nd/attestation", "/api/nd/attestation-challenge"
	for name, base := range map[string]string{"the API port": front.URL, "the client API port": clientAPI.URL} {
		t.Run(name, func(t *testing.T) {
			for _, c := range []struct {
				token, method, path, body string
				status                    int
				answer                    string
			}{
				{chatDeviceToken, "POST", report, `{"device_id":"` + chatDevice + `","platform_data":{}}`, 200, `"device_id":"` + chatDevice + `"`},
				{chatDeviceToken, "GET", challenge, "", 200, `"nonce":"`},
				{chatDeviceToken, "POST", challenge, `{"nonce":"never handed out","signature":"AA=="}`, 200, `"stale_nonce":true`},
				{chatDeviceToken, "POST", report, `{"device_id":"` + otherDevice + `","platform_data":{}}`, 403, "Device ID mismatch"},
				{"no-such-token-0000000001", "POST", report, `{"device_id":"` + chatDevice + `"}`, 401, ""},
				{"no-such-token-0000000001", "GET", challenge, "", 401, "Invalid or unbound access token"},
			} {
				status, answer := asComputer(t, base, c.token, c.method, c.path, c.body)
				if status != c.status || !strings.Contains(answer, c.answer) {
					t.Errorf("%s %s %s: %d %s, want %d %s", c.method, c.path, c.body, status, answer, c.status, c.answer)
				}
			}

			nonce := []byte(strings.Repeat("n", 32))
			req, _ := http.NewRequest("GET", base+challenge+"?nonce="+base64.RawURLEncoding.EncodeToString(nonce), nil)
			req.Header.Set("Authorization", "Bearer "+chatDeviceToken)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, _ := io.ReadAll(res.Body)
			signature, _ := base64.StdEncoding.DecodeString(res.Header.Get("X-NeoDesk-Signature"))
			at, _ := strconv.ParseUint(res.Header.Get("X-NeoDesk-Signed-At"), 10, 64)
			signed := hybrid.Frame("neodesk answer attestation-challenge", key.PublicKey, []byte(chatDevice), nonce,
				binary.LittleEndian.AppendUint64(nil, at), nil, binary.LittleEndian.AppendUint64(nil, uint64(res.StatusCode)), body)
			if !ed25519.Verify(key.PublicKey, signed, signature) {
				t.Errorf("the challenge isn't signed by the server: %d %s %v", res.StatusCode, body, res.Header)
			}
		})
	}
}

// consoleOnlyDeviceRoutes are the /api/nd routes with a device token that
// the console answers on its own port alone.
var consoleOnlyDeviceRoutes = map[string]bool{
	"POST /api/nd/inventory":         true,
	"GET /api/nd/inventory/{id}":     true,
	"POST /api/nd/telemetry":         true,
	"POST /api/nd/activity":          true,
	"POST /api/nd/file-transfer":     true,
	"GET /api/nd/file-transfer/{id}": true,
	"POST /api/nd/fleet/task-result": true,
	"POST /api/nd/fleet/software":    true,
	// #1464 hands these two to the console at the API port
	"GET /api/nd/dlp-policies": true,
	"POST /api/nd/dlp-events":  true,
}

// TestDeviceRoutesAnswerAtTheAPIPort: the apps send their calls to the API
// port, so a route with a device token is no use to them on the console's own
// port alone. A new one goes into deviceChatRequest (package api), or into
// consoleOnlyDeviceRoutes when no app calls it.
func TestDeviceRoutesAnswerAtTheAPIPort(t *testing.T) {
	w, front, _ := computerChatWorld(t)
	seen, device := map[string]bool{}, 0
	for _, route := range w.s.Router().Routes() {
		name := route.Method + " " + route.Path
		// The groups that are mounted twice answer below /api/nd/api/nd too
		if seen[name] || !strings.HasPrefix(route.Path, "/api/nd/") || strings.HasPrefix(route.Path, "/api/nd/api/") {
			continue
		}
		seen[name] = true
		path := strings.NewReplacer("{", "", "}", "").Replace(route.Path)
		body := ""
		if route.Method != http.MethodGet {
			body = "{}"
		}
		// Only the device token's guard refuses a token this way
		if _, answer := asComputer(t, w.front.URL, "no-such-token-0000000001", route.Method, path, body); !strings.Contains(answer, "Invalid or unbound access token") {
			continue
		}
		device++
		if onAPIPort, _ := api.DeviceChatCall(httptest.NewRequest(route.Method, path, nil)); !onAPIPort {
			if !consoleOnlyDeviceRoutes[name] {
				t.Errorf("%s: only on the console's own port", name)
			}
			continue
		}
		if status, answer := asComputer(t, front.URL, chatDeviceToken, route.Method, path, body); status == http.StatusNotFound || status == http.StatusUnauthorized {
			t.Errorf("%s at the API port: %d %s", name, status, answer)
		}
	}
	if device < 10 {
		t.Errorf("found only %d routes with a device token", device)
	}
}
