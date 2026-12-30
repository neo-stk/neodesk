package api

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/nacl/secretbox"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
	"github.com/neodeskapp/neodesk/neodesk-server/telemetrykeys"
)

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func u64(n uint64) []byte { return binary.LittleEndian.AppendUint64(nil, n) }

func digest(b []byte) []byte { h := sha256.Sum256(b); return h[:] }

// exact decodes JSON without rounding the sequence, which is in nanoseconds.
func exact(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var out map[string]any
	if err := d.Decode(&out); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return out
}

func keyAnswer(t *testing.T, srv *Server, query string) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.handleTelemetryKey(rec, httptest.NewRequest(http.MethodGet, "/api/telemetry/key"+query, nil))
	return exact(t, rec.Body.Bytes())
}

func bytesOf(t *testing.T, a map[string]any, field string) []byte {
	t.Helper()
	text, _ := a[field].(string)
	b, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(b) == 0 {
		t.Fatalf("%s is %#v", field, a[field])
	}
	return b
}

// hybridApp is an app that knows format 2, written from
// docs/hybrid-encryption.md.
type hybridApp struct {
	t        *testing.T
	srv      *Server
	id       string
	key      ed25519.PrivateKey
	server   []byte // the server's hybrid key
	response *hybrid.PrivateKey
}

func newHybridApp(t *testing.T, srv *Server, id string, key ed25519.PrivateKey) *hybridApp {
	t.Helper()
	nonce := bytes.Repeat([]byte{7}, 32)
	a := keyAnswer(t, srv, "?nonce="+base64.RawURLEncoding.EncodeToString(nonce))
	public := bytesOf(t, a, "kem_public_key")
	if !ed25519.Verify(srv.keyPair.PublicKey, hybrid.Frame("neodesk telemetry2 key", nonce, bytesOf(t, a, "public_key"), public), bytesOf(t, a, "kem_signature")) {
		t.Fatal("the hybrid key is not signed over the nonce")
	}
	response, err := hybrid.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return &hybridApp{t: t, srv: srv, id: id, key: key, server: public, response: response}
}

func (a *hybridApp) seal(sequence uint64, method, path, authorization, payload string) json.RawMessage {
	a.t.Helper()
	return a.sealAs("neodesk telemetry2 request", nil, sequence, method, path, authorization, payload)
}

// sealRoot is a request of the device's root service, whose key signs it
// (docs/root-channel.md).
func (a *hybridApp) sealRoot(sequence uint64, payload string) json.RawMessage {
	a.t.Helper()
	return a.sealAs("neodesk telemetry2 root request", "root", sequence, "POST", "/api/heartbeat", "", payload)
}

func (a *hybridApp) sealAs(label string, channel any, sequence uint64, method, path, authorization, payload string) json.RawMessage {
	a.t.Helper()
	kem, secret, err := hybrid.Encapsulate(a.server)
	if err != nil {
		a.t.Fatal(err)
	}
	parts := [][]byte{[]byte(a.id), u64(sequence), digest(a.server), []byte(method), []byte(path), digest([]byte(authorization)), kem, a.response.PublicKey()}
	key, err := secret.Key(label, parts...)
	if err != nil {
		a.t.Fatal(err)
	}
	box := secretbox.Seal(nil, []byte(payload), new([24]byte), &key)
	envelope := map[string]any{
		"version": 2, "device_id": a.id, "sequence": sequence, "server_key_id": hex.EncodeToString(digest(a.server)),
		"kem_ciphertext": b64(kem), "response_key": b64(a.response.PublicKey()), "ciphertext": b64(box),
		"signature": b64(ed25519.Sign(a.key, hybrid.Frame(label+" signed", append(parts, box)...))),
	}
	if channel != nil {
		envelope["channel"] = channel
		envelope["service_key"] = b64(a.key.Public().(ed25519.PublicKey))
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		a.t.Fatal(err)
	}
	return raw
}

