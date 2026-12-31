package auth_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirstRunSetupFlow(t *testing.T) {
	codeDir := t.TempDir()
	codeFile := filepath.Join(codeDir, "setup-code")
	if err := os.WriteFile(codeFile, []byte("ABCD-EFGH-2345\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	w := newWorld(t, nil, setup{env: map[string]string{
		"NEODESK_SETUP_CODE_FILE": codeFile,
	}})
	browser := w.agent()

	// Setup status reports setup_needed: true when no users exist.
	res := browser.get("/api/setup/status")
	if res.status != http.StatusOK || !strings.Contains(res.body, `"setup_needed":true`) {
		t.Fatalf("setup/status before setup: %d %s", res.status, res.body)
	}

	// Login page includes setup_needed: true.
	lp := browser.get("/api/auth/login-page")
	if lp.status != http.StatusOK || !strings.Contains(lp.body, `"setup_needed":true`) {
		t.Fatalf("login-page before setup: %d %s", lp.status, lp.body)
	}

	// Wrong setup code is rejected with 403.
	bad := browser.post("/api/setup", `{"username":"admin","password":"Setup-Password-1!","setup_code":"WRONG-CODE-0000"}`)
	if bad.status != http.StatusForbidden {
		t.Fatalf("wrong setup code: got %d %s, want 403", bad.status, bad.body)
	}

	// A password that breaks the rule is refused in the reader's language.
	for password, want := range map[string]string{"short": "mindestens 8 Zeichen", strings.Repeat("x", 129): "höchstens 128 Zeichen"} {
		weak := browser.post("/api/setup", `{"username":"admin","password":"`+password+`","setup_code":"ABCD-EFGH-2345"}`, "Accept-Language", "de")
		if weak.status != http.StatusBadRequest || !strings.Contains(weak.body, want) {
			t.Errorf("a password of %d characters: %d %s, want %q", len(password), weak.status, weak.body, want)
		}
	}

	// Normalized setup code (lowercase, spaces instead of hyphens) creates the first admin.
	ok := browser.post("/api/setup", `{"username":"firstadmin","password":"Setup-Password-1!","setup_code":"abcd efgh 2345"}`)
	if ok.status != http.StatusCreated {
		t.Fatalf("valid setup: got %d %s, want 201", ok.status, ok.body)
	}
	var created struct {
		Success bool `json:"success"`
		User    struct {
			ID       int64  `json:"id"`
			Username string `json:"username"`
			Role     string `json:"role"`
		} `json:"user"`
	}
	if err := json.Unmarshal([]byte(ok.body), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if !created.Success || created.User.Username != "firstadmin" || created.User.Role != "admin" {
		t.Fatalf("unexpected created response: %+v", created)
	}

	// Status now reports false, login-page omits setup_needed, and a second setup is rejected with 409.
	res = browser.get("/api/setup/status")
	if res.status != http.StatusOK || !strings.Contains(res.body, `"setup_needed":false`) {
		t.Fatalf("setup/status after setup: %d %s", res.status, res.body)
	}
	lp = browser.get("/api/auth/login-page")
	if lp.status != http.StatusOK || strings.Contains(lp.body, "setup_needed") {
		t.Fatalf("login-page after setup should omit setup_needed: %d %s", lp.status, lp.body)
	}
	again := browser.post("/api/setup", `{"username":"second","password":"Setup-Password-2!","setup_code":"ABCD-EFGH-2345"}`)
	if again.status != http.StatusConflict {
		t.Fatalf("second setup: got %d %s, want 409", again.status, again.body)
	}
}
