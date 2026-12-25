package ndapi_test

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestRegistrationEndsWithADeviceToken: a device an agent template admits
// gets its device token in the answer of its registration, and so does one
// that proves its key, new or known. The token passes the device routes;
// a registration that brings it gets no new one, also with a proof, and
// one without a proof gets none (L46, L45).
func TestRegistrationEndsWithADeviceToken(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		api := routetest.NewAPI()
		w := routetest.New(t, routetest.Options{DB: db, API: api, Env: map[string]string{"ND_REGISTER_RATE_LIMIT_MAX": "1000"}})
		ctx := context.Background()
		template := strings.Repeat("k", 64)
		if _, err := w.DB.Exec(ctx, "INSERT INTO agent_templates (name, enrollment_token) VALUES ('kiosk', ?)", template); err != nil {
			t.Fatal(err)
		}
		register := func(device, body string, headers ...string) string {
			t.Helper()
			got := w.SignedOut().Do("POST", "/api/nd/register", body, append([]string{"X-Device-Id", device}, headers...)...)
			if got.Status != 200 {
				t.Fatalf("registration of %s: %d %s", device, got.Status, got.Body)
			}
			var answer struct {
				DeviceToken string `json:"device_token"`
			}
			if err := json.Unmarshal([]byte(got.Body), &answer); err != nil {
				t.Fatal(err)
			}
			return answer.DeviceToken
		}
		proves := func(token, device string) bool {
			got, err := w.Server.Deps().Authn.RequireDeviceToken(ctx, "Bearer "+token)
			return err == nil && got.DeviceID == device
		}

		byTemplate := register("TPLDEV1", `{"enrollment_token":"`+template+`"}`)
		if byTemplate == "" || !proves(byTemplate, "TPLDEV1") {
			t.Fatalf("device admitted by a template: token %q, want one that proves TPLDEV1", byTemplate)
		}
		if again := register("TPLDEV1", `{}`, "Authorization", "Bearer "+byTemplate); again != "" {
			t.Error("a registration that brings its device token got a new one")
		}
		if none := register("TPLDEV1", `{}`); none != "" || !proves(byTemplate, "TPLDEV1") {
			t.Errorf("a registration without a proof: token %q, earlier token proves %v; want none and true", none, proves(byTemplate, "TPLDEV1"))
		}

		public, private, _ := ed25519.GenerateKey(nil)
		key := base64.StdEncoding.EncodeToString(public)
		signed := func(device, nonce string) []string {
			timestamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
			payload := strings.Join([]string{"nd-enrollment-v1", "POST", "/api/nd/register", device, key, timestamp, nonce}, "\n")
			return []string{"X-ND-Enrollment-Timestamp", timestamp, "X-ND-Enrollment-Nonce", nonce,
				"X-ND-Enrollment-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte(payload)))}
		}
		api.On("GET /api/enrollment/mode", 200, `{"mode":"open"}`)
		body := `{"public_key":"` + key + `","uuid":"uuid-proof"}`
		byProof := register("PRFDEV1", body, signed("PRFDEV1", "n-1")...)
		if byProof == "" || !proves(byProof, "PRFDEV1") {
			t.Fatalf("device admitted by the proof of its key: token %q, want one that proves PRFDEV1", byProof)
		}
		renewed := register("PRFDEV1", body, signed("PRFDEV1", "n-2")...)
		if renewed == "" || renewed == byProof || proves(byProof, "PRFDEV1") || !proves(renewed, "PRFDEV1") {
			t.Errorf("known device with a proof and no token: new %q; want a new token that ends the old one", renewed)
		}
		if kept := register("PRFDEV1", body, append(signed("PRFDEV1", "n-3"), "Authorization", "Bearer "+renewed)...); kept != "" || !proves(renewed, "PRFDEV1") {
			t.Errorf("known device with a proof and its device token: new %q; want none, and its token kept", kept)
		}
	})
}