func (a *hybridApp) open(body []byte) map[string]any {
	a.t.Helper()
	e, ok := exact(a.t, body)["neodesk_envelope"].(map[string]any)
	if !ok || e["version"] != json.Number("2") {
		a.t.Fatalf("no answer in format 2: %s", body)
	}
	sequence, err := e["sequence"].(json.Number).Int64()
	if err != nil {
		a.t.Fatal(err)
	}
	kem, box := bytesOf(a.t, e, "kem_ciphertext"), bytesOf(a.t, e, "ciphertext")
	parts := [][]byte{[]byte(a.id), u64(uint64(sequence)), digest(a.server), kem, a.response.PublicKey()}
	if !ed25519.Verify(a.srv.keyPair.PublicKey, hybrid.Frame("neodesk telemetry2 answer signed", append(parts, box)...), bytesOf(a.t, e, "signature")) {
		a.t.Fatal("the server's signature does not hold")
	}
	secret, err := a.response.Decapsulate(kem)
	if err != nil {
		a.t.Fatal(err)
	}
	key, err := secret.Key("neodesk telemetry2 answer", parts...)
	if err != nil {
		a.t.Fatal(err)
	}
	plain, ok := secretbox.Open(nil, box, new([24]byte), &key)
	if !ok {
		a.t.Fatal("the answer does not open with the key of its request")
	}
	return exact(a.t, plain)
}

func TestHybridHeartbeat(t *testing.T) {
	srv, id, uuid, device, _, _ := newConnectionModeFixture(t)
	app := newHybridApp(t, srv, id, device)
	post := func(envelope json.RawMessage) []byte {
		body, _ := json.Marshal(map[string]any{"id": id, "uuid": uuid, "neodesk_envelope": envelope})
		req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(body))
		req.RemoteAddr = "198.51.100.7:9"
		rec := httptest.NewRecorder()
		srv.handleClientHeartbeat(rec, req)
		return rec.Body.Bytes()
	}
	payload := `{"id":"` + id + `","uuid":"` + uuid + `"}`
	first := app.seal(1, "POST", "/api/heartbeat", "", payload)
	if got := app.open(post(first)); got["min_kx_version"] == nil {
		t.Fatalf("the answer lacks what only the sealed one carries: %#v", got)
	}
	if got := exact(t, post(first)); got["neodesk_envelope"] != nil {
		t.Fatal("a used sequence was taken")
	}
	// The device's signature covers what is in the envelope, and the key its
	// box opens with covers it again
	for field, value := range map[string]any{
		"sequence":     99,
		"response_key": b64(app.server),
		"ciphertext":   b64([]byte("0123456789abcdef0123")),
		"version":      1,
	} {
		var e map[string]any
		if err := json.Unmarshal(app.seal(50, "POST", "/api/heartbeat", "", payload), &e); err != nil {
			t.Fatal(err)
		}
		e[field] = value
		raw, _ := json.Marshal(e)
		if _, err := srv.openTelemetryEnvelope(id, raw, heartbeatCall); err == nil {
			t.Errorf("a changed %s was taken", field)
		}
	}
	// Both formats count with one sequence
	if _, err := srv.openTelemetryEnvelope(id, app.seal(2, "POST", "/api/heartbeat", "", payload), heartbeatCall); err != nil {
		t.Errorf("the next one is refused: %v", err)
	}
	old := sealClientHeartbeat(t, srv, id, device, 2, map[string]any{"id": id}, nil)
	if _, err := srv.openTelemetryEnvelope(id, old, heartbeatCall); err == nil {
		t.Error("format 1 took a sequence that format 2 used")
	}
}

