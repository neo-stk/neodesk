package api

import (
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// responseCodesInSource are the codes the response routes and actions can
// answer, read from the Go code: an action's code (refused by the device,
// failed, withdrawn, done server-only) and a request's refusal.
func responseCodesInSource(t *testing.T) []string {
	t.Helper()
	read := func(name string) string {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	actions, routes := read("response.go"), read("response_routes.go")
	found := map[string]bool{}
	collect := func(src, pattern, prefix string) {
		for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(src, -1) {
			if code := prefix + m[1]; !strings.HasSuffix(code, "_") {
				found[code] = true
			}
		}
	}
	block := func(src, start string) string {
		i := strings.Index(src, start)
		if i < 0 {
			t.Fatalf("no %q in the source", start)
		}
		end := strings.Index(src[i:], "\n}\n")
		return src[i : i+end]
	}
	// What a device refuses with, and the codes the server ends actions with
	collect(block(actions, "var responseRefusalCodes"), `"([a-z_]+)": true`, "")
	collect(actions, `finishResponse\([^,]+, db\.\w+, "([a-z_]+)"`, "")
	collect(actions+routes, `withdrawResponse\([^,]+, "([a-z_]+)"`, "")
	collect(actions, `\bcode = "([a-z_]+)"`, "")
	collect(actions, `outcome, code = db\.\w+, "([a-z_]+)"`, "")
	collect(block(actions, "func (s *Server) responseStale"), `return "([a-z_]+)"`, "")
	// A failure only the device reports
	found[db.ResponseLockUnconfirmed] = true
	// What a request is refused with
	collect(routes, `"error": "([a-z_]+)"`, "")
	collect(routes, `reason = "([a-z_]+)"`, "")
	collect(actions, `Field: "([a-z_]+)"`, "invalid_")
	codes := make([]string, 0, len(found))
	for code := range found {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	return codes
}

// Every code the response routes and actions can answer has its own
// sentence in the console (device_response.code_<code>), which the
// device panel shows for a refusal and in its recent actions.
func TestEveryResponseCodeHasAText(t *testing.T) {
	codes := responseCodesInSource(t)
	// The scan itself works: codes of each kind are in it
	for _, want := range []string{"busy", "not_isolated", "device_rekeyed", "device_moved", "not_confirmed", "protected_host", "invalid_title"} {
		if !strings.Contains(" "+strings.Join(codes, " ")+" ", " "+want+" ") {
			t.Fatalf("the scan of the source missed %q: %v", want, codes)
		}
	}
	raw, err := os.ReadFile("../console/static/files/lang/en.json")
	if err != nil {
		t.Fatal(err)
	}
	var lang struct {
		DeviceResponse map[string]string `json:"device_response"`
	}
	if err := json.Unmarshal(raw, &lang); err != nil {
		t.Fatal(err)
	}
	for _, code := range codes {
		if strings.TrimSpace(lang.DeviceResponse["code_"+code]) == "" {
			t.Errorf("no text for the code %s: add device_response.code_%s to the language files", code, code)
		}
	}
}