// TestFirstKeyOfAKnownDevice: a device the server knows without a key of
// it (the console's row, an approved registration, the signal server's
// row) takes its first key only with its device token, an approval of that
// key, or when it was enrolled with the key, and keeps the key it has.
func TestFirstKeyOfAKnownDevice(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		api := routetest.NewAPI()
		w := routetest.New(t, routetest.Options{DB: db, API: api, Env: map[string]string{"ND_REGISTER_RATE_LIMIT_MAX": "1000"}})
		ctx := context.Background()
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := w.DB.Exec(ctx, query, args...); err != nil {
				t.Fatal(err)
			}
		}
		newKey := func() (string, ed25519.PrivateKey) {
			public, private, _ := ed25519.GenerateKey(nil)
			return base64.StdEncoding.EncodeToString(public), private
		}
		nonce := 0
		register := func(device, key string, private ed25519.PrivateKey, headers ...string) int {
			t.Helper()
			nonce++
			n := "first-" + strconv.Itoa(nonce)
			timestamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
			payload := strings.Join([]string{"nd-enrollment-v1", "POST", "/api/nd/register", device, key, timestamp, n}, "\n")
			got := w.SignedOut().Do("POST", "/api/nd/register", `{"public_key":"`+key+`"}`, append([]string{"X-Device-Id", device,
				"X-ND-Enrollment-Timestamp", timestamp, "X-ND-Enrollment-Nonce", n,
				"X-ND-Enrollment-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte(payload)))}, headers...)...)
			if got.Status != 200 && strings.Contains(got.Body, "device_token") {
				t.Errorf("%s: a refusal with a device token: %s", device, got.Body)
			}
			return got.Status
		}
		storedKey := func(device string) string {
			t.Helper()
			var pk any
			if err := w.DB.QueryRow(ctx, "SELECT pk FROM peer WHERE id = ?", device).Scan(&pk); err != nil {
				t.Fatal(err)
			}
			switch v := pk.(type) {
			case string:
				return v
			case []byte:
				return string(v)
			}
			return ""
		}

		other, otherKey := newKey()
		own, ownKey := newKey()
		ownBytes, _ := base64.StdEncoding.DecodeString(own)
		exec("INSERT INTO peer (id, info) VALUES ('ROWDEV1', '{}')")
		exec("INSERT INTO peer (id, info) VALUES ('SRVDEV1', '{}')")
		exec("INSERT INTO peer (id, info) VALUES ('APRDEV1', '{}')")
		exec("INSERT INTO pending_registrations (device_id, status) VALUES ('APRDEV0', 'approved')")
		exec("INSERT INTO pending_registrations (device_id, public_key, status) VALUES ('APRDEV1', ?, 'approved')", own)
		exec("INSERT INTO pending_registrations (device_id, public_key, status) VALUES ('APRDEV2', ?, 'approved')", own)
		for _, id := range []string{"SRVDEV1", "SRVDEV2"} {
			exec("INSERT INTO peers (id) VALUES (?)", id)
			exec("INSERT INTO server_config (key, value) VALUES (?, ?)", "device_public_key_"+id, own)
		}
		exec("INSERT INTO peers (id, pk) VALUES ('SRVDEV3', ?)", ownBytes)

		for _, device := range []string{"ROWDEV1", "SRVDEV1", "SRVDEV2", "SRVDEV3", "APRDEV0", "APRDEV1", "APRDEV2"} {
			token := deviceToken(t, w, "tok-"+device, device)
			for range 2 {
				if got := register(device, other, otherKey); got != 403 {
					t.Errorf("%s with another key: %d, want 403", device, got)
				}
			}
			if got, err := w.Server.Deps().Authn.RequireDeviceToken(ctx, "Bearer "+token); err != nil || got.DeviceID != device {
				t.Errorf("%s lost its token: %v", device, err)
			}
			var headers []string
			if device == "SRVDEV3" {
				if got := register(device, own, ownKey); got != 403 {
					t.Errorf("%s with only the signal server's key: %d, want 403", device, got)
				}
			}
			if device == "ROWDEV1" || device == "APRDEV0" || device == "SRVDEV3" {
				headers = []string{"Authorization", "Bearer " + token}
			}
			if got := register(device, own, ownKey, headers...); got != 200 {
				t.Errorf("%s with its own key: %d, want 200", device, got)
			}
			if got := storedKey(device); got != own {
				t.Errorf("%s: stored key %q, want its own", device, got)
			}
			for _, value := range []string{`"no key"`, `12`, `["` + other + `"]`} {
				w.SignedOut().Do("POST", "/api/nd/register", `{"public_key":`+value+`}`, "X-Device-Id", device)
				if got := storedKey(device); got != own {
					t.Errorf("%s after public_key %s: stored key %q, want its own", device, value, got)
				}
			}
		}
		api.On("GET /api/enrollment/mode", 200, `{"mode":"open"}`)
		if got := register("FREEDEV1", other, otherKey); got != 200 {
			t.Errorf("a device nobody knows, with the proof of its key: %d, want 200", got)
		}
	})
}

