package recordings_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
)

var langDir = filepath.Join("..", "..", "static", "files", "lang")

// A made-up API server with three computers: PC1 in Acme, PC2 without an
// organization, PC3 in Acme with "Allow session recording" off in its
// organization's policy.
func newWorld(t *testing.T, roles routetest.Overrides) *routetest.World {
	t.Helper()
	api := routetest.NewAPI()
	api.Fallback = func(c routetest.Call) routetest.Reply {
		switch {
		case c.Target == "/api/peers" || strings.HasPrefix(c.Target, "/api/peers?"):
			return routetest.Reply{Status: 200, Body: `{"peers":[{"id":"PC1","hostname":"pc-one","org_id":"acme"},{"id":"PC2","hostname":"pc-two"},{"id":"PC3","hostname":"pc-three","org_id":"acme"}]}`}
		case strings.HasPrefix(c.Target, "/api/guest/access-links/validate"):
			// guest links: tok-rec records its sessions, tok-plain doesn't; both reach PC1 only
			q := c.Target[strings.Index(c.Target, "?")+1:]
			record := strings.Contains(q, "token=tok-rec")
			if !strings.Contains(q, "token=tok-rec") && !strings.Contains(q, "token=tok-plain") {
				return routetest.Reply{Status: 200, Body: `{"valid":false,"error":"invalid or expired guest link"}`}
			}
			if strings.Contains(q, "peer_id=") && !strings.Contains(q, "peer_id=PC1") {
				return routetest.Reply{Status: 200, Body: `{"valid":false,"error":"device not allowed"}`}
			}
			body := `{"id":"link-1","valid":true,"peer_ids":["PC1"],"created_by":"e2e_operator","created_by_id":5,"label":"Vera Visitor"`
			if record {
				body += `,"record":true`
			}
			return routetest.Reply{Status: 200, Body: body + `}`}
		case c.Target == "/api/peers/PC3/policy":
			return routetest.Reply{Status: 200, Body: `{"device_id":"PC3","org_id":"org-3","policies":{"features":{"allow_recording":false},"security":{"allow_uninstall":true}},"shell":{"user":"","allowed":true,"login":"account","files_allowed":true}}`}
		case c.Target == "/api/peers/PC4/policy":
			return routetest.Reply{Status: 500, Body: `{"error":"internal"}`}
		case c.Target == "/api/peers/PC5/policy":
			return routetest.Reply{Status: 200, Body: `{"device_id":"PC5","org_id":"org-3","policies":{},"policies_incomplete":true}`}
		case c.Target == "/api/peers/PC6/policy":
			return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
		case strings.HasPrefix(c.Target, "/api/peers/PC4"), strings.HasPrefix(c.Target, "/api/peers/PC5"), strings.HasPrefix(c.Target, "/api/peers/PC6"):
			return routetest.Reply{Status: 200, Body: `{"id":"` + strings.TrimPrefix(c.Target, "/api/peers/") + `","org_id":"acme"}`}
		case strings.HasSuffix(c.Target, "/policy"):
			return routetest.Reply{Status: 200, Body: `{}`}
		case strings.HasPrefix(c.Target, "/api/peers/PC1"):
			return routetest.Reply{Status: 200, Body: `{"id":"PC1","hostname":"pc-one","org_id":"acme"}`}
		case strings.HasPrefix(c.Target, "/api/peers/PC2"):
			return routetest.Reply{Status: 200, Body: `{"id":"PC2","hostname":"pc-two"}`}
		case strings.HasPrefix(c.Target, "/api/peers/PC3"):
			return routetest.Reply{Status: 200, Body: `{"id":"PC3","hostname":"pc-three","org_id":"acme"}`}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	return worldOf(t, api, roles)
}

func worldOf(t *testing.T, api *routetest.API, roles routetest.Overrides) *routetest.World {
	t.Helper()
	return routetest.New(t, routetest.Options{
		API:    api,
		Roles:  roles,
		Config: func(cfg *config.Config) { cfg.LangDir = langDir },
	})
}

type envelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error"`
	Code    string          `json:"code"`
	Size    int64           `json:"size_bytes"`
}

func read(t *testing.T, a routetest.Answer) envelope {
	t.Helper()
	var e envelope
	if err := json.Unmarshal([]byte(a.Body), &e); err != nil {
		t.Fatalf("answer %d %q: %v", a.Status, a.Body, err)
	}
	return e
}

type recording struct {
	ID        string `json:"id"`
	DeviceID  string `json:"device_id"`
	State     string `json:"state"`
	Size      int64  `json:"size_bytes"`
	Username  string `json:"username"`
	Encrypted bool   `json:"encrypted"`
	Source    string `json:"source"`
	Kind      string `json:"kind"`
}

func startRecording(t *testing.T, a *routetest.Agent, device, kind string) recording {
	t.Helper()
	got := a.Do("POST", "/api/recordings", `{"device_id":"`+device+`","kind":"`+kind+`"}`)
	if got.Status != 200 {
		t.Fatalf("start: %d %s", got.Status, got.Body)
	}
	var data struct {
		Recording recording `json:"recording"`
	}
	if err := json.Unmarshal(read(t, got).Data, &data); err != nil {
		t.Fatal(err)
	}
	return data.Recording
}

func upload(a *routetest.Agent, id string, pos int64, data string, ms int) routetest.Answer {
	return a.Do("PUT", "/api/recordings/"+id+"/upload/"+strconv.FormatInt(pos, 10), data,
		"Content-Type", "application/octet-stream", "X-Recording-Ms", strconv.Itoa(ms))
}

func audit(w *routetest.World, action string) []string {
	var out []string
	for _, row := range w.AuditRows() {
		if strings.HasPrefix(row, action+"|") {
			out = append(out, row)
		}
	}
	return out
}

// TestBrowserRecordingUploadsInPieces: the viewer starts a recording, the
// pieces arrive in order, a piece out of order gets the size to go on
// from, the end finishes it, and the console plays it back with ranges.
func TestBrowserRecordingUploadsInPieces(t *testing.T) {
	w := newWorld(t, routetest.Overrides{"operator": {"device.shell": true}})
	op := w.As("operator")
	rec := startRecording(t, op, "PC1", "terminal")
	if rec.State != "recording" || rec.Username != "e2e_operator" || !rec.Encrypted || rec.Kind != "terminal" {
		t.Fatalf("started: %+v", rec)
	}
	header := `{"version":2,"width":80,"height":24}` + "\n"
	if got := upload(op, rec.ID, 0, header, 0); got.Status != 200 {
		t.Fatalf("piece 1: %d %s", got.Status, got.Body)
	}
	got := upload(op, rec.ID, 5, "junk", 0)
	if e := read(t, got); got.Status != 409 || e.Code != "recording_piece_order" || e.Size != int64(len(header)) {
		t.Fatalf("a piece out of order: %d %s", got.Status, got.Body)
	}
	event := `[0.5,"o","hello\r\n"]` + "\n"
	if got := upload(op, rec.ID, int64(len(header)), event, 500); got.Status != 200 {
		t.Fatalf("piece 2: %d %s", got.Status, got.Body)
	}
	other := w.As("global_admin")
	if got := upload(other, rec.ID, int64(len(header+event)), "x", 0); got.Status != 403 {
		t.Fatalf("someone else's piece: %d %s", got.Status, got.Body)
	}
	if got := op.Do("POST", "/api/recordings/"+rec.ID+"/end", `{"duration_ms":600}`); got.Status != 200 {
		t.Fatalf("end: %d %s", got.Status, got.Body)
	}

	admin := w.As("super_admin")
	media := admin.Do("GET", "/api/recordings/"+rec.ID+"/media", "")
	if media.Status != 200 || media.Body != header+event || media.Header.Get("Content-Type") != "application/x-asciicast" {
		t.Fatalf("media: %d %q %s", media.Status, media.Body, media.Header.Get("Content-Type"))
	}
	part := admin.Do("GET", "/api/recordings/"+rec.ID+"/media", "", "Range", "bytes=1-8")
	if part.Status != http.StatusPartialContent || part.Body != header[1:9] {
		t.Fatalf("range: %d %q", part.Status, part.Body)
	}
	if n := len(audit(w, "recording_watched")); n != 1 {
		t.Fatalf("watching with a seek wrote %d audit entries, want 1", n)
	}
	// Pieces the server can't read (gone, or sealed with another key)
	// answer an error at once instead of 200 and a body that never comes
	// (#666)
	if err := os.RemoveAll(filepath.Join(w.DataDir, "recordings")); err != nil {
		t.Fatal(err)
	}
	gone := admin.Do("GET", "/api/recordings/"+rec.ID+"/media", "")
	if e := read(t, gone); gone.Status != http.StatusConflict || e.Code != "recording_unreadable" {
		t.Fatalf("media without its pieces: %d %s", gone.Status, gone.Body)
	}
	if n := len(audit(w, "recording_started")); n != 1 {
		t.Fatalf("recording_started entries: %d", n)
	}
}

// TestPermissionsOfTheConsole: an operator (no recording permissions by
// default) can't list, play, download or delete; download and delete each
// need their own permission and write their audit entry.
func TestPermissionsOfTheConsole(t *testing.T) {
	w := newWorld(t, routetest.Overrides{"viewer": {"recording.view": true}, "operator": {"recording.view": true, "recording.download": true}})
	rec := startRecording(t, w.As("super_admin"), "PC1", "terminal")
	if got := w.As("guest_issuer").Do("GET", "/api/recordings", ""); got.Status != 403 {
		t.Fatalf("list without recording.view: %d", got.Status)
	}
	viewer := w.As("viewer")
	if got := viewer.Do("GET", "/api/recordings?session_id=abc", ""); got.Status != 400 || read(t, got).Code != "recording_bad_session" {
		t.Fatalf("a session_id that isn't a number: %d %s", got.Status, got.Body)
	}
	list := viewer.Do("GET", "/api/recordings?device=pc-one", "")
	if list.Status != 200 || !strings.Contains(list.Body, rec.ID) {
		t.Fatalf("list: %d %s", list.Status, list.Body)
	}
	if got := viewer.Do("GET", "/api/recordings/"+rec.ID+"/download", ""); got.Status != 403 {
		t.Fatalf("download without recording.download: %d", got.Status)
	}
	got := w.As("operator").Do("GET", "/api/recordings/"+rec.ID+"/download", "")
	if got.Status != 200 || !strings.HasPrefix(got.Header.Get("Content-Disposition"), "attachment; filename=neodesk-PC1-") {
		t.Fatalf("download: %d %v", got.Status, got.Header)
	}
	if got := w.As("operator").Do("DELETE", "/api/recordings/"+rec.ID, ""); got.Status != 403 {
		t.Fatalf("delete without recording.delete: %d", got.Status)
	}
	if got := w.As("global_admin").Do("DELETE", "/api/recordings/"+rec.ID, ""); got.Status != 200 {
		t.Fatalf("delete: %d %s", got.Status, got.Body)
	}
	if got := viewer.Do("GET", "/api/recordings/"+rec.ID, ""); got.Status != 404 {
		t.Fatalf("a deleted recording: %d", got.Status)
	}
	if len(audit(w, "recording_downloaded")) != 1 || len(audit(w, "recording_deleted")) != 1 {
		t.Fatalf("audit: %v", w.AuditRows())
	}
}

// opens is what each permission opens in the browser, as the kinds of its
// recordings. The gates are requireRemoteAccess (routes/remote), the browser
// bridge (wsrelay), the sockets of remoterelay, cdapproxy and meshcentral, and
// the shell of Headless (routes/onboard).
var opens = map[string][]string{
	"device.connect":        {"screen", "mesh"},
	"remote_target.connect": {"rdp", "vnc"},
	"device.shell":          {"terminal"},
	"agent.terminal":        {"terminal"},
	"cdap.terminal":         {"terminal", "screen"},
	"cdap.command":          {"screen"},
	"mesh.terminal":         {"terminal"},
}

// opensNothing are the permissions that open no session the browser records.
// cdap.files, mesh.files and agent.files send files.
const opensNothing = `
	device.view guest.create device.edit device.delete device.ban device.change_id device.connection_mode
	device.signin_use device.signin_manage device.password_set device.password_use device.password_view
	device.fields_edit device.fields_restricted device.security_view device.respond device.isolate
	remote_target.view remote_target.edit remote_target.delete remote_target.test
	user.view user.create user.edit user.delete user.security user.impersonate user.personal_data
	server.config server.keys server.attestation
	org.create org.edit org.delete org.manage_users org.manage_devices
	audit.view audit.verify metrics.view blocklist.edit
	cdap.view cdap.files mesh.files mesh.power agent.files
	enrollment.manage enrollment.approve
	chat.support chat.team chat.assign chat.canned_manage chat.teams_manage
	branding.edit billing.view billing.manage billing.reports billing.export
	recording.view recording.download recording.delete recording.manage recording.hold
	wazuh.manage`

// TestEveryPermissionThatOpensASessionReadsTheRule: an account with only one
// permission reads the rule of a device when that permission opens a session,
// and records the kinds it opens and no other. A new permission has to be
// named above.
func TestEveryPermissionThatOpensASessionReadsTheRule(t *testing.T) {
	nothing := strings.Fields(opensNothing)
	for _, p := range auth.AllPermissions {
		if _, ok := opens[p]; ok == slices.Contains(nothing, p) {
			t.Errorf("%s: name it either in opens, with the kinds of its sessions, or in opensNothing", p)
		}
	}
	for p, kinds := range opens {
		t.Run(p, func(t *testing.T) {
			only := map[string]bool{}
			for _, other := range auth.AllPermissions {
				only[other] = other == p
			}
			account := newWorld(t, routetest.Overrides{"operator": only}).As("operator")
			if got := account.Do("GET", "/api/recordings/rule?device_id=PC1", ""); got.Status != 200 {
				t.Errorf("the rule: %d %s", got.Status, got.Body)
			}
			for _, kind := range []string{"screen", "rdp", "vnc", "mesh", "terminal"} {
				want := 403
				if slices.Contains(kinds, kind) {
					want = 200
				}
				if got := account.Do("POST", "/api/recordings", `{"device_id":"PC1","kind":"`+kind+`"}`); got.Status != want {
					t.Errorf("a recording of kind %s: %d, want %d: %s", kind, got.Status, want, got.Body)
				}
			}
		})
	}
}

// TestShellAccountRecordsItsTerminals: an account with only Open a shell on
// devices gets the rule, starts the recording of a terminal, uploads it and
// ends it. It reads no recording, and without the permission there is no rule.
// A role without See devices opens a terminal by its address, so the same goes
// for it.
func TestShellAccountRecordsItsTerminals(t *testing.T) {
	t.Run("with See devices", func(t *testing.T) { shellAccountRecords(t, true) })
	t.Run("without See devices", func(t *testing.T) { shellAccountRecords(t, false) })
}

func shellAccountRecords(t *testing.T, view bool) {
	only := map[string]bool{}
	for _, p := range auth.AllPermissions {
		only[p] = p == "device.shell" || view && p == "device.view"
	}
	w := newWorld(t, routetest.Overrides{"operator": only})
	if got := w.As("super_admin").Do("PUT", "/api/recordings/rules", `{"scope":"org","scope_id":"acme","mode":"always","retention_days":30}`); got.Status != 200 {
		t.Fatalf("rule: %d %s", got.Status, got.Body)
	}
	shell := w.As("operator")
	if got := shell.Do("GET", "/api/recordings/rule?device_id=PC1", ""); got.Status != 200 || !strings.Contains(got.Body, `"must_record":true`) {
		t.Fatalf("the rule of a device: %d %s", got.Status, got.Body)
	}
	rec := startRecording(t, shell, "PC1", "terminal")
	const cast = `{"version":2,"width":80,"height":24}` + "\n"
	if got := upload(shell, rec.ID, 0, cast, 10); got.Status != 200 {
		t.Errorf("a piece of its recording: %d %s", got.Status, got.Body)
	}
	if got := shell.Do("POST", "/api/recordings/"+rec.ID+"/end", `{"duration_ms":10}`); got.Status != 200 {
		t.Errorf("the end of its recording: %d %s", got.Status, got.Body)
	}
	if got := w.As("super_admin").Do("GET", "/api/recordings/"+rec.ID+"/media", ""); got.Status != 200 || got.Body != cast {
		t.Errorf("the recording: %d %q", got.Status, got.Body)
	}
	for _, path := range []string{"/api/recordings", "/api/recordings/rules", "/api/recordings/" + rec.ID, "/api/recordings/" + rec.ID + "/media"} {
		if got := shell.Do("GET", path, ""); got.Status != 403 {
			t.Errorf("GET %s: %d", path, got.Status)
		}
	}
	only["device.shell"] = false
	if got := newWorld(t, routetest.Overrides{"operator": only}).As("operator").Do("GET", "/api/recordings/rule?device_id=PC1", ""); got.Status != 403 {
		t.Errorf("without Open a shell on devices: %d", got.Status)
	}
}

// TestRulesDecide: off refuses a recording; always says must_record; the
// organization's "Allow session recording" off wins over always.
func TestRulesDecide(t *testing.T) {
	w := newWorld(t, nil)
	admin := w.As("super_admin")
	if got := admin.Do("PUT", "/api/recordings/rules", `{"scope":"org","scope_id":"acme","mode":"always","retention_days":30}`); got.Status != 200 {
		t.Fatalf("rule: %d %s", got.Status, got.Body)
	}
	if got := admin.Do("PUT", "/api/recordings/rules", `{"scope":"device","scope_id":"PC2","mode":"off"}`); got.Status != 200 {
		t.Fatalf("rule: %d %s", got.Status, got.Body)
	}
	op := w.As("operator")
	rule := func(device string) map[string]any {
		got := op.Do("GET", "/api/recordings/rule?device_id="+device, "")
		if got.Status != 200 {
			t.Fatalf("rule of %s: %d %s", device, got.Status, got.Body)
		}
		var out map[string]any
		_ = json.Unmarshal(read(t, got).Data, &out)
		return out
	}
	if r := rule("PC1"); r["mode"] != "always" || r["must_record"] != true || r["retention_days"] != float64(30) {
		t.Fatalf("PC1: %v", r)
	}
	if r := rule("PC3"); r["mode"] != "off" || r["policy_forbids"] != true || r["must_record"] != false {
		t.Fatalf("PC3: %v", r)
	}
	// A policy that can't be read, or not all of it, leaves the rule unknown
	for _, device := range []string{"PC4", "PC5"} {
		got := op.Do("GET", "/api/recordings/rule?device_id="+device, "")
		if e := read(t, got); got.Status != 503 || e.Code != "recording_rule_unread" || got.Header.Get("Retry-After") == "" {
			t.Errorf("%s, whose policy can't be read: %d %s", device, got.Status, got.Body)
		}
	}
	if r := rule("PC6"); r["mode"] != "always" || r["policy_forbids"] == true {
		t.Errorf("PC6, which has no policy: %v", r)
	}
	got := op.Do("POST", "/api/recordings", `{"device_id":"PC2","kind":"screen"}`)
	if e := read(t, got); got.Status != 409 || e.Code != "recording_off" {
		t.Fatalf("recording with the rule off: %d %s", got.Status, got.Body)
	}
	if got := op.Do("PUT", "/api/recordings/rules", `{"scope":"server","mode":"off"}`); got.Status != 403 {
		t.Fatalf("an operator edits rules: %d", got.Status)
	}
	if got := admin.Do("PUT", "/api/recordings/rules", `{"scope":"device","scope_id":"PC2","mode":"sometimes"}`); got.Status != 400 {
		t.Fatalf("a bad mode: %d", got.Status)
	}
	for _, scope := range []string{"device", "group", "org"} {
		got := admin.Do("DELETE", "/api/recordings/rules/"+scope, "")
		if e := read(t, got); got.Status != 400 || e.Code != "recording_bad_setting" {
			t.Fatalf("delete a %s rule without scope_id: %d %s", scope, got.Status, got.Body)
		}
	}
	if got := admin.Do("DELETE", "/api/recordings/rules/device?scope_id=PC2", ""); got.Status != 200 {
		t.Fatalf("delete rule: %d %s", got.Status, got.Body)
	}
	if r := rule("PC2"); r["mode"] != "on_request" || r["source"] != "default" {
		t.Fatalf("PC2 after the delete: %v", r)
	}
	if len(audit(w, "recording_rule_saved")) != 2 || len(audit(w, "recording_rule_deleted")) != 1 {
		t.Fatalf("audit: %v", w.AuditRows())
	}
}

// TestWatermarkReachesTheViewer: the rule the viewer reads when a session
// starts says whether it draws the watermark, resolved from the rules;
// "Allow session recording" off in the policy doesn't take it away; a
// guest link's viewer gets the link's label as the name to show. The
// rules API keeps and lists the value and refuses one it doesn't know.
func TestWatermarkReachesTheViewer(t *testing.T) {
	w := newWorld(t, nil)
	admin := w.As("super_admin")
	op := w.As("operator")
	ruleOf := func(a *routetest.Agent, path string) map[string]any {
		t.Helper()
		got := a.Do("GET", path, "")
		if got.Status != 200 {
			t.Fatalf("%s: %d %s", path, got.Status, got.Body)
		}
		var out map[string]any
		_ = json.Unmarshal(read(t, got).Data, &out)
		return out
	}
	if r := ruleOf(op, "/api/recordings/rule?device_id=PC1"); r["watermark"] != false {
		t.Fatalf("watermark without a rule: %v", r)
	}
	if got := admin.Do("PUT", "/api/recordings/rules", `{"scope":"org","scope_id":"acme","watermark":"on"}`); got.Status != 200 || !strings.Contains(got.Body, `"watermark":"on"`) {
		t.Fatalf("rule: %d %s", got.Status, got.Body)
	}
	if got := admin.Do("PUT", "/api/recordings/rules", `{"scope":"device","scope_id":"PC2","watermark":"maybe"}`); got.Status != 400 {
		t.Fatalf("a bad watermark: %d %s", got.Status, got.Body)
	}
	if r := ruleOf(op, "/api/recordings/rule?device_id=PC1"); r["watermark"] != true || r["mode"] != "on_request" {
		t.Fatalf("PC1 in acme: %v", r)
	}
	if r := ruleOf(op, "/api/recordings/rule?device_id=PC2"); r["watermark"] != false {
		t.Fatalf("PC2 outside acme: %v", r)
	}
	if r := ruleOf(op, "/api/recordings/rule?device_id=PC3"); r["watermark"] != true || r["policy_forbids"] != true {
		t.Fatalf("PC3 with recording forbidden: %v", r)
	}
	if _, named := ruleOf(op, "/api/recordings/rule?device_id=PC1")["guest_name"]; named {
		t.Fatal("an account's rule names a guest")
	}
	guest := w.SignedOut()
	if r := ruleOf(guest, "/api/recordings/guest/rule?device_id=PC1&guest=tok-plain"); r["watermark"] != true || r["guest_name"] != "Vera Visitor" {
		t.Fatalf("guest rule: %v", r)
	}
	if got := admin.Do("PUT", "/api/recordings/rules", `{"scope":"device","scope_id":"PC1","mode":"off","watermark":"off"}`); got.Status != 200 {
		t.Fatalf("rule: %d %s", got.Status, got.Body)
	}
	if r := ruleOf(op, "/api/recordings/rule?device_id=PC1"); r["watermark"] != false {
		t.Fatalf("PC1 with its own rule off: %v", r)
	}
	if r := ruleOf(guest, "/api/recordings/guest/rule?device_id=PC1&guest=tok-plain"); r["watermark"] != false || r["guest_name"] != nil {
		t.Fatalf("guest rule with the watermark off: %v", r)
	}
	if rows := audit(w, "recording_rule_saved"); len(rows) != 2 || !strings.Contains(rows[0], "watermark on") {
		t.Fatalf("audit: %v", rows)
	}
}

// TestAlwaysWithStorageUnreachable: with "always" and a storage the
// server can't write, the start is refused (the viewer then doesn't open
// the session) and the refusal is in the audit log.
func TestAlwaysWithStorageUnreachable(t *testing.T) {
	w := newWorld(t, nil)
	admin := w.As("super_admin")
	blocker := filepath.Join(w.DataDir, "a-file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"folder": filepath.Join(blocker, "under")})
	if got := admin.Do("PUT", "/api/recordings/storage", string(body)); got.Status != 200 {
		t.Fatalf("storage: %d %s", got.Status, got.Body)
	}
	if got := admin.Do("PUT", "/api/recordings/rules", `{"scope":"server","mode":"always"}`); got.Status != 200 {
		t.Fatalf("rule: %d %s", got.Status, got.Body)
	}
	got := w.As("operator").Do("POST", "/api/recordings", `{"device_id":"PC1","kind":"screen"}`)
	if e := read(t, got); got.Status != 503 || e.Code != "recording_storage_unreachable" {
		t.Fatalf("start: %d %s", got.Status, got.Body)
	}
	if len(audit(w, "recording_unavailable")) != 1 {
		t.Fatalf("audit: %v", w.AuditRows())
	}
	// The app is told when to send its call again
	addDeviceToken(t, w, "tok-pc1", "PC1")
	app := w.SignedOut().Do("POST", "/api/record?type=new&file=incoming_PC1_1_display0_vp9.webm", "", "Authorization", "Bearer tok-pc1")
	if app.Status != 503 || app.Header.Get("Retry-After") != "30" {
		t.Errorf("the app's start: %d %s, Retry-After %q", app.Status, app.Body, app.Header.Get("Retry-After"))
	}
	check := admin.Do("POST", "/api/recordings/storage/check", "{}")
	if !strings.Contains(check.Body, `"ok":false`) {
		t.Fatalf("check: %s", check.Body)
	}
}

// TestStorageSettingsNeverAnswerTheSecret: the S3 secret is saved but
// never answered, and the audit entry names the setting, not the value.
func TestStorageSettingsNeverAnswerTheSecret(t *testing.T) {
	w := newWorld(t, nil)
	admin := w.As("super_admin")
	got := admin.Do("PUT", "/api/recordings/storage", `{"s3":{"endpoint":"https://s3.example","bucket":"b","access_key":"AK"},"s3_secret":"very-secret-value","cap_bytes":1000}`)
	if got.Status != 200 || strings.Contains(got.Body, "very-secret-value") || !strings.Contains(got.Body, `"s3_secret_set":true`) {
		t.Fatalf("save: %d %s", got.Status, got.Body)
	}
	for _, row := range w.AuditRows() {
		if strings.Contains(row, "very-secret-value") {
			t.Fatalf("the secret is in the audit log: %s", row)
		}
	}
	if got := w.As("operator").Do("GET", "/api/recordings/storage", ""); got.Status != 403 {
		t.Fatalf("storage without server.config: %d", got.Status)
	}
	if got := admin.Do("PUT", "/api/recordings/storage", `{"storage":"ftp"}`); got.Status != 400 {
		t.Fatalf("a bad storage: %d", got.Status)
	}
}

// addDeviceToken gives device dev the access token tok.
func addDeviceToken(t *testing.T, w *routetest.World, tok, dev string) {
	t.Helper()
	if _, err := w.DB.Exec(context.Background(), "INSERT INTO access_tokens (token, token_hash, user_id, client_id, client_uuid, expires_at, token_kind) VALUES (?, ?, 5, ?, '', '2999-01-01 00:00:00', 'device')",
		tok, authn.HashAccessToken(tok), dev); err != nil {
		t.Fatal(err)
	}
}

func clientPost(t *testing.T, w *routetest.World, tok, query string, body []byte) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", "http://"+w.Addr()+"/api/record?"+query, bytes.NewReader(body))
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

// TestClientUploadIsTheRustDeskRecordUpload: the app uploads new, parts
// and the tail as the RustDesk client does; the tail rewrites the header
// and ends the recording. Without a device token nothing is taken, and a
// device whose rule is off is refused with "error", which stops the app's
// upload.
func TestClientUploadIsTheRustDeskRecordUpload(t *testing.T) {
	w := newWorld(t, nil)
	addDeviceToken(t, w, "tok-pc1", "PC1")
	addDeviceToken(t, w, "tok-pc2", "PC2")
	file := "incoming_PC1_20261129090000123_display0_vp9.webm"
	if status, body := clientPost(t, w, "", "type=new&file="+file, nil); status != 401 || !strings.Contains(body, `"error"`) {
		t.Fatalf("no token: %d %s", status, body)
	}
	if status, body := clientPost(t, w, "tok-pc1", "type=new&file="+file, nil); status != 200 || strings.Contains(body, `"error"`) {
		t.Fatalf("new: %d %s", status, body)
	}
	if status, body := clientPost(t, w, "tok-pc1", "type=part&file="+file+"&offset=0&length=10", []byte("OLDHEADER!")); status != 200 {
		t.Fatalf("part: %d %s", status, body)
	}
	if status, body := clientPost(t, w, "tok-pc1", "type=part&file="+file+"&offset=10&length=6", []byte("frames")); status != 200 {
		t.Fatalf("part 2: %d %s", status, body)
	}
	if status, body := clientPost(t, w, "tok-pc2", "type=part&file="+file+"&offset=16&length=1", []byte("x")); status != 404 {
		t.Fatalf("another device's file: %d %s", status, body)
	}
	if status, body := clientPost(t, w, "tok-pc1", "type=tail&file="+file+"&offset=0&length=10", []byte("NEWHEADER!")); status != 200 {
		t.Fatalf("tail: %d %s", status, body)
	}
	// The app may send its tail again when the answer got lost; the finished
	// recording takes no other one and isn't the app's to remove
	if status, body := clientPost(t, w, "tok-pc1", "type=tail&file="+file+"&offset=0&length=10", []byte("NEWHEADER!")); status != 200 {
		t.Fatalf("the same tail again: %d %s", status, body)
	}
	if status, body := clientPost(t, w, "tok-pc1", "type=tail&file="+file+"&offset=0&length=10", []byte("ANOTHERONE")); status != 409 || !strings.Contains(body, `"recording_ended"`) {
		t.Fatalf("another tail: %d %s", status, body)
	}
	if status, body := clientPost(t, w, "tok-pc1", "type=remove&file="+file, nil); status != 200 || strings.Contains(body, `"error"`) {
		t.Fatalf("remove after the end: %d %s", status, body)
	}
	list := w.As("super_admin").Do("GET", "/api/recordings?device_id=PC1", "")
	var data struct {
		Recordings []recording `json:"recordings"`
	}
	_ = json.Unmarshal(read(t, list).Data, &data)
	if len(data.Recordings) != 1 || data.Recordings[0].State != "finished" || data.Recordings[0].Source != "client" {
		t.Fatalf("list: %s", list.Body)
	}
	media := w.As("super_admin").Do("GET", "/api/recordings/"+data.Recordings[0].ID+"/media", "")
	if media.Body != "NEWHEADER!frames" || media.Header.Get("Content-Type") != "video/webm" {
		t.Fatalf("media: %q %s", media.Body, media.Header.Get("Content-Type"))
	}
	if got := w.As("super_admin").Do("PUT", "/api/recordings/rules", `{"scope":"device","scope_id":"PC2","mode":"off"}`); got.Status != 200 {
		t.Fatal(got.Body)
	}
	if status, body := clientPost(t, w, "tok-pc2", "type=new&file=incoming_PC2_1_display0_vp9.webm", nil); status != 409 || !strings.Contains(body, `"error"`) {
		t.Fatalf("new with the rule off: %d %s", status, body)
	}
	if status, body := clientPost(t, w, "tok-pc1", "type=new&file=../../etc/passwd.webm", nil); status != 400 {
		t.Fatalf("a path as file name: %d %s", status, body)
	}
}

// Parts count against the room for uploads on this port too: without room a
// part is refused before it is read, and one that came through the client
// API port isn't counted twice.
func TestClientUploadNeedsRoom(t *testing.T) {
	w := newWorld(t, nil)
	addDeviceToken(t, w, "tok-pc1", "PC1")
	const file = "incoming_PC1_1_display0_vp9.webm"
	if status, body := clientPost(t, w, "tok-pc1", "type=new&file="+file, nil); status != 200 {
		t.Fatalf("new: %d %s", status, body)
	}
	room := w.Server.Deps().Limits.Uploads
	room.Wait = time.Millisecond
	other := httptest.NewRequest("POST", "/api/record", nil)
	other.ContentLength = 2 * recordings.MaxPiece
	held, done, ok := room.Hold(other, "203.0.113.5", "PC1", other.ContentLength)
	if !ok {
		t.Fatal("no room at the start")
	}
	if _, _, again := room.Hold(held, "203.0.113.5", "PC1", other.ContentLength); !again {
		t.Error("a request that has its room is counted again")
	}
	const part = "type=part&file=" + file + "&offset=0&length=4"
	if status, body := clientPost(t, w, "tok-pc1", part, []byte("part")); status != 503 || !strings.Contains(body, `"error"`) {
		t.Errorf("without room: %d %s", status, body)
	}
	done()
	for range 2 {
		if status, body := clientPost(t, w, "tok-pc1", part, []byte("part")); status != 200 {
			t.Errorf("with room: %d %s", status, body)
		}
	}
}

// TestOnlyItsComputerGoesOnWithARecording: a recording the server ended for lack
// of pieces goes on with the next piece of its computer, with an audit entry,
// and with nobody else's.
func TestOnlyItsComputerGoesOnWithARecording(t *testing.T) {
	w := newWorld(t, nil)
	addDeviceToken(t, w, "tok-pc1", "PC1")
	addDeviceToken(t, w, "tok-pc2", "PC2")
	const file = "incoming_PC1_1_display0_vp9.webm"
	const next = "type=part&file=" + file + "&offset=4&length=4"
	for _, call := range []string{"type=new&file=" + file, "type=part&file=" + file + "&offset=0&length=4"} {
		if status, body := clientPost(t, w, "tok-pc1", call, []byte("part")[:4*strings.Count(call, "type=part")]); status != 200 {
			t.Fatalf("%s: %d %s", call, status, body)
		}
	}
	list := func() string { return w.As("super_admin").Do("GET", "/api/recordings?device_id=PC1", "").Body }
	started := list()[strings.Index(list(), `"started_at"`):][:40]
	if _, err := w.DB.Exec(context.Background(), `UPDATE recording_recordings SET state = 'interrupted', ended_ms = last_ms, duration_ms = 9, end_reason = 'no_pieces'`); err != nil {
		t.Fatal(err)
	}
	if status, body := clientPost(t, w, "tok-pc2", next, []byte("more")); status != 404 || !strings.Contains(list(), `"state":"interrupted"`) {
		t.Errorf("another computer: %d %s, list %s", status, body, list())
	}
	for range 2 {
		if status, body := clientPost(t, w, "tok-pc1", next, []byte("more")); status != 200 {
			t.Errorf("its computer: %d %s", status, body)
		}
	}
	if now := list(); !strings.Contains(now, `"state":"recording"`) || !strings.Contains(now, `"ended_at":null`) || !strings.Contains(now, `"size_bytes":8`) || !strings.Contains(now, started) {
		t.Errorf("the list: %s, want it as before the end, %s", now, started)
	}
	// Cut differently, it hears where to go on
	if status, body := clientPost(t, w, "tok-pc1", "type=part&file="+file+"&offset=4&length=2", []byte("mo")); status != 409 || !strings.Contains(body, `"code":"recording_piece_order","size_bytes":8`) {
		t.Errorf("a piece cut differently: %d %s", status, body)
	}
	if rows := audit(w, "recording_started"); len(rows) != 2 || !strings.Contains(rows[0]+rows[1], "goes on") {
		t.Errorf("audit entries: %v", rows)
	}
}

// TestAnUploadComesAgainWhenTheServerCantTell: a database that fails for a
// moment and a policy that can't be read are no refusal: the computer is told to
// come again, and the same call goes through then.
func TestAnUploadComesAgainWhenTheServerCantTell(t *testing.T) {
	w := newWorld(t, nil)
	addDeviceToken(t, w, "tok-pc1", "PC1")
	addDeviceToken(t, w, "tok-pc5", "PC5")
	again := func(tok, query string, body []byte) {
		t.Helper()
		req, _ := http.NewRequest("POST", "http://"+w.Addr()+"/api/record?"+query, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if raw, _ := io.ReadAll(res.Body); res.StatusCode != 503 || res.Header.Get("Retry-After") == "" || !strings.Contains(string(raw), `"error"`) {
			t.Errorf("%s: %d %s, Retry-After %q", query, res.StatusCode, raw, res.Header.Get("Retry-After"))
		}
	}
	rename := func(from, to string) {
		t.Helper()
		if _, err := w.DB.Exec(context.Background(), `ALTER TABLE `+from+` RENAME TO `+to); err != nil {
			t.Fatal(err)
		}
	}
	const file = "incoming_PC1_1_display0_vp9.webm"
	const piece = "type=part&file=" + file + "&offset=0&length=4"
	if status, body := clientPost(t, w, "tok-pc1", "type=new&file="+file, nil); status != 200 {
		t.Fatalf("new: %d %s", status, body)
	}
	rename("recording_pieces", "away")
	again("tok-pc1", piece, []byte("webm"))
	rename("away", "recording_pieces")
	if status, body := clientPost(t, w, "tok-pc1", piece, []byte("webm")); status != 200 {
		t.Errorf("the same piece: %d %s", status, body)
	}
	again("tok-pc5", "type=new&file="+file, nil)
}

// TestDeviceRule: the app reads its own rule with its token.
func TestDeviceRule(t *testing.T) {
	w := newWorld(t, nil)
	addDeviceToken(t, w, "tok-pc1", "PC1")
	if got := w.As("super_admin").Do("PUT", "/api/recordings/rules", `{"scope":"device","scope_id":"PC1","mode":"always"}`); got.Status != 200 {
		t.Fatal(got.Body)
	}
	got := w.SignedOut().Do("GET", "/api/nd/recording-rule", "", "Authorization", "Bearer tok-pc1")
	if got.Status != 200 || !strings.Contains(got.Body, `"must_record":true`) || !strings.Contains(got.Body, `"device_id":"PC1"`) {
		t.Fatalf("rule: %d %s", got.Status, got.Body)
	}
	if !strings.Contains(got.Body, `"can_record":true`) {
		t.Fatalf("rule without can_record: %s", got.Body)
	}
	if got := w.As("super_admin").Do("PUT", "/api/recordings/storage", `{"cap_bytes":1}`); got.Status != 200 {
		t.Fatal(got.Body)
	}
	if got := w.As("super_admin").Do("PUT", "/api/recordings/rules", `{"scope":"device","scope_id":"PC1","mode":"always"}`); got.Status != 200 {
		t.Fatal(got.Body)
	}
	// One recording fills a one-byte cap
	rec := startRecording(t, w.As("super_admin"), "PC1", "terminal")
	if got := upload(w.As("super_admin"), rec.ID, 0, "x", 0); got.Status != 200 {
		t.Fatal(got.Body)
	}
	full := w.SignedOut().Do("GET", "/api/nd/recording-rule", "", "Authorization", "Bearer tok-pc1")
	if !strings.Contains(full.Body, `"can_record":false`) || !strings.Contains(full.Body, `"reason":"recording_storage_full"`) {
		t.Fatalf("rule with the storage full: %s", full.Body)
	}
	if got := w.SignedOut().Do("GET", "/api/nd/recording-rule", ""); got.Status != 401 {
		t.Fatalf("no token: %d", got.Status)
	}
}

// TestTheRuleReadComesAgainWhenTheServerCantTell: while the server can't read
// the computer, its policy, its organizations or its groups, the app gets no
// rule but 503, and a new recording waits as well. After that the rule is the
// one of before.
func TestTheRuleReadComesAgainWhenTheServerCantTell(t *testing.T) {
	api := routetest.NewAPI()
	broken := ""
	api.Fallback = func(c routetest.Call) routetest.Reply {
		switch {
		case broken != "" && c.Target == broken:
			return routetest.Reply{Status: 500, Body: `{"error":"internal"}`}
		case c.Target == "/api/peers/PC1/policy":
			return routetest.Reply{Status: 200, Body: `{}`}
		case strings.HasPrefix(c.Target, "/api/peers/PC1"):
			return routetest.Reply{Status: 200, Body: `{"id":"PC1","hostname":"pc-one"}`}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	w := worldOf(t, api, nil)
	addDeviceToken(t, w, "tok-pc1", "PC1")
	if got := w.As("super_admin").Do("PUT", "/api/recordings/rules", `{"scope":"server","mode":"always"}`); got.Status != 200 {
		t.Fatalf("rule: %d %s", got.Status, got.Body)
	}
	exec := func(query string) {
		t.Helper()
		if _, err := w.DB.Exec(context.Background(), query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE IF NOT EXISTS org_devices (org_id TEXT NOT NULL, device_id TEXT NOT NULL)`)
	read := func() (int, string, string) {
		req, _ := http.NewRequest("GET", "http://"+w.Addr()+"/api/nd/recording-rule", nil)
		req.Header.Set("Authorization", "Bearer tok-pc1")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header.Get("Retry-After"), string(raw)
	}
	for _, c := range []struct{ name, api, stop, restart string }{
		{"the computer", "/api/peers/PC1", "", ""},
		{"its policy", "/api/peers/PC1/policy", "", ""},
		{"its organizations", "", `ALTER TABLE org_devices RENAME COLUMN org_id TO away`, `ALTER TABLE org_devices RENAME COLUMN away TO org_id`},
		{"its groups", "", `ALTER TABLE device_group_members RENAME COLUMN peer_id TO away`, `ALTER TABLE device_group_members RENAME COLUMN away TO peer_id`},
	} {
		t.Run(c.name, func(t *testing.T) {
			broken = c.api
			if c.stop != "" {
				exec(c.stop)
			}
			status, wait, body := read()
			if status != 503 || wait == "" || strings.Contains(body, `"mode"`) {
				t.Errorf("the rule: %d %s, Retry-After %q", status, body, wait)
			}
			if status, body := clientPost(t, w, "tok-pc1", "type=new&file=a.webm", nil); status != 503 {
				t.Errorf("a new recording: %d %s", status, body)
			}
			broken = ""
			if c.restart != "" {
				exec(c.restart)
			}
			if status, _, body := read(); status != 200 || !strings.Contains(body, `"must_record":true`) {
				t.Errorf("the rule after that: %d %s", status, body)
			}
		})
	}
}

// TestGuestLinkSessionsAreRecorded: a guest link's session is recorded
// when the rule says always, or on request with a link that asks for it
// (A297). Its upload token takes pieces and the end of its own recording
// only, reads nothing, and is useless once the recording ended.
func TestGuestLinkSessionsAreRecorded(t *testing.T) {
	w := newWorld(t, nil)
	guest := w.SignedOut()
	rule := func(token string) string {
		return guest.Do("GET", "/api/recordings/guest/rule?device_id=PC1&guest="+token, "").Body
	}
	if body := rule("tok-plain"); !strings.Contains(body, `"mode":"off"`) {
		t.Fatalf("on request without the link asking: %s", body)
	}
	if body := rule("tok-rec"); !strings.Contains(body, `"must_record":true`) {
		t.Fatalf("on request with the link asking: %s", body)
	}
	if got := guest.Do("GET", "/api/recordings/guest/rule?device_id=PC2&guest=tok-rec", ""); got.Status != 401 {
		t.Fatalf("a device the link doesn't reach: %d %s", got.Status, got.Body)
	}
	if got := guest.Do("GET", "/api/recordings/guest/rule?device_id=PC1&guest=nope", ""); got.Status != 401 {
		t.Fatalf("a link that isn't one: %d", got.Status)
	}
	if got := guest.Do("POST", "/api/recordings/guest?guest=tok-plain", `{"device_id":"PC1","kind":"screen"}`); got.Status != 409 {
		t.Fatalf("a guest recording nothing asks for: %d %s", got.Status, got.Body)
	}

	start := guest.Do("POST", "/api/recordings/guest?guest=tok-rec", `{"device_id":"PC1","kind":"screen"}`)
	if start.Status != 200 {
		t.Fatalf("guest start: %d %s", start.Status, start.Body)
	}
	var data struct {
		Recording   recording `json:"recording"`
		UploadToken string    `json:"upload_token"`
	}
	_ = json.Unmarshal(read(t, start).Data, &data)
	if data.UploadToken == "" || data.Recording.Source != "guest" || data.Recording.Username != "e2e_operator" {
		t.Fatalf("guest recording: %s", start.Body)
	}
	id := data.Recording.ID
	put := func(a *routetest.Agent, rec string, pos int, body, token string) routetest.Answer {
		h := []string{"Content-Type", "application/octet-stream"}
		if token != "" {
			h = append(h, "X-Recording-Token", token)
		}
		return a.Do("PUT", "/api/recordings/"+rec+"/upload/"+strconv.Itoa(pos), body, h...)
	}
	if got := put(guest, id, 0, "frame", data.UploadToken); got.Status != 200 {
		t.Fatalf("guest piece: %d %s", got.Status, got.Body)
	}
	if got := put(guest, id, 5, "x", ""); got.Status != 401 {
		t.Fatalf("a piece without the token: %d %s", got.Status, got.Body)
	}
	if got := put(guest, id, 5, "x", "wrong-token"); got.Status != 403 {
		t.Fatalf("a piece with a wrong token: %d %s", got.Status, got.Body)
	}
	// The token writes to no other recording, an account's included
	other := startRecording(t, w.As("super_admin"), "PC1", "terminal")
	if got := put(guest, other.ID, 0, "x", data.UploadToken); got.Status != 403 {
		t.Fatalf("the token on another recording: %d %s", got.Status, got.Body)
	}
	// An account's session doesn't write to the guest's recording either
	if got := put(w.As("super_admin"), id, 5, "x", ""); got.Status != 403 {
		t.Fatalf("an account on the guest recording: %d %s", got.Status, got.Body)
	}
	// It reads nothing
	for _, path := range []string{"/api/recordings/" + id + "/media", "/api/recordings/" + id, "/api/recordings"} {
		if got := guest.Do("GET", path, "", "X-Recording-Token", data.UploadToken); got.Status != 401 {
			t.Fatalf("reading %s with the token: %d", path, got.Status)
		}
	}
	end := guest.Do("POST", "/api/recordings/"+id+"/end", `{"duration_ms":3000}`, "X-Recording-Token", data.UploadToken)
	if end.Status != 200 {
		t.Fatalf("guest end: %d %s", end.Status, end.Body)
	}
	// It doesn't outlive the recording
	if got := put(guest, id, 5, "late", data.UploadToken); got.Status != 409 {
		t.Fatalf("a piece after the end: %d %s", got.Status, got.Body)
	}
	list := w.As("super_admin").Do("GET", "/api/recordings?device_id=PC1", "")
	if !strings.Contains(list.Body, `"guest_link":"link-1"`) {
		t.Fatalf("the list doesn't name the link: %s", list.Body)
	}
}

// TestUnrecordedSessionsAreOnRecord: a session the computer doesn't let
// be recorded is kept on record as unrecorded, from the viewer and from
// the NeoDesk app, with an audit entry.
func TestUnrecordedSessionsAreOnRecord(t *testing.T) {
	w := newWorld(t, nil)
	op := w.As("operator")
	rec := startRecording(t, op, "PC1", "screen")
	if got := op.Do("POST", "/api/recordings/"+rec.ID+"/end", `{"reason":"device_refused"}`); got.Status != 200 || !strings.Contains(got.Body, `"state":"unrecorded"`) {
		t.Fatalf("end with device_refused: %d %s", got.Status, got.Body)
	}
	addDeviceToken(t, w, "tok-pc1", "PC1")
	status, body := clientPost(t, w, "tok-pc1", "type=unrecorded", nil)
	if status != 200 || !strings.Contains(body, `"id"`) {
		t.Fatalf("client unrecorded: %d %s", status, body)
	}
	list := w.As("super_admin").Do("GET", "/api/recordings?device_id=PC1", "")
	if strings.Count(list.Body, `"state":"unrecorded"`) != 2 {
		t.Fatalf("list: %s", list.Body)
	}
	if n := len(audit(w, "recording_refused_by_device")); n != 2 {
		t.Fatalf("audit entries: %d %v", n, w.AuditRows())
	}
}

// TestViewerPiecesTakeRoomInMemory: a piece of the browser viewer is read
// when there is room for it beside the other recording uploads of its
// address.
func TestViewerPiecesTakeRoomInMemory(t *testing.T) {
	w := newWorld(t, nil)
	op := w.As("operator")
	rec := startRecording(t, op, "PC1", "screen")
	room := w.Server.Deps().Limits.Uploads
	room.Wait = 20 * time.Millisecond
	full := httptest.NewRequest("POST", "/api/record", http.NoBody)
	full.ContentLength = recordings.MaxPiece
	var done []func()
	for i := range 4 {
		_, free, ok := room.Hold(full, "127.0.0.1", "computer-"+strconv.Itoa(i), recordings.MaxPiece)
		if !ok {
			t.Fatalf("no room for upload %d", i+1)
		}
		done = append(done, free)
	}
	if got := upload(op, rec.ID, 0, "frame", 100); got.Status != 503 {
		t.Errorf("a piece without room: %d %s", got.Status, got.Body)
	}
	done[0]()
	if got := upload(op, rec.ID, 0, "frame", 100); got.Status != 200 {
		t.Errorf("the piece again with room: %d %s", got.Status, got.Body)
	}
}
