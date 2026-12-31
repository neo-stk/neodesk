package console

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
)

// TestBillingClockChangeIsCanceledThroughTheRestartRoutes saves the clock
// settings, which writes the .env file and starts a restart transaction,
// and cancels that transaction with the restart route of the settings
// group: the .env file holds the settings from before the save again
// (BUGS SE8: Go had no rollback for "billing-clock").
func TestBillingClockChangeIsCanceledThroughTheRestartRoutes(t *testing.T) {
	envPath := filepath.Join(t.TempDir(), ".env")
	w := newWorld(t, setup{configure: func(c *config.Config) { c.EnvPath = envPath }})
	before := "PORT=5000\nNTP_SERVERS=old.example\nBILLING_MAX_CLOCK_SKEW_MS=1500\nBILLING_REQUIRE_SYNCED_CLOCK=0\nBILLING_TRUST_OS_NTP=0\nSERVER_TIMEZONE=Europe/Berlin\n"
	if err := os.WriteFile(envPath, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	a := w.agent().signIn("admin")

	saved := a.do("PUT", "/api/panel/billing/clock/settings",
		`{"ntp_servers":"new.example","max_skew_ms":3000,"require_synced_clock":true,"trust_os_ntp":true,"server_timezone":"Asia/Tokyo"}`,
		"Content-Type", "application/json", "X-CSRF-Token", a.csrf())
	if saved.status != http.StatusOK {
		t.Fatalf("save: %d %s", saved.status, saved.body)
	}
	var answer struct {
		RestartRequired struct {
			ID      string `json:"id"`
			Phase   string `json:"phase"`
			Changes []struct {
				Key string `json:"key"`
			} `json:"changes"`
		} `json:"restart_required"`
	}
	if err := json.Unmarshal([]byte(saved.body), &answer); err != nil {
		t.Fatal(err)
	}
	tx := answer.RestartRequired
	if tx.ID == "" || tx.Phase != "pending" || len(tx.Changes) != 1 || tx.Changes[0].Key != "billing-clock" {
		t.Fatalf("the save started no restart transaction: %s", saved.body)
	}
	if content, _ := os.ReadFile(envPath); !strings.Contains(string(content), "NTP_SERVERS=new.example") {
		t.Fatalf("the save did not write the file:\n%s", content)
	}

	canceled := a.post("/api/settings/restart/cancel", `{"id":"`+tx.ID+`"}`)
	if canceled.status != http.StatusOK || !strings.Contains(canceled.body, `"canceled":true`) {
		t.Fatalf("cancel: %d %s", canceled.status, canceled.body)
	}
	content, _ := os.ReadFile(envPath)
	for _, line := range []string{"NTP_SERVERS=old.example", "BILLING_MAX_CLOCK_SKEW_MS=1500", "BILLING_REQUIRE_SYNCED_CLOCK=0",
		"BILLING_TRUST_OS_NTP=0", "SERVER_TIMEZONE=Europe/Berlin"} {
		if !strings.Contains(string(content), line+"\n") {
			t.Errorf("after the cancel the file lacks %q:\n%s", line, content)
		}
	}
	read := a.get("/api/panel/billing/clock/settings")
	want := `{"success":true,"settings":{"ntp_servers":"old.example","max_skew_ms":1500,"require_synced_clock":false,"trust_os_ntp":false,"server_timezone":"Europe/Berlin"},"docker_mode":false}`
	if read.body != want {
		t.Errorf("after the cancel the settings read\n%s\nwant\n%s", read.body, want)
	}
	if pending := a.get("/api/settings/restart/pending"); !strings.Contains(pending.body, `"data":null`) {
		t.Errorf("a transaction is still pending: %s", pending.body)
	}
}

// TestHelpRequestMailRuns pins that the help request mail is a job of the
// console.
func TestHelpRequestMailRuns(t *testing.T) {
	if names := newWorld(t, setup{}).s.Jobs().Names(); !slices.Contains(names, "help request mail") {
		t.Errorf("the job must run, jobs = %q", names)
	}
}
