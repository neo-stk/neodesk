package limits

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
)

// deviceRequest is a request from ip with a JSON body and, when token is
// set, a bearer token.
func deviceRequest(method, target, ip, body, token string) *http.Request {
	var reader io.Reader
	if method == http.MethodPost {
		reader = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, reader)
	r.RemoteAddr = ip + ":40000"
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

// The computers of an office behind one address each get their own 60 a
// minute: a heartbeat or sysinfo call counts against the device its body
// names, a call with a bearer token against that token. Sign-in and
// enrollment still count per address (#406).
func TestClientAPICountsPerDevice(t *testing.T) {
	c := &clock{}
	var reached []string
	h := wanHandler(WANOptions{Now: c.now}, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reached = append(reached, string(body))
	})
	const office = "203.0.113.10"
	heartbeat := func(id string) func() *http.Request {
		return func() *http.Request {
			return deviceRequest("POST", "/api/heartbeat", office, `{"id":"`+id+`","cpu":1}`, "")
		}
	}
	// Ten computers, 30 heartbeats each: 300 from one address
	for i := range 10 {
		if s := statuses(h, 30, heartbeat(fmt.Sprint("12345678", i))); count(s, 200) != 30 {
			t.Fatalf("computer %d: %v", i, s)
		}
	}
	// The handler gets the body that was read for the key
	if reached[0] != `{"id":"123456780","cpu":1}` {
		t.Errorf("body handed on: %q", reached[0])
	}
	// One computer still has its own 60
	if s := statuses(h, 32, heartbeat("123456780")); slices.Index(s, 429) != 30 {
		t.Errorf("one computer: first 429 at %d, want 30", slices.Index(s, 429))
	}
	rec := hit(h, heartbeat("123456780")())
	if rec.Code != 429 || rec.Header().Get("RateLimit-Limit") != "60" || rec.Body.String() != `{"error":"Too many requests"}` {
		t.Errorf("refusal: %d %s %v", rec.Code, rec.Body.String(), rec.Header())
	}
	// The same ID from another address has a budget of its own
	if rec := hit(h, deviceRequest("POST", "/api/heartbeat", "198.51.100.20", `{"id":"123456780"}`, "")); rec.Code != 200 {
		t.Errorf("same ID elsewhere: %d", rec.Code)
	}
	// sysinfo and sysinfo_ver count per device too, by uuid without an id
	if s := statuses(h, 61, func() *http.Request {
		return deviceRequest("POST", "/api/sysinfo", office, `{"uuid":"dXVpZA=="}`, "")
	}); slices.Index(s, 429) != 60 {
		t.Errorf("sysinfo by uuid: first 429 at %d", slices.Index(s, 429))
	}
	// The address has its own 60 for calls that name no device
	if s := statuses(h, 61, func() *http.Request { return deviceRequest("GET", "/api/peers", office, "", "") }); slices.Index(s, 429) != 60 {
		t.Errorf("no device: first 429 at %d, want 60", slices.Index(s, 429))
	}
	// A heartbeat without an ID, or with one that is no ID, is the address's
	for _, body := range []string{`{}`, `{"id":"a b"}`, `{"id":7}`, `not json`} {
		if rec := hit(h, deviceRequest("POST", "/api/heartbeat", office, body, "")); rec.Code != 429 {
			t.Errorf("heartbeat %s: %d, want the address's 429", body, rec.Code)
		}
	}
	// Each signed-in app has its own 60 by its token
	for _, token := range []string{"token-a", "token-b", "token-c"} {
		if s := statuses(h, 40, func() *http.Request { return deviceRequest("GET", "/api/peers", office, "", token) }); count(s, 200) != 40 {
			t.Errorf("token %s: %v", token, s)
		}
	}
	// Enrollment counts per address, also with a token
	if rec := hit(h, deviceRequest("POST", "/api/devices/register", office, `{"id":"123456789"}`, "token-a")); rec.Code != 429 {
		t.Errorf("enrollment with a token: %d, want the address's 429", rec.Code)
	}
}

