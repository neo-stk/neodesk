package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// newPairingTestServer builds a server with a real DB but no listener; handlers are
// exercised directly so the test does not depend on port availability in CI.
func newPairingTestServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.DefaultConfig()
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	return New(cfg, database, peer.NewMap(), nil, "1.0.0-test")
}

func pairingPost(t *testing.T, srv *Server, handler http.HandlerFunc, body any) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(payload))
	req.RemoteAddr = "203.0.113.7:12345"
	rec := httptest.NewRecorder()
	srv.rateLimitPublic(srv.pairingLimiter, handler)(rec, req)
	return rec
}

func mintCode(t *testing.T, srv *Server, label string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"label":"`+label+`"}`))
	req.RemoteAddr = "203.0.113.7:12345"
	rec := httptest.NewRecorder()
	srv.handleCreatePairingCode(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint status %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Code      string `json:"code"`
		ExpiresIn int    `json:"expires_in_seconds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Code) != pairingCodeLen {
		t.Fatalf("code %q is not %d characters", out.Code, pairingCodeLen)
	}
	if out.ExpiresIn != int(pairingCodeTTL.Seconds()) {
		t.Fatalf("expires_in_seconds=%d", out.ExpiresIn)
	}
	return out.Code
}

func TestPairingCodeFormatAndNormalization(t *testing.T) {
	for _, valid := range []string{"ABC234", "abc234", "AB C-234", "a2b3c4"} {
		if !validPairingCodeFormat(valid) {
			t.Fatalf("expected %q to normalize to a valid code", valid)
		}
	}
	// Ambiguous characters are not part of the alphabet, so they are rejected rather than
	// silently guessed: the operator reads the code off the screen.
	for _, invalid := range []string{"", "ABC23", "ABC2345", "ABC23O", "ABC23L", "ABC$34", "abcI23"} {
		if validPairingCodeFormat(invalid) {
			t.Fatalf("expected %q to be rejected", invalid)
		}
	}
	if got := normalizePairingCode("a-b c"); got != "ABC" {
		t.Fatalf("normalize: %q", got)
	}
}

func TestPairingCodeUsesUnambiguousAlphabet(t *testing.T) {
	seen := map[rune]bool{}
	for i := 0; i < 200; i++ {
		code, err := generatePairingCode()
		if err != nil {
			t.Fatal(err)
		}
		if len(code) != pairingCodeLen {
			t.Fatalf("length %d for %q", len(code), code)
		}
		for _, r := range code {
			// Crockford excludes these so a printed code has one reading.
			if strings.ContainsRune("01OILU", r) {
				t.Fatalf("code %q contains an ambiguous character %q", code, r)
			}
			seen[r] = true
		}
	}
	if len(seen) < 20 {
		t.Fatalf("alphabet looks truncated: only %d distinct symbols over 200 codes", len(seen))
	}
}