// A sealed API request runs only as the call it was made for, with the
// account it was made with.
func TestHybridRequestIsBoundToItsCall(t *testing.T) {
	srv, id, _, device, _, _ := newConnectionModeFixture(t)
	app := newHybridApp(t, srv, id, device)
	const path, token = "/api/peers?current=1&name=M%C3%BCller%20%25", "Bearer t0ken"
	var ran string
	h := srv.secureEnvelopeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ran = r.Method + " " + r.URL.Query().Get("name") + " " + string(b)
		w.WriteHeader(http.StatusTeapot)
	}))
	sequence := uint64(0)
	signed := token
	send := func(method, target, authorization string) *httptest.ResponseRecorder {
		sequence++
		ran = ""
		body, _ := json.Marshal(map[string]any{"neodesk_envelope": app.seal(sequence, "GET", path, signed, `{"a":1}`)})
		req := httptest.NewRequest(method, target, bytes.NewReader(body))
		req.Header.Set(secureHTTPEnvelopeHeader, "1")
		req.Header.Set("X-NeoDesk-Device", id)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	rec := send("GET", path, token)
	if ran != `GET Müller % {"a":1}` || rec.Code != http.StatusTeapot {
		t.Fatalf("the call ran as %q: %d %s", ran, rec.Code, rec.Body)
	}
	if got := app.open(rec.Body.Bytes()); got["status_code"] != json.Number("418") {
		t.Fatalf("the answer inside: %#v", got)
	}
	// The whole URL in the request line, as a proxy may send it
	if rec := send("GET", "http://desk.example.com"+path, token); rec.Code != http.StatusTeapot {
		t.Fatalf("with the whole URL: %d %s", rec.Code, rec.Body)
	}
	// The ID server's port passes the header on untrimmed
	signed = "Bearer"
	if rec := send("GET", path, "Bearer "); rec.Code != http.StatusTeapot {
		t.Fatalf("without a token: %d %s", rec.Code, rec.Body)
	}
	signed = token
	for name, c := range map[string][3]string{
		"another method":  {"DELETE", path, token},
		"another path":    {"GET", "/api/users?current=1&name=M%C3%BCller%20%25", token},
		"another query":   {"GET", "/api/peers?current=2&name=M%C3%BCller%20%25", token},
		"another account": {"GET", path, "Bearer other"},
		"no account":      {"GET", path, ""},
	} {
		if rec := send(c[0], c[1], c[2]); rec.Code != http.StatusUnauthorized || ran != "" {
			t.Errorf("%s: %d, ran %q", name, rec.Code, ran)
		}
	}
}

// The log line about a refused signature shows the path that arrived, so a proxy
// that changes it is found, but not the query.
func TestARefusedSignatureNamesThePathThatArrived(t *testing.T) {
	srv, id, _, device, _, _ := newConnectionModeFixture(t)
	app := newHybridApp(t, srv, id, device)
	raw, _ := json.Marshal(app.seal(1, "GET", "/api/peers?name=x", "", "{}"))
	_, err := srv.openTelemetryEnvelope(id, raw, sealedCall{method: "GET", path: "/desk/api/peers?name=x"})
	if err == nil || !strings.HasSuffix(err.Error(), `failed for GET "/desk/api/peers"`) {
		t.Errorf("the reason is %v", err)
	}
	long := sealedCall{path: "/" + strings.Repeat("a", 500) + "\n"}.seenPath()
	if len(long) != 122 || strings.Contains(long, "\n") {
		t.Errorf("a long path is shown as %s", long)
	}
}