// A request that names a device still counts against a ceiling of its
// address, so that made-up IDs don't lift every limit.
func TestClientAPIAddressCeiling(t *testing.T) {
	c := &clock{}
	h := wanHandler(WANOptions{Now: c.now}, func(http.ResponseWriter, *http.Request) {})
	i := 0
	s := statuses(h, wanAddressCeiling+1, func() *http.Request {
		i++
		return deviceRequest("POST", "/api/heartbeat", "203.0.113.11", fmt.Sprintf(`{"id":"made-up-%d"}`, i), "")
	})
	if slices.Index(s, 429) != wanAddressCeiling {
		t.Errorf("first 429 at %d, want %d", slices.Index(s, 429), wanAddressCeiling)
	}
	if rec := hit(h, deviceRequest("POST", "/api/heartbeat", "198.51.100.11", `{"id":"made-up-1"}`, "")); rec.Code != 200 {
		t.Errorf("another address: %d", rec.Code)
	}
}

// The apps' audit posts name their device too: each computer behind one
// address gets its own 20 a minute, and one with a full budget doesn't
// keep the others' sessions out of the audit log.
func TestClientAPICountsAuditPostsPerDevice(t *testing.T) {
	c := &clock{}
	h := wanHandler(WANOptions{Now: c.now}, func(http.ResponseWriter, *http.Request) {})
	const office = "203.0.113.12"
	audit := func(path, id string) func() *http.Request {
		return func() *http.Request {
			return deviceRequest("POST", path, office, `{"id":"`+id+`","uuid":"dXVpZA==","conn_id":1}`, "")
		}
	}
	// One computer gets 20 a minute over the three audit paths
	for i, path := range []string{"/api/audit/conn", "/api/audit/file", "/api/audit/alarm", "/api/audit/conn"} {
		s := statuses(h, 5, audit(path, "123456780"))
		if count(s, 200) != 5 {
			t.Fatalf("post %d to %s: %v", i, path, s)
		}
	}
	rec := hit(h, audit("/api/audit/file", "123456780")())
	if rec.Code != 429 || rec.Body.String() != `{"error":"Audit rate limit exceeded"}` {
		t.Errorf("21st post: %d %s", rec.Code, rec.Body.String())
	}
	// Five more computers of the same office each still get their 20
	for i := 1; i <= 5; i++ {
		if s := statuses(h, 20, audit("/api/audit/conn", fmt.Sprint("12345678", i))); count(s, 200) != 20 {
			t.Errorf("computer %d: %v", i, s)
		}
	}
	// A post without a device ID counts per address
	noID := func() *http.Request {
		return deviceRequest("POST", "/api/audit/conn", "198.51.100.12", `{"conn_id":1}`, "")
	}
	if s := statuses(h, 21, noID); slices.Index(s, 429) != 20 {
		t.Errorf("no device: first 429 at %d, want 20", slices.Index(s, 429))
	}
}

// The Companions of an office behind one address all fetch their update
// after start-up: the files count in a budget of their own per address
// (wanCompanionUpdates), not in the address's 60, and leave those 60 to
// the address's other calls (#500).
func TestClientAPICompanionUpdatesHaveTheirOwnBudget(t *testing.T) {
	c := &clock{}
	h := wanHandler(WANOptions{Now: c.now}, func(http.ResponseWriter, *http.Request) {})
	const office = "203.0.113.13"
	files := []string{"manifest.json", "manifest.sig", "NeoDesk-Companion.msi"}
	n := 0
	download := func() *http.Request {
		f := files[n%len(files)]
		n++
		return deviceRequest("GET", "/api/companion-update/generic/companion-v0.0.15/"+f, office, "", "")
	}
	// Fifty Companions, three files each
	if s := statuses(h, 150, download); count(s, 200) != 150 {
		t.Fatalf("downloads: %v", s)
	}
	if s := statuses(h, 60, func() *http.Request { return deviceRequest("GET", "/api/peers", office, "", "") }); count(s, 200) != 60 {
		t.Errorf("the address's own 60 after the downloads: %v", s)
	}
	if s := statuses(h, wanCompanionUpdates-150+1, download); slices.Index(s, 429) != wanCompanionUpdates-150 {
		t.Errorf("first 429 of the downloads at %d, want %d", slices.Index(s, 429), wanCompanionUpdates-150)
	}
	// NeoDesk Headless takes its update from the same budget
	if s := statuses(h, 1, func() *http.Request {
		return deviceRequest("GET", "/api/headless-update/desktop-v1.7.3/SHA256SUMS", office, "", "")
	}); count(s, 429) != 1 {
		t.Errorf("an update of Headless beside the used-up budget: %v", s)
	}
}