// TestKnownDeviceRegistersWithoutItsProof: a registration that names a
// device the server knows, without the device's token, an approval or a
// key the server has, redeems no enrollment token, gets no device token
// and leaves the device's own token alone.
func TestKnownDeviceRegistersWithoutItsProof(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"ND_REGISTER_RATE_LIMIT_MAX": "1000"}})
		ctx := context.Background()
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := w.DB.Exec(ctx, query, args...); err != nil {
				t.Fatal(err)
			}
		}
		public, private, _ := ed25519.GenerateKey(nil)
		key := base64.StdEncoding.EncodeToString(public)
		template := strings.Repeat("k", 64)
		exec("INSERT INTO agent_templates (name, enrollment_token) VALUES ('kiosk', ?)", template)
		exec("INSERT INTO peers (id) VALUES ('SRVDEV1')")
		exec("INSERT INTO peers (id, pk) VALUES ('SRVDEV2', ?)", []byte(public))
		exec("INSERT INTO pending_registrations (device_id, status) VALUES ('APRDEV1', 'approved')")

		own := map[string]string{}
		for _, device := range []string{"SRVDEV1", "SRVDEV2", "TOKDEV1", "APRDEV1"} {
			token, err := w.Server.Deps().Authn.IssueDeviceToken(ctx, device, "test")
			if err != nil || token == "" {
				t.Fatalf("token of %s: %q, %v", device, token, err)
			}
			own[device] = token
		}
		own["OLDTOK1"] = deviceToken(t, w, "tok-OLDTOK1", "OLDTOK1")

		register := func(device, body string, headers ...string) routetest.Answer {
			return w.SignedOut().Do("POST", "/api/nd/register", body, append([]string{"X-Device-Id", device}, headers...)...)
		}
		check := func(device, body string, want int, headers ...string) {
			t.Helper()
			got := register(device, body, headers...)
			if got.Status != want || strings.Contains(got.Body, "device_token") {
				t.Errorf("%s with %s: %d %s, want %d and no device token", device, body, got.Status, got.Body, want)
			}
			if auth, err := w.Server.Deps().Authn.RequireDeviceToken(ctx, "Bearer "+own[device]); err != nil || auth.DeviceID != device {
				t.Errorf("%s lost its token after %s: %v", device, body, err)
			}
			var redeemed int
			if err := w.DB.QueryRow(ctx, "SELECT COUNT(*) FROM agent_templates WHERE COALESCE(enrolled_device_id, '') <> ''").Scan(&redeemed); err != nil || redeemed != 0 {
				t.Errorf("%s with %s: %d enrollment tokens redeemed (%v), want none", device, body, redeemed, err)
			}
		}
		for _, device := range []string{"SRVDEV1", "SRVDEV2", "TOKDEV1", "OLDTOK1"} {
			check(device, `{"enrollment_token":"`+template+`"}`, 403)
			check(device, `{"enrollment_token":"`+template+`","public_key":"no key"}`, 403)
		}
		// The key is no secret: naming it without a signature is no proof
		check("SRVDEV2", `{"enrollment_token":"`+template+`","public_key":"`+key+`"}`, 403)
		for _, device := range []string{"TOKDEV1", "OLDTOK1"} {
			timestamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
			payload := strings.Join([]string{"nd-enrollment-v1", "POST", "/api/nd/register", device, key, timestamp, "n-" + device}, "\n")
			check(device, `{"public_key":"`+key+`"}`, 403, "X-ND-Enrollment-Timestamp", timestamp, "X-ND-Enrollment-Nonce", "n-"+device,
				"X-ND-Enrollment-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte(payload))))
		}
		check("APRDEV1", `{"enrollment_token":"`+template+`"}`, 200)

		if got := register("NEWDEV1", `{"enrollment_token":"`+template+`"}`); got.Status != 200 || !strings.Contains(got.Body, "device_token") {
			t.Errorf("a device nobody knows with the enrollment token: %d %s, want 200 and a device token", got.Status, got.Body)
		}
	})
}