func TestServerPublishesItsHybridKey(t *testing.T) {
	srv, _, _, _, _, _ := newConnectionModeFixture(t)
	for _, query := range []string{"", "?nonce=", "?nonce=short", "?nonce=" + strings.Repeat("A", 44)} {
		a := keyAnswer(t, srv, query)
		if a["kem_public_key"] != nil || a["kem_signature"] != nil {
			t.Errorf("%q: a hybrid key without a nonce", query)
		}
		// An app that knows format 2 sees from this that one was taken out
		if bytesOf(t, a, "public_key")[31]&0x80 == 0 {
			t.Errorf("%q: the X25519 key does not say that there is a hybrid one", query)
		}
		signed := bytesOf(t, a, "signature")
		want := "1|" + a["key_id"].(string) + "|" + a["public_key"].(string)
		if !ed25519.Verify(srv.keyPair.PublicKey, signed[64:], signed[:64]) || string(signed[64:]) != want {
			t.Errorf("%q: the signature of format 1 covers %q", query, signed[64:])
		}
		key, _ := srv.telemetryKeys.Current()
		if a["key_id"] != key.ID {
			t.Errorf("key_id %v, want the stored one %s", a["key_id"], key.ID)
		}
	}
}

// The key answer says, signed over the app's nonce, that the ID server's
// WebSocket runs the key exchange: an app that sends no heartbeat has no
// sealed answer that says it.
func TestTheKeyAnswerNamesTheWebSocketsKeyExchange(t *testing.T) {
	srv, _, _, _, _, _ := newConnectionModeFixture(t)
	nonce := bytes.Repeat([]byte{9}, 32)
	a := keyAnswer(t, srv, "?nonce="+base64.RawURLEncoding.EncodeToString(nonce))
	if a["ws_kx"] != true || !ed25519.Verify(srv.keyPair.PublicKey, hybrid.Frame("neodesk telemetry2 key ws_kx", nonce), bytesOf(t, a, "ws_kx_signature")) {
		t.Errorf("ws_kx %v, signed %v", a["ws_kx"], a["ws_kx_signature"])
	}
	if a := keyAnswer(t, srv, ""); a["ws_kx"] != nil || a["ws_kx_signature"] != nil {
		t.Error("ws_kx without a nonce")
	}
}