// The apps read their device policy, recording rule and resource rules at
// the client API port, report on the resource rules there, prove their
// security chip and read their Data protection rules and report the events,
// with their device token (#481, #1465, #1464). Before, the path list
// answered 404, so a Companion on that port never got any of them.
func TestClientAPITakesTheAppsDeviceRoutes(t *testing.T) {
	h := wanHandler(WANOptions{Now: (&clock{}).now}, nil)
	const ip, token = "203.0.113.10", "tok-device"
	for _, path := range []string{"/api/nd/device-policy", "/api/nd/recording-rule", "/api/nd/resource-policy", "/api/nd/dlp-policies"} {
		if rec := hit(h, deviceRequest("GET", path, ip, "", token)); rec.Code != 200 || rec.Body.String() != "reached 0" {
			t.Errorf("GET %s: %d %s", path, rec.Code, rec.Body.String())
		}
		if rec := hit(h, deviceRequest("POST", path, ip, "{}", token)); rec.Code != 405 {
			t.Errorf("POST %s: %d, want 405", path, rec.Code)
		}
	}
	// A report with a detail of 200 characters for each of the five kinds
	kinds := []string{}
	for _, kind := range []string{"usb", "optical", "monitors", "disks", "quotas"} {
		kinds = append(kinds, `"`+kind+`":{"state":"unsupported","detail":"`+strings.Repeat("x", 200)+`"}`)
	}
	report := `{"updated_at":"2026-12-02T10:00:00Z","kinds":{` + strings.Join(kinds, ",") + `}}`
	if rec := hit(h, deviceRequest("POST", "/api/nd/resource-policy/report", ip, report, token)); rec.Code != 200 || rec.Body.String() != fmt.Sprintf("reached %d", len(report)) {
		t.Errorf("POST the report (%d bytes): %d %s", len(report), rec.Code, rec.Body.String())
	}
	if rec := hit(h, deviceRequest("POST", "/api/nd/resource-policy/report", ip, `{"x":"`+strings.Repeat("x", 5000)+`"}`, token)); rec.Code != 413 {
		t.Errorf("a report of 5 KB: %d, want 413", rec.Code)
	}
	if rec := hit(h, deviceRequest("GET", "/api/nd/resource-policy/report", ip, "", token)); rec.Code != 405 {
		t.Errorf("GET the report: %d, want 405", rec.Code)
	}
	// 50 drives with labels of 100 characters, as the apps send at most (#710)
	event := `{"kind":"usb","vendor_id":"0781","product_id":"5583","label":"` + strings.Repeat("x", 100) + `","result":"allowed","seen_at":"2026-12-04T10:00:00Z"}`
	events := `{"events":[` + strings.TrimSuffix(strings.Repeat(event+",", 50), ",") + `]}`
	if rec := hit(h, deviceRequest("POST", "/api/nd/resource-policy/events", ip, events, token)); rec.Code != 200 || rec.Body.String() != fmt.Sprintf("reached %d", len(events)) {
		t.Errorf("POST 50 drive events (%d bytes): %d %s", len(events), rec.Code, rec.Body.String())
	}
	if rec := hit(h, deviceRequest("POST", "/api/nd/resource-policy/events", ip, `{"x":"`+strings.Repeat("x", 17000)+`"}`, token)); rec.Code != 413 {
		t.Errorf("drive events of 17 KB: %d, want 413", rec.Code)
	}
	if rec := hit(h, deviceRequest("GET", "/api/nd/resource-policy/events", ip, "", token)); rec.Code != 405 {
		t.Errorf("GET the drive events: %d, want 405", rec.Code)
	}
	// The proof of the security chip (#1465)
	proof := `{"platform_data":{"attestation":{"chip_pub":"` + strings.Repeat("x", 2000) + `"}}}`
	for _, c := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", "/api/nd/attestation", proof, 200},
		{"POST", "/api/nd/attestation", `{"x":"` + strings.Repeat("x", 5000) + `"}`, 413},
		{"GET", "/api/nd/attestation", "", 405},
		{"GET", "/api/nd/attestation-challenge", "", 200},
		{"POST", "/api/nd/attestation-challenge", proof, 200},
		{"POST", "/api/nd/attestation-challenge", `{"x":"` + strings.Repeat("x", 5000) + `"}`, 413},
		{"PUT", "/api/nd/attestation-challenge", "{}", 405},
	} {
		if rec := hit(h, deviceRequest(c.method, c.path, ip, c.body, token)); rec.Code != c.status {
			t.Errorf("%s %s (%d bytes): %d %s, want %d", c.method, c.path, len(c.body), rec.Code, rec.Body.String(), c.status)
		}
	}
	// The report on the Data protection rules, and an event with its details
	// (#1464)
	for _, path := range []string{"/api/nd/dlp-policies/report", "/api/nd/dlp-events"} {
		body := `{"x":"` + strings.Repeat("x", 15000) + `"}`
		if rec := hit(h, deviceRequest("POST", path, ip, body, token)); rec.Code != 200 || rec.Body.String() != fmt.Sprintf("reached %d", len(body)) {
			t.Errorf("POST %s (%d bytes): %d %s", path, len(body), rec.Code, rec.Body.String())
		}
		if rec := hit(h, deviceRequest("POST", path, ip, `{"x":"`+strings.Repeat("x", 17000)+`"}`, token)); rec.Code != 413 {
			t.Errorf("POST %s of 17 KB: %d, want 413", path, rec.Code)
		}
		if rec := hit(h, deviceRequest("GET", path, ip, "", token)); rec.Code != 405 {
			t.Errorf("GET %s: %d, want 405", path, rec.Code)
		}
	}
}