// TestFirstUUIDOfAKnownDevice: the uuid of a known device without one is
// stored when the request brings the device's token or a proof made with
// its key, and left out otherwise; the token also changes the uuid of a
// device without a key.
func TestFirstUUIDOfAKnownDevice(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		api := routetest.NewAPI().On("GET /api/enrollment/mode", 200, `{"mode":"open"}`)
		w := routetest.New(t, routetest.Options{DB: db, API: api, Env: map[string]string{"ND_REGISTER_RATE_LIMIT_MAX": "1000"}})
		ctx := context.Background()
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := w.DB.Exec(ctx, query, args...); err != nil {
				t.Fatal(err)
			}
		}
		public, private, _ := ed25519.GenerateKey(nil)
		key := base64.StdEncoding.EncodeToString(public)
		exec("INSERT INTO peer (id, info) VALUES ('ROWDEV1', '{}')")
		exec("INSERT INTO peer (id, pk, info) VALUES ('KEYDEV1', ?, '{}')", key)
		exec("INSERT INTO pending_registrations (device_id, status) VALUES ('APRDEV1', 'approved')")
		register := func(device, uuid string, want int, stored string, headers ...string) {
			t.Helper()
			got := w.SignedOut().Do("POST", "/api/nd/register", `{"uuid":"`+uuid+`"}`, append([]string{"X-Device-Id", device}, headers...)...)
			if got.Status != want {
				t.Errorf("%s with uuid %s: %d %s, want %d", device, uuid, got.Status, got.Body, want)
			}
			var have string
			if err := w.DB.QueryRow(ctx, "SELECT COALESCE(uuid, '') FROM peer WHERE id = ?", device).Scan(&have); err != nil || have != stored {
				t.Errorf("%s with uuid %s: stored %q (%v), want %q", device, uuid, have, err, stored)
			}
		}
		for _, device := range []string{"ROWDEV1", "APRDEV1"} {
			token := []string{"Authorization", "Bearer " + deviceToken(t, w, "tok-"+device, device)}
			register(device, "uuid-x", 200, "")
			register(device, "uuid-1", 200, "uuid-1", token...)
			register(device, "uuid-x", 409, "uuid-1")
			register(device, "uuid-2", 200, "uuid-2", token...)
		}

		register("KEYDEV1", "uuid-x", 200, "")
		timestamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		payload := strings.Join([]string{"nd-enrollment-v1", "POST", "/api/nd/register", "KEYDEV1", key, timestamp, "n-1"}, "\n")
		register("KEYDEV1", "uuid-1", 200, "uuid-1", "X-ND-Enrollment-Timestamp", timestamp, "X-ND-Enrollment-Nonce", "n-1",
			"X-ND-Enrollment-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte(payload))))
	})
}

