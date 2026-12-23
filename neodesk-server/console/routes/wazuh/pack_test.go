package wazuh_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// packWazuh is a manager whose content API refuses what it is sent: a
// rule file of someone else under the pack's name (foreign), or every
// upload with an XML error in Wazuh's words. hold, when set, holds every
// upload until it is closed.
func packWazuh(t *testing.T, foreign bool, hold chan struct{}) *httptest.Server {
	var mu sync.Mutex
	files := map[string]string{}
	if foreign {
		files["/rules/files/0011-neodesk_rules.xml"] = "<group name=\"mine,\"></group>\n"
	}
	recorded := recordedWazuh(t, nil)
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	failed := func(code int, msg string) map[string]any {
		return map[string]any{"data": map[string]any{"affected_items": []any{}, "total_affected_items": 0, "total_failed_items": 1,
			"failed_items": []any{map[string]any{"error": map[string]any{"code": code, "message": msg}, "id": []any{"x"}}}}, "error": 1}
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hold != nil && r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/files/") {
			<-hold
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.Contains(r.URL.Path, "/files/") && r.Method == http.MethodGet:
			if data, ok := files[r.URL.Path]; ok {
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(data))
				return
			}
			code := 1415
			switch {
			case strings.HasPrefix(r.URL.Path, "/decoders/"):
				code = 1503
			case strings.HasPrefix(r.URL.Path, "/lists/"):
				code = 1802
			}
			reply(w, failed(code, "Rules file not found"))
		case strings.Contains(r.URL.Path, "/files/") && r.Method == http.MethodPut:
			reply(w, failed(1113, "XML syntax error: (5107): Syntax error on tag 'bogus' in rule 117000"))
		case strings.Contains(r.URL.Path, "/files/") && r.Method == http.MethodDelete:
			reply(w, failed(1906, "File does not exist"))
		case r.URL.Path == "/manager/configuration":
			reply(w, map[string]any{"data": map[string]any{"affected_items": []any{map[string]any{"ruleset": map[string]any{"list": []string{"etc/lists/audit-keys"}}}},
				"total_affected_items": 1, "failed_items": []any{}}, "error": 0})
		case r.URL.Path == "/manager/configuration/validation":
			reply(w, map[string]any{"data": map[string]any{"affected_items": []any{map[string]any{"name": "manager", "status": "OK"}},
				"total_affected_items": 1, "failed_items": []any{}}, "error": 0})
		case r.URL.Path == "/logtest":
			reply(w, map[string]any{"data": map[string]any{"messages": []string{"INFO: (7202): Session initialized with token 'ab12cd34'"},
				"token": "ab12cd34", "output": map[string]any{"decoder": map[string]any{"name": "json"}}, "codemsg": 0}, "error": 0})
		case strings.HasPrefix(r.URL.Path, "/logtest/sessions/"):
			reply(w, map[string]any{"data": map[string]any{"messages": []string{}}, "error": 0})
		default:
			recorded.Config.Handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type packRun struct {
	ID        string `json:"id"`
	Operation string `json:"operation"`
	State     string `json:"state"`
	Result    string `json:"result"`
	Error     string `json:"error"`
	Stages    []struct {
		ID      string `json:"id"`
		Subject string `json:"subject"`
		State   string `json:"state"`
		Code    int    `json:"wazuh_error_code"`
	} `json:"stages"`
	Restored     bool `json:"restored"`
	AuditWritten bool `json:"audit_written"`
}

type packStatus struct {
	Shipped struct {
		Version int `json:"version"`
		Checks  int `json:"check_count"`
	} `json:"shipped"`
	Base         int      `json:"base_rule_id"`
	Run          *packRun `json:"run"`
	Running      bool     `json:"running"`
	ManagerFiles []struct {
		Name, Owner string
	} `json:"manager_files"`
}

// started reads a run's 202 answer.
func started(t *testing.T, res routetest.Answer) packRun {
	t.Helper()
	if res.Status != http.StatusAccepted {
		t.Fatalf("status %d: %s", res.Status, res.Body)
	}
	var out struct {
		Success bool    `json:"success"`
		Data    packRun `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil || !out.Success || out.Data.ID == "" || out.Data.State != "running" {
		t.Fatalf("answer %s (%v)", res.Body, err)
	}
	return out.Data
}

// ended polls the pack's status until the run with id ended.
func ended(t *testing.T, a *routetest.Agent, conn, id string) packStatus {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var st packStatus
		data(t, a.Do("GET", base+"/"+conn+"/pack", ""), &st)
		if st.Run != nil && st.Run.ID == id && !st.Running && st.Run.State == "done" && st.Run.AuditWritten {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("the run didn't end: %+v", st.Run)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// The pack's routes need server.config. A run answers 202 at once and
// the status follows it; a run that is refused or fails ends with its
// stages and its audit entry, as the person who started it. Wazuh's
// words reach neither. The restart route is gone, and the runs take no
// fields.
func TestThePackRoutes(t *testing.T) {
	w := routetest.New(t, routetest.Options{DB: storetest.Migrated(t)})
	w.Server.Deps().Integrations.UseGuard(&integrations.Guard{AllowLoopback: true})
	for _, role := range []string{"viewer", "operator"} {
		for _, req := range [][2]string{{"GET", base + "/wzc_x/pack"}, {"POST", base + "/wzc_x/pack/install"}, {"POST", base + "/wzc_x/pack/uninstall"}} {
			if res := w.As(role).Do(req[0], req[1], "{}"); res.Status != http.StatusForbidden {
				t.Errorf("%s %s %s: %d", role, req[0], req[1], res.Status)
			}
		}
	}
	a := w.As("admin")
	connect := func(srv *httptest.Server) string {
		body, _ := json.Marshal(map[string]any{"name": "Fernhill", "api_url": srv.URL, "ca_certs": caOf(srv),
			"api_user": "neodesk", "api_password": "Wazuh-Api-s3cr3t."})
		var made view
		data(t, a.Do("POST", base, string(body)), &made)
		return made.ID
	}

	// Someone else's file under the pack's name: refused, nothing written
	id := connect(packWazuh(t, true, nil))
	for _, body := range []string{`{"adopt":["x"]}`, `null`, `[]`, `"x"`, `{} {}`} {
		if res := a.Do("POST", base+"/"+id+"/pack/install", body); res.Status != http.StatusBadRequest {
			t.Errorf("body %s: %d %s", body, res.Status, res.Body)
		}
	}
	if res := a.Do("POST", base+"/"+id+"/pack/install", `[]`); !strings.Contains(res.Body, "invalid_body") {
		t.Errorf("an array: %s", res.Body)
	}
	if res := a.Do("POST", base+"/"+id+"/pack/restart", `{}`); res.Status != http.StatusNotFound && res.Status != http.StatusMethodNotAllowed {
		t.Errorf("restart: %d", res.Status)
	}
	run := started(t, a.Do("POST", base+"/"+id+"/pack/install", "{}"))
	st := ended(t, a, id, run.ID)
	if st.Run.Result != "refused" || st.Run.Operation != "install" || !strings.Contains(st.Run.Error, "0011-neodesk_rules.xml") {
		t.Fatalf("install: %+v", st.Run)
	}
	// The removal refuses as a whole while a file without the pack's
	// header stands under one of the pack's names
	run = started(t, a.Do("POST", base+"/"+id+"/pack/uninstall", "{}"))
	if st = ended(t, a, id, run.ID); st.Run.Result != "refused" || !strings.Contains(st.Run.Error, "0011-neodesk_rules.xml") {
		t.Fatalf("uninstall: %+v", st.Run)
	}
	data(t, a.Do("GET", base+"/"+id+"/pack?live=true", ""), &st)
	if st.Shipped.Version == 0 || st.Shipped.Checks == 0 || st.Base != 117000 {
		t.Errorf("status: %+v", st)
	}
	owners := map[string]string{}
	for _, f := range st.ManagerFiles {
		owners[f.Name] = f.Owner
	}
	if owners["0011-neodesk_rules.xml"] != "other" || owners["0011-neodesk_decoders.xml"] != "absent" {
		t.Errorf("manager files: %+v", st.ManagerFiles)
	}

	// A manager that is gone: why, not "Server error"
	gone := packWazuh(t, false, nil)
	id = connect(gone)
	gone.Close()
	if res := a.Do("GET", base+"/"+id+"/pack?live=true", ""); res.Status != http.StatusBadGateway ||
		!strings.Contains(res.Body, `"wazuh_failed"`) || !strings.Contains(res.Body, "the connection was refused") {
		t.Errorf("live, the manager gone: %d %s", res.Status, res.Body)
	}

	// An upload Wazuh refuses: failed and put back, Wazuh's error number
	// and none of its words
	id = connect(packWazuh(t, false, nil))
	run = started(t, a.Do("POST", base+"/"+id+"/pack/install", "{}"))
	st = ended(t, a, id, run.ID)
	code := 0
	for _, s := range st.Run.Stages {
		if s.ID == "upload" && s.State == "failed" {
			code = s.Code
		}
	}
	if st.Run.Result != "failed" || !st.Run.Restored || code != 1113 {
		t.Fatalf("install: %+v", st.Run)
	}
	if res := a.Do("GET", base+"/"+id+"/pack", ""); strings.Contains(res.Body, "bogus") {
		t.Error("Wazuh's words are in the status")
	}

	rows := strings.Join(w.AuditRows(), "\n")
	for _, want := range []string{"wazuh_pack_install_failed|", "wazuh_pack_uninstall_failed|", "refused", "the files of before are back", "(run "} {
		if !strings.Contains(rows, want) {
			t.Errorf("no %q in the audit log:\n%s", want, rows)
		}
	}
	if strings.Contains(rows, "bogus") {
		t.Errorf("the audit log holds Wazuh's words:\n%s", rows)
	}
}

// A run outlives its request: the client that started it may go at
// once. While it works a second run is refused with 409, and the
// connection can't be deleted; at its end it writes its audit entry as
// the person who started it.
func TestARunOutlivesItsRequest(t *testing.T) {
	w := routetest.New(t, routetest.Options{DB: storetest.Migrated(t)})
	w.Server.Deps().Integrations.UseGuard(&integrations.Guard{AllowLoopback: true})
	a := w.As("admin")
	hold := make(chan struct{})
	srv := packWazuh(t, false, hold)
	body, _ := json.Marshal(map[string]any{"name": "Fernhill", "api_url": srv.URL, "ca_certs": caOf(srv),
		"api_user": "neodesk", "api_password": "Wazuh-Api-s3cr3t."})
	var made view
	data(t, a.Do("POST", base, string(body)), &made)
	ctx, cancel := context.WithCancel(t.Context())
	res, err := a.Copy().TryContext(ctx, "POST", base+"/"+made.ID+"/pack/install", "{}")
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	run := started(t, res)
	if res := a.Do("POST", base+"/"+made.ID+"/pack/uninstall", "{}"); res.Status != http.StatusConflict || !strings.Contains(res.Body, "pack_busy") {
		t.Errorf("a second run: %d %s", res.Status, res.Body)
	}
	if res := a.Do("DELETE", base+"/"+made.ID, ""); res.Status != http.StatusConflict || !strings.Contains(res.Body, "pack_in_work") {
		t.Errorf("delete: %d %s", res.Status, res.Body)
	}
	close(hold)
	ended(t, a, made.ID, run.ID)
	rows := strings.Join(w.AuditRows(), "\n")
	if !strings.Contains(rows, "wazuh_pack_install_failed|") {
		t.Fatalf("no audit entry:\n%s", rows)
	}
	for _, row := range w.AuditRows() {
		if strings.HasPrefix(row, "wazuh_pack_install_failed|") && strings.HasSuffix(row, "|0") {
			t.Errorf("the entry has no user: %s", row)
		}
	}
}