func TestPairingCodeIsStoredHashedOnly(t *testing.T) {
	srv := newPairingTestServer(t)
	code := mintCode(t, srv, "laptop")

	configs, err := srv.db.ListConfigByPrefix(pairingCodePrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(configs) != 1 {
		t.Fatalf("expected 1 stored code, got %d", len(configs))
	}
	for _, cfg := range configs {
		if strings.Contains(cfg.Value, code) {
			t.Fatalf("plaintext code leaked into server_config value %q", cfg.Value)
		}
	}
	if srv.loadPairingRecord(pairingCodeHash(code)) == nil {
		t.Fatal("expected a record under the hashed code")
	}
}

func TestPairingRedeemConsumesCode(t *testing.T) {
	srv := newPairingTestServer(t)
	code := mintCode(t, srv, "desk")

	body := map[string]any{
		"code":      code,
		"device_id": "100200300",
		"hostname":  "workstation",
		"platform":  "Windows",
		"version":   "1.5.0",
	}
	first := pairingPost(t, srv, srv.handlePairingRedeem, body)
	if first.Code != http.StatusOK {
		t.Fatalf("first redeem status %d: %s", first.Code, first.Body.String())
	}
	var payload struct {
		Success    bool           `json:"success"`
		Enrollment map[string]any `json:"enrollment"`
		Connection map[string]any `json:"connection"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Success {
		t.Fatalf("redeem did not succeed: %s", first.Body.String())
	}
	if payload.Enrollment["status"] != "approved" {
		t.Fatalf("enrollment status %v", payload.Enrollment["status"])
	}
	// The client needs the connection bundle to configure itself without typing ports.
	for _, key := range []string{"signal", "relay", "api"} {
		if _, ok := payload.Connection[key]; !ok {
			t.Fatalf("connection bundle missing %q: %v", key, payload.Connection)
		}
	}

	// Single use: the same code is rejected afterwards with the same body a never-existing
	// code produces, so a prober cannot distinguish the two.
	second := pairingPost(t, srv, srv.handlePairingRedeem, body)
	if second.Code != http.StatusUnauthorized {
		t.Fatalf("second redeem status %d: %s", second.Code, second.Body.String())
	}
	unknown := pairingPost(t, srv, srv.handlePairingRedeem, map[string]any{
		"code": "ABC234X", "device_id": "100200301",
	})
	if unknown.Body.String() != second.Body.String() {
		t.Fatalf("used and unknown codes are distinguishable:\nused=%s\nunknown=%s",
			second.Body.String(), unknown.Body.String())
	}
}

// waitsForAll holds the reads of a pairing code until as many as wait have
// read it, so that all of them find it usable, or until goOn.
type waitsForAll struct {
	db.Database
	left *atomic.Int32
	all  chan struct{}
	once *sync.Once
}

func newWaitsForAll(database db.Database, wait int32) waitsForAll {
	w := waitsForAll{Database: database, left: &atomic.Int32{}, all: make(chan struct{}), once: &sync.Once{}}
	w.left.Store(wait)
	return w
}

func (w waitsForAll) goOn() { w.once.Do(func() { close(w.all) }) }

func (w waitsForAll) GetConfig(key string) (string, error) {
	value, err := w.Database.GetConfig(key)
	if strings.HasPrefix(key, pairingCodePrefix) {
		if w.left.Add(-1) <= 0 {
			w.goOn()
		}
		<-w.all
	}
	return value, err
}

// A code for one use pairs one device, also when two ask at the same moment.
func TestPairingCodePairsOneDevice(t *testing.T) {
	srv := newPairingTestServer(t)
	code := mintCode(t, srv, "desk")
	srv.db = newWaitsForAll(srv.db, 2)
	answers := make(chan int, 2)
	for _, id := range []string{"100200311", "100200312"} {
		go func() {
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"code":"`+code+`","device_id":"`+id+`"}`))
			rec := httptest.NewRecorder()
			srv.handlePairingRedeem(rec, req)
			answers <- rec.Code
		}()
	}
	got := []int{<-answers, <-answers}
	slices.Sort(got)
	if !slices.Equal(got, []int{http.StatusOK, http.StatusUnauthorized}) {
		t.Errorf("two redeems of one use: %v, want one 200 and one 401", got)
	}
}