// The apps upload their recordings at the client API port as the API port
// takes them: parts of up to 16 MB of application/octet-stream, with
// five minutes for the request (#564).
func TestClientAPITakesRecordingUploads(t *testing.T) {
	slow := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		time.Sleep(300 * time.Millisecond)
		_, _ = fmt.Fprintf(w, "reached %d %s", len(body), r.Header.Get("Content-Type"))
	}
	// A request timeout far below the handler's time: other paths run out
	h := wanHandler(WANOptions{Now: (&clock{}).now, Timeout: 50 * time.Millisecond, GatewayTimeout: true}, slow)
	const ip, token = "203.0.113.10", "tok-device"
	upload := func(target string, size int) *http.Request {
		r := httptest.NewRequest("POST", target, bytes.NewReader(bytes.Repeat([]byte{7}, size)))
		r.RemoteAddr = ip + ":40000"
		r.Header.Set("Content-Type", "application/octet-stream")
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	const piece = recordings.MaxPiece
	if wanRecordUploadLimit != recordings.MaxPiece {
		t.Fatalf("the port takes parts of %d bytes, the console of %d", wanRecordUploadLimit, recordings.MaxPiece)
	}
	if rec := hit(h, upload("/api/record?type=part&file=a.webm&offset=0&length=16000000", piece)); rec.Code != 200 || rec.Body.String() != fmt.Sprintf("reached %d application/octet-stream", piece) {
		t.Errorf("a part of 16 MB: %d %.80s", rec.Code, rec.Body.String())
	}
	if rec := hit(h, upload("/api/record?type=new&file=a.webm", 0)); rec.Code != 200 {
		t.Errorf("a new recording: %d %s", rec.Code, rec.Body.String())
	}
	if rec := hit(h, upload("/api/record?type=part&file=a.webm&offset=0&length=16000001", piece+1)); rec.Code != 413 {
		t.Errorf("a part of 16 MB and one byte: %d, want 413", rec.Code)
	}
	if rec := hit(h, deviceRequest("GET", "/api/record", ip, "", token)); rec.Code != 405 {
		t.Errorf("GET /api/record: %d, want 405", rec.Code)
	}
	// The short timeout still holds for other paths
	if rec := hit(h, deviceRequest("POST", "/api/heartbeat", ip, `{"id":"123"}`, "")); rec.Code != 504 {
		t.Errorf("a heartbeat with the slow handler: %d, want 504", rec.Code)
	}
}