// TestNewDeviceInEachEnrollmentMode: a new device registers with the proof of
// its key in open mode, and with an approval or an enrollment token in the
// other modes. A refused one leaves nothing behind. ND_REGISTER_ALLOW_OPEN
// lets it in without a device token.
func TestNewDeviceInEachEnrollmentMode(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) { proofOfANewKey(t, db, false) })
	storetest.Each(t, func(t *testing.T, db *store.DB) { proofOfANewKey(t, db, true) })
}

func proofOfANewKey(t *testing.T, db *store.DB, allowOpen bool) {
	t.Helper()
	db = storetest.Prepare(t, db, storetest.GoServerFirst)
	ctx := context.Background()
	public, private, _ := ed25519.GenerateKey(nil)
	key := base64.StdEncoding.EncodeToString(public)
	template := strings.Repeat("k", 64)
	api := routetest.NewAPI()
	env := map[string]string{"ND_REGISTER_RATE_LIMIT_MAX": "1000"}
	if allowOpen {
		env["ND_REGISTER_ALLOW_OPEN"] = "true"
	}
	w := routetest.New(t, routetest.Options{DB: db, API: api, Env: env})
	nonce := 0
	register := func(device, extra string) routetest.Answer {
		nonce++
		n := "mode-" + strconv.Itoa(nonce)
		timestamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		payload := strings.Join([]string{"nd-enrollment-v1", "POST", "/api/nd/register", device, key, timestamp, n}, "\n")
		return w.SignedOut().Do("POST", "/api/nd/register", `{"public_key":"`+key+`"`+extra+`}`, "X-Device-Id", device,
			"X-ND-Enrollment-Timestamp", timestamp, "X-ND-Enrollment-Nonce", n,
			"X-ND-Enrollment-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte(payload))))
	}
	count := func(query, device string) (n int) {
		t.Helper()
		if err := w.DB.QueryRow(ctx, query, device).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	check := func(name, device string, got routetest.Answer, status int, token bool) {
		t.Helper()
		if got.Status != status || strings.Contains(got.Body, "device_token") != token {
			t.Errorf("%s: %d %s, want %d and a device token %v", name, got.Status, got.Body, status, token)
		}
		tokens := count("SELECT COUNT(*) FROM device_tokens WHERE peer_id = ?", device)
		rows := count("SELECT COUNT(*) FROM peer WHERE id = ?", device)
		if (tokens > 0) != token || (rows > 0) != (status == 200) {
			t.Errorf("%s: %d device tokens and %d device rows", name, tokens, rows)
		}
	}

	if allowOpen {
		api.On("GET /api/enrollment/mode", 200, `{"mode":"locked"}`)
		check("ND_REGISTER_ALLOW_OPEN", "ALLOWDEV1", register("ALLOWDEV1", ""), 200, false)
		return
	}
	for _, statement := range []string{
		"INSERT INTO agent_templates (name, enrollment_token) VALUES ('kiosk', '" + template + "')",
		"INSERT INTO pending_registrations (device_id, public_key, status) VALUES ('LANDEV1', '" + key + "', 'approved')",
		"INSERT INTO server_config (key, value) VALUES ('pending_device_WAITDEV1', '{}'), ('rejected_device_REJDEV1', '{}')",
	} {
		if _, err := w.DB.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"managed", "locked"} {
		api.On("GET /api/enrollment/mode", 200, `{"mode":"`+mode+`"}`)
		check(mode, "NEW"+mode, register("NEW"+mode, ""), 403, false)
	}
	check("locked, approved with its key", "LANDEV1", register("LANDEV1", ""), 200, false)
	check("locked, with an enrollment token", "TPLDEV1", register("TPLDEV1", `,"enrollment_token":"`+template+`"`), 200, true)
	api.On("GET /api/enrollment/mode", 500, `{"error":"unread"}`)
	check("mode unread", "NEWUNREAD", register("NEWUNREAD", ""), 503, false)
	api.On("GET /api/enrollment/mode", 200, `{"mode":"open"}`)
	check("open", "NEWOPEN", register("NEWOPEN", ""), 200, true)
	check("open, waits for approval", "WAITDEV1", register("WAITDEV1", ""), 403, false)
	check("open, rejected", "REJDEV1", register("REJDEV1", ""), 403, false)
}

// TestKnownDeviceGetsANewToken: a known device that proves its key gets a
// device token with an enrollment token, an approval of its key, its key on
// the server or a live token of its registration, and in open mode with the
// proof alone.
func TestKnownDeviceGetsANewToken(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		api := routetest.NewAPI().On("GET /api/enrollment/mode", 200, `{"mode":"managed"}`)
		w := routetest.New(t, routetest.Options{DB: db, API: api, Env: map[string]string{"ND_REGISTER_RATE_LIMIT_MAX": "1000"}})
		ctx := context.Background()
		public, private, _ := ed25519.GenerateKey(nil)
		other, _, _ := ed25519.GenerateKey(nil)
		key, otherKey := base64.StdEncoding.EncodeToString(public), base64.StdEncoding.EncodeToString(other)
		template := strings.Repeat("k", 64)
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := w.DB.Exec(ctx, query, args...); err != nil {
				t.Fatal(err)
			}
		}
		exec("INSERT INTO agent_templates (name, enrollment_token) VALUES ('kiosk', ?)", template)
		nonce := 0
		register := func(device, extra string, want int, token bool) {
			t.Helper()
			nonce++
			n := "back-" + strconv.Itoa(nonce)
			timestamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
			payload := strings.Join([]string{"nd-enrollment-v1", "POST", "/api/nd/register", device, key, timestamp, n}, "\n")
			got := w.SignedOut().Do("POST", "/api/nd/register", `{"public_key":"`+key+`"`+extra+`}`, "X-Device-Id", device,
				"X-ND-Enrollment-Timestamp", timestamp, "X-ND-Enrollment-Nonce", n,
				"X-ND-Enrollment-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte(payload))))
			if got.Status != want || strings.Contains(got.Body, "device_token") != token {
				t.Errorf("%s: %d %s, want %d and a device token %v", device, got.Status, got.Body, want, token)
			}
		}
		for _, id := range []string{"ALONE1", "TPLBACK1", "APPROVE1", "APPROVE2", "SERVER1", "SERVER2", "SERVER3", "LIVE1"} {
			exec("INSERT INTO peer (id, pk, info) VALUES (?, ?, '{}')", id, key)
		}
		exec("INSERT INTO pending_registrations (device_id, public_key, status) VALUES ('APPROVE1', ?, 'approved'), ('APPROVE2', ?, 'approved')", key, otherKey)
		exec("INSERT INTO peers (id, pk) VALUES ('SERVER1', ?)", []byte(public))
		exec("INSERT INTO peers (id) VALUES ('SERVER2'), ('SERVER3')")
		exec("INSERT INTO server_config (key, value) VALUES ('device_public_key_SERVER2', ?)", key)
		if _, err := w.Server.Deps().Authn.IssueDeviceToken(ctx, "LIVE1", authn.NoteRegistrationToken); err != nil {
			t.Fatal(err)
		}

		register("ALONE1", "", 403, false)
		register("TPLBACK1", `,"enrollment_token":"`+template+`"`, 200, true)
		register("APPROVE1", "", 200, true)
		register("APPROVE2", "", 403, false)
		register("SERVER1", "", 200, true)
		register("SERVER2", "", 200, true)
		register("SERVER3", "", 403, false)
		register("LIVE1", "", 200, true)
		api.On("GET /api/enrollment/mode", 500, `{"error":"unread"}`)
		register("ALONE1", "", 503, false)
		register("SERVER1", "", 200, true)
		api.On("GET /api/enrollment/mode", 200, `{"mode":"open"}`)
		register("ALONE1", "", 200, true)
	})
}