// The whole messages of the vector file, which the app's tests read too.
func TestHybridMessageVectors(t *testing.T) {
	var v struct {
		KEM      []struct{ Seed string }
		Messages struct {
			Heartbeat, API_request struct {
				Method, Path, Authorization string
				Body                        struct {
					Envelope json.RawMessage `json:"neodesk_envelope"`
				}
			}
		}
		Uses []struct {
			Label  string
			Public string `json:"public_key"`
		}
	}
	raw, err := os.ReadFile("../crypto/hybrid/testdata/hybrid_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	seed, _ := hex.DecodeString(v.KEM[0].Seed)
	private, err := hybrid.NewPrivateKey(seed)
	if err != nil {
		t.Fatal(err)
	}
	var device ed25519.PublicKey
	for _, u := range v.Uses {
		if u.Label == "neodesk telemetry2 request signed" {
			device, _ = hex.DecodeString(u.Public)
		}
	}
	for want, m := range map[string]struct {
		call sealedCall
		raw  json.RawMessage
	}{
		`{"id":"123456789","telemetry_schema":1}`: {heartbeatCall, v.Messages.Heartbeat.Body.Envelope},
		`{}`: {sealedCall{method: v.Messages.API_request.Method, path: v.Messages.API_request.Path, authorization: v.Messages.API_request.Authorization}, v.Messages.API_request.Body.Envelope},
	} {
		var e telemetryEnvelope
		if err := json.Unmarshal(m.raw, &e); err != nil {
			t.Fatal(err)
		}
		parts, box, ok := requestParts(e, m.call)
		if !ok {
			t.Fatalf("%s: not read", want)
		}
		signature, _ := base64.StdEncoding.DecodeString(e.Signature)
		if !ed25519.Verify(device, hybrid.Frame(telemetry2Request+signedSuffix, append(parts[:len(parts):len(parts)], box)...), signature) {
			t.Errorf("%s: the signature does not hold", want)
		}
		plain, _, err := openHybridRequest(telemetrykeys.Key{ID: e.ServerKeyID, Hybrid: private}, telemetry2Request, parts, box)
		if err != nil || string(plain) != want {
			t.Errorf("opens as %q (%v), want %q", plain, err, want)
		}
	}
}

// The background service seals a rule read with the device's key but a count
// of its own, so it never shares the heartbeat's number, and a request of one
// channel can't be replayed as the other. The server announces that it takes
// the channel (neodeskapp/neodesk#1297).
func TestServiceChannelSealsRuleReads(t *testing.T) {
	srv, id, _, device, _, _ := newConnectionModeFixture(t)
	app := newHybridApp(t, srv, id, device)
	const read = "/api/nd/resource-policy"
	serviceCall := sealedCall{method: "GET", path: read, channel: envelopeChannelService}
	heartbeat := `{"id":"` + id + `"}`
	service := func(seq uint64, method, path string) json.RawMessage {
		return app.sealAs(telemetry2Service, envelopeChannelService, seq, method, path, "", `{"a":1}`)
	}

	if _, err := srv.openTelemetryEnvelope(id, service(1, "GET", read), serviceCall); err != nil {
		t.Fatalf("a service-channel rule read is refused: %v", err)
	}
	// The same number still opens on the heartbeat's own count.
	if _, err := srv.openTelemetryEnvelope(id, app.seal(1, "POST", "/api/heartbeat", "", heartbeat), heartbeatCall); err != nil {
		t.Errorf("the service used up the heartbeat's number: %v", err)
	}
	// A service number, once taken, is not taken again.
	if _, err := srv.openTelemetryEnvelope(id, service(1, "GET", read), serviceCall); err == nil {
		t.Error("a used service number was taken again")
	}
	// The channel is signed, so neither opens as the other.
	if _, err := srv.openTelemetryEnvelope(id, service(2, "GET", read), heartbeatCall); err == nil {
		t.Error("a service request opened as a heartbeat")
	}
	// Even with the channel stripped and the heartbeat's own path, the label
	// in the signature keeps a service request from passing for a heartbeat.
	var e map[string]any
	if err := json.Unmarshal(service(3, "POST", "/api/heartbeat"), &e); err != nil {
		t.Fatal(err)
	}
	delete(e, "channel")
	raw, _ := json.Marshal(e)
	if _, err := srv.openTelemetryEnvelope(id, raw, heartbeatCall); err == nil {
		t.Error("a relabelled service request opened as a heartbeat")
	}

	if a := keyAnswer(t, srv, "?nonce="+base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))); a["seals_rule_reads"] != true {
		t.Errorf("the server doesn't announce that it takes rule reads: %#v", a["seals_rule_reads"])
	}
}

// The service channel may seal only the rule reads and their reports; any
// other call on it is refused before a number is taken.
func TestServiceChannelOnlyRuleReads(t *testing.T) {
	srv, id, _, device, _, _ := newConnectionModeFixture(t)
	app := newHybridApp(t, srv, id, device)
	ran := false
	h := srv.secureEnvelopeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ran = true
		w.WriteHeader(http.StatusOK)
	}))
	send := func(seq uint64, method, path string) int {
		ran = false
		body, _ := json.Marshal(map[string]any{"neodesk_envelope": app.sealAs(telemetry2Service, envelopeChannelService, seq, method, path, "", `{}`)})
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set(secureHTTPEnvelopeHeader, "1")
		req.Header.Set("X-NeoDesk-Device", id)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := send(1, "GET", "/api/nd/resource-policy"); !ran || code != http.StatusOK {
		t.Errorf("an allowed service read didn't run: ran=%v code=%d", ran, code)
	}
	if code := send(2, "GET", "/api/peers"); ran || code != http.StatusUnauthorized {
		t.Errorf("a service-channel call to another path ran: ran=%v code=%d", ran, code)
	}
	if code := send(3, "GET", "/api/nd/dlp-events"); ran || code != http.StatusUnauthorized {
		t.Errorf("a service-channel read of the events ran: ran=%v code=%d", ran, code)
	}
}