func TestPairingRedeemRejectsExpiredCode(t *testing.T) {
	srv := newPairingTestServer(t)
	code := mintCode(t, srv, "expired")
	hash := pairingCodeHash(code)
	record := srv.loadPairingRecord(hash)
	if record == nil {
		t.Fatal("missing record")
	}
	record.ExpiresAt = time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	if err := srv.storePairingRecord(hash, record); err != nil {
		t.Fatal(err)
	}

	rec := pairingPost(t, srv, srv.handlePairingRedeem, map[string]any{
		"code": code, "device_id": "100200302",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired code status %d", rec.Code)
	}
	if srv.loadPairingRecord(hash) != nil {
		t.Fatal("expired code must be deleted on first use")
	}
}

func TestPairingRedeemRespectsDeviceBans(t *testing.T) {
	srv := newPairingTestServer(t)
	code := mintCode(t, srv, "banned")
	if err := srv.db.UpsertPeer(&db.Peer{ID: "100200303", Status: "OFFLINE"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.BanPeer("100200303", "test"); err != nil {
		t.Fatal(err)
	}
	rec := pairingPost(t, srv, srv.handlePairingRedeem, map[string]any{
		"code": code, "device_id": "100200303",
	})
	// A valid code does not bypass the ban.
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "banned") {
		t.Fatalf("expected a ban rejection, got %s", rec.Body.String())
	}
}

func TestPairingConfigPreviewDoesNotConsumeCode(t *testing.T) {
	srv := newPairingTestServer(t)
	code := mintCode(t, srv, "preview")

	for i := 0; i < 2; i++ {
		rec := pairingPost(t, srv, srv.handlePairingConfigPreview, map[string]any{"code": code})
		if rec.Code != http.StatusOK {
			t.Fatalf("preview %d status %d: %s", i, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "connection") {
			t.Fatalf("preview missing connection bundle: %s", rec.Body.String())
		}
	}
	rec := pairingPost(t, srv, srv.handlePairingRedeem, map[string]any{
		"code": code, "device_id": "100200304",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("redeem after preview status %d", rec.Code)
	}
}

func TestPairingListAndRevoke(t *testing.T) {
	srv := newPairingTestServer(t)
	mintCode(t, srv, "one")
	mintCode(t, srv, "two")

	listRec := httptest.NewRecorder()
	srv.handleListPairingCodes(listRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status %d", listRec.Code)
	}
	var listed struct {
		Codes []map[string]any `json:"codes"`
		Count int              `json:"count"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.Count != 2 {
		t.Fatalf("expected 2 live codes, got %d", listed.Count)
	}
	// The listing must never contain the plaintext code.
	for _, item := range listed.Codes {
		if _, ok := item["code"]; ok {
			t.Fatalf("listing exposed a plaintext code: %v", item)
		}
	}

	id, _ := listed.Codes[0]["id"].(string)
	delReq := httptest.NewRequest(http.MethodDelete, "/api/pairing/codes/"+id, nil)
	delReq.SetPathValue("id", id)
	delRec := httptest.NewRecorder()
	srv.handleDeletePairingCode(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("revoke status %d: %s", delRec.Code, delRec.Body.String())
	}

	missingReq := httptest.NewRequest(http.MethodDelete, "/api/pairing/codes/nope", nil)
	missingReq.SetPathValue("id", "nope")
	missingRec := httptest.NewRecorder()
	srv.handleDeletePairingCode(missingRec, missingReq)
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown id, got %d", missingRec.Code)
	}
}

func TestPairingRedeemIsRateLimited(t *testing.T) {
	srv := newPairingTestServer(t)
	// The limiter allows 10/min per IP; within 12 attempts one must be refused.
	for i := 0; i < 12; i++ {
		rec := pairingPost(t, srv, srv.handlePairingRedeem, map[string]any{
			"code": "ABC234", "device_id": "100200310",
		})
		if rec.Code == http.StatusTooManyRequests {
			if i < 10 {
				t.Fatalf("rate limited after only %d attempts", i+1)
			}
			return
		}
	}
	t.Fatal("expected a 429 within 12 attempts")
}

func TestPairingRejectsMalformedCodeWithoutTouchingStore(t *testing.T) {
	srv := newPairingTestServer(t)
	rec := pairingPost(t, srv, srv.handlePairingRedeem, map[string]any{
		"code": "!!!", "device_id": "100200311",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", rec.Code)
	}
	configs, _ := srv.db.ListConfigByPrefix(pairingCodePrefix)
	if len(configs) != 0 {
		t.Fatalf("malformed input created %d records", len(configs))
	}
}

// A device redeems its code before it has any credential, so both pairing
// routes must pass the API's sign-in check on the listening server. A
// valid code got 401 "Invalid or missing credentials" on the Docker
// install, the same answer as a wrong code from the handler (BUGS L379),
// so the test redeems a valid one and wants 200.
func TestPairingRedeemRouteIsPublic(t *testing.T) {
	cfg := config.DefaultConfig()
	database := testSetupDB(t)
	defer database.Close()
	cfg.APIPort = 19891
	srv := New(cfg, database, peer.NewMap(), nil, "1.0.0-test")
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	time.Sleep(80 * time.Millisecond)
	code := mintCode(t, srv, "public")

	base := fmt.Sprintf("http://127.0.0.1:%d/api", cfg.APIPort)
	for _, c := range []struct{ path, body string }{
		{"/pairing/config", `{"code":"` + code + `"}`},
		{"/pairing/redeem", `{"code":"` + code + `","device_id":"100200390"}`},
	} {
		resp, err := http.Post(base+c.path, "application/json", strings.NewReader(c.body))
		if err != nil {
			t.Fatalf("POST %s: %v", c.path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("POST %s with a valid code: %d %s", c.path, resp.StatusCode, body)
		}
	}
}

// Pairing and onboard codes stored before the upgrade hold whole-second
// times: the lists answer them as API times and sort them by the instant,
// not by the text, where "…10:00:00Z" sorts after "…10:00:00.500Z".
func TestCodeListsAnswerStoredTimesAsAPITimes(t *testing.T) {
	srv := newPairingTestServer(t)
	expires := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	for i, r := range []pairingRecord{
		{ID: "older", Label: "older", CreatedAt: "2026-12-02T10:00:00Z", UsesLeft: 1},
		{ID: "newer", Label: "newer", CreatedAt: "2026-12-02T10:00:00.500Z", UsesLeft: 1},
		{ID: "join-older", Kind: onboardKindJoin, MaxUses: 1, CreatedAt: "2026-12-02T10:00:00Z", UsesLeft: 1},
		{ID: "join-newer", Kind: onboardKindJoin, MaxUses: 1, CreatedAt: "2026-12-02T10:00:00.500Z", UsesLeft: 1},
	} {
		r.ExpiresAt = expires.Format(time.RFC3339)
		if err := srv.storePairingRecord(fmt.Sprintf("hash-%d", i), &r); err != nil {
			t.Fatal(err)
		}
	}
	wantExpires := httpx.ISOTime(expires)

	rec := httptest.NewRecorder()
	srv.handleListPairingCodes(rec, httptest.NewRequest(http.MethodGet, "/api/pairing/codes", nil))
	var pairing struct {
		Codes []struct {
			ID        string `json:"id"`
			CreatedAt string `json:"created_at"`
			ExpiresAt string `json:"expires_at"`
		} `json:"codes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pairing); err != nil || len(pairing.Codes) != 2 {
		t.Fatalf("pairing codes: %s", rec.Body.String())
	}
	if c := pairing.Codes; c[0].ID != "older" || c[0].CreatedAt != "2026-12-02T10:00:00.000Z" || c[1].CreatedAt != "2026-12-02T10:00:00.500Z" || c[0].ExpiresAt != wantExpires {
		t.Errorf("pairing codes, oldest first: %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.handleOnboardList(rec, httptest.NewRequest(http.MethodGet, "/api/onboard/codes?kind=join", nil))
	var onboard struct {
		Codes []struct {
			ID        string `json:"id"`
			CreatedAt string `json:"created_at"`
			ExpiresAt string `json:"expires_at"`
		} `json:"codes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &onboard); err != nil || len(onboard.Codes) != 2 {
		t.Fatalf("onboard codes: %s", rec.Body.String())
	}
	if c := onboard.Codes; c[0].ID != "join-newer" || c[1].CreatedAt != "2026-12-02T10:00:00.000Z" || c[1].ExpiresAt != wantExpires {
		t.Errorf("onboard codes, newest first: %s", rec.Body.String())
	}
}
