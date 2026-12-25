package phase45_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/stepup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// writeReleaseCache puts the release cache of testdata/releases.json,
// which the Node routes answered from, into the console's data folder.
func writeReleaseCache(t *testing.T, dataDir string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "releases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cache struct {
		Files map[string]string `json:"files"`
		Dirs  []string          `json:"dirs"`
	}
	if err := json.Unmarshal(raw, &cache); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dataDir, "modules", "neodesk-companion-releases")
	for rel, content := range cache.Files {
		file := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range cache.Dirs {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// TestNodeAnswers replays what the Node console's routes/phase4_5.routes.js
// answered with its real database adapter, avatar service and release
// cache, on SQLite and on PostgreSQL (testdata/node_sqlite.json,
// testdata/node_postgres.json): the profile with stored values of every
// kind, saves of every field with values of every JSON type, the consent
// popup's data, templates, enrollment, the release list, the downloads
// with their headers and the portal's installers. The audit log and the
// stored pictures are compared after the requests.
//
// A profile save that gives another email address is refused (A272: this
// console has no email settings, so nothing could confirm it), and so is
// one that takes it away without the password, where Node set it: the
// other fields are saved as Node saved them, and the test sets the
// address as Node did, so the steps after it compare with Node's.
//
// A profile save keeps the fields its body leaves out, where Node emptied
// them (BUGS C3): keptFields checks that at every save and then empties
// them as Node did, so the steps after it start from Node's profile.
func TestNodeAnswers(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := replay.NewWorld(t, db, nil)
		writeReleaseCache(t, w.Config.DataDir)
		kept, keptCount := keptFields(w)
		defer func() {
			if *keptCount == 0 {
				t.Error("no profile save left a field out")
			}
		}()
		rec := replay.Load(t, db, "node")
		// #621: a template's delete deletes it, where Node answered 501
		// db_backend_missing_run after the id's check (BUGS C2). The steps
		// whose id passed the check delete an id no template has, so the
		// templates stay for the steps after them as Node kept them; the
		// answer is 404 template_not_found.
		// TestDeletingATemplateRevokesItsToken deletes one.
		deletes := 0
		defer func() {
			if deletes == 0 {
				t.Error("no step deleted a template")
			}
		}()
		for i, step := range rec.Steps {
			rec.Steps[i].Path = renamedPath(step.Path)
			if step.Method == http.MethodDelete && strings.HasPrefix(rec.Steps[i].Path, "/api/companion-templates/") && step.Status == http.StatusNotImplemented {
				rec.Steps[i].Path = "/api/companion-templates/987654321"
				rec.Steps[i].Status, rec.Steps[i].Answer = http.StatusNotFound, `{"success":false,"error":"template_not_found"}`
				deletes++
			}
		}
		refused := 0
		defer func() {
			if refused == 0 {
				t.Error("no profile save gave another address")
			}
		}()
		w.Run(rec, func(t *testing.T, step replay.Step, got replay.Answer) bool {
			if newAddressRefused(t, w, step, got) {
				refused++
				kept(t, step)
				return true
			}
			kept(t, step)
			// A new template's token is random: 48 hex digits in place of
			// each other
			if strings.HasPrefix(step.Path, "/api/companion-templates") {
				// UM3: a name that is taken is name_exists on PostgreSQL
				// too, where Node looked for SQLite's "UNIQUE" in the
				// message and answered the database's text with 500
				if strings.Contains(step.Answer, "duplicate key value violates unique constraint") {
					step.Status, step.Answer = http.StatusConflict, `{"success":false,"error":"name_exists"}`
				}
				want, have := randomToken.ReplaceAllString(replay.Normalize(step.Answer), "<token>"), randomToken.ReplaceAllString(replay.Normalize(got.Body), "<token>")
				if got.Status != step.Status || have != want {
					t.Errorf("step %q: %d %s\n   node: %d %s", step.Name, got.Status, have, step.Status, want)
				}
				return true
			}
			// L294: the built-in key is the client fork's; Node's was
			// upstream's, with the fingerprint ea2b916f457871f0
			if step.Method == http.MethodGet && step.Path == "/api/companion-releases/signing-status" {
				want := strings.Replace(step.Answer, `"fingerprint":"ea2b916f457871f0"`, `"fingerprint":"d64da0b234b8c4e6"`, 1)
				if want == step.Answer || got.Status != step.Status || got.Body != want {
					t.Errorf("step %q (L294): %d %s, want %d %s", step.Name, got.Status, got.Body, step.Status, want)
				}
				return true
			}
			// Node sorted the cached releases by tag as text, so
			// support-v1.2.0-rc came first and the portal offered it over
			// support-v1.10.0. Releases are ordered by version now: the list
			// holds Node's entries in that order, and the portal offers
			// support-v1.10.0, whose manifest lists no files.
			if step.Method == http.MethodGet && step.Path == "/api/companion-releases" && step.Status == http.StatusOK {
				if got.Status != step.Status || releaseOrder(t, got.Body) != "support-v1.10.0 support-v1.2.0 support-v1.2.0-rc Support-V0.9" ||
					sortedReleases(t, got.Body) != sortedReleases(t, step.Answer) {
					t.Errorf("step %q: %d %s\n   node: %d %s", step.Name, got.Status, got.Body, step.Status, step.Answer)
				}
				return true
			}
			if step.Method == http.MethodGet && step.Path == "/api/portal/installers" && strings.Contains(step.Answer, `"release":"support-v1.2.0-rc"`) {
				if want := `{"success":true,"release":"support-v1.10.0","reason":null,"installers":[]}`; got.Status != step.Status || got.Body != want {
					t.Errorf("step %q: %d %s, want %s", step.Name, got.Status, got.Body, want)
				}
				return true
			}
			// The profile names the person's time zone, Formats and Clock after Node's fields;
			// no account of the recording has one
			profile := step.Method == http.MethodGet && step.Path == "/api/users/me/profile" && step.Status == http.StatusOK
			if profile {
				step.Answer = strings.TrimSuffix(step.Answer, "}}") + `,"time_zone":"","formats":"auto","clock":"auto"}}`
			}
			raw, ok := step.Extra["headers"]
			if !ok && profile {
				if got.Status != step.Status || got.Body != step.Answer {
					t.Errorf("step %q: node %d %q, go %d %q", step.Name, step.Status, step.Answer, got.Status, got.Body)
				}
				return true
			}
			if !ok {
				return false
			}
			// Express matched a path with a "." or ".." segment as a
			// parameter; the console's route table matches no such path
			// (kit.Router), so without the Node console it is the 404 of
			// an unknown address. While Node runs behind Go, Node answers
			// these paths as before.
			if dotSegment(step.Path) {
				if got.Status != http.StatusNotFound || got.Body != `{"success":false,"error":"Not Found"}` {
					t.Errorf("step %q: %d %q, want the 404 of an unknown address", step.Name, got.Status, got.Body)
				}
				return true
			}
			var text string
			var want map[string]*string
			if err := json.Unmarshal(raw, &text); err != nil || json.Unmarshal([]byte(text), &want) != nil {
				t.Fatalf("step %q: headers %s", step.Name, raw)
			}
			for name, value := range want {
				have := got.Header.Get(name)
				if (value == nil && have != "") || (value != nil && *value != have) {
					t.Errorf("step %q: header %s: node %v, go %q", step.Name, name, deref(value), have)
				}
			}
			if got.Status != step.Status || got.Body != step.Answer {
				t.Errorf("step %q: node %d %q, go %d %q", step.Name, step.Status, step.Answer, got.Status, got.Body)
			}
			return true
		})
	})
}

// releaseOrder is the tags of a release list answer, in order.
func releaseOrder(t *testing.T, body string) string {
	t.Helper()
	var list struct {
		Releases []struct {
			Tag string `json:"tag"`
		} `json:"releases"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("release list %s: %v", body, err)
	}
	var tags []string
	for _, r := range list.Releases {
		tags = append(tags, r.Tag)
	}
	return strings.Join(tags, " ")
}

// sortedReleases is the entries of a release list answer as they were
// sent, sorted, so two lists in another order compare equal.
func sortedReleases(t *testing.T, body string) string {
	t.Helper()
	var list struct {
		Releases []json.RawMessage `json:"releases"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("release list %s: %v", body, err)
	}
	var entries []string
	for _, r := range list.Releases {
		entries = append(entries, string(r))
	}
	slices.Sort(entries)
	return strings.Join(entries, "\n")
}

// renamedPath is the address a recorded request has since the app
// became NeoDesk Companion: Node's /api/agent-templates,
// /api/agent-releases and /api/agent-pairing are /api/companion-*. The
// downloads keep their old address, which answers as before.
func renamedPath(p string) string {
	for _, name := range []string{"templates", "releases", "pairing"} {
		if rest, ok := strings.CutPrefix(p, "/api/agent-"+name); ok {
			return "/api/companion-" + name + rest
		}
	}
	return p
}

func dotSegment(p string) bool {
	for _, part := range strings.Split(p, "/") {
		if part == "." || part == ".." {
			return true
		}
	}
	return false
}

func deref(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// newAddressRefused reports whether the step is a profile save Node took
// that gave the person another email address, which this console refuses
// without email settings (A272), or none, which it refuses without the
// password. It then checks the refusal and that the address really was
// another one, and sets it as Node did.
func newAddressRefused(t *testing.T, w *replay.World, step replay.Step, got replay.Answer) bool {
	t.Helper()
	if step.Method != http.MethodPut || step.Path != "/api/users/me/profile" || step.Status != http.StatusOK || got.Status == http.StatusOK {
		return false
	}
	var answer struct {
		Success bool   `json:"success"`
		Code    string `json:"code"`
	}
	if json.Unmarshal([]byte(got.Body), &answer) != nil || answer.Success ||
		answer.Code != "email_change_needs_mail" && answer.Code != stepup.PasswordRequired {
		return false
	}
	var body map[string]json.RawMessage
	if step.Body == nil || json.Unmarshal([]byte(*step.Body), &body) != nil || body["email"] == nil {
		t.Errorf("step %q: refused a save without an address: %s", step.Name, got.Body)
		return true
	}
	// The address as the route makes it: the value as text, 200 characters
	value, err := branding.ParseJSON(body["email"])
	if err != nil {
		t.Fatalf("step %q: %v", step.Name, err)
	}
	text, err := branding.ToString(value)
	if err != nil {
		t.Fatalf("step %q: %v", step.Name, err)
	}
	address := goapipath.Slice(text, 200)
	if want := map[bool]string{false: "email_change_needs_mail", true: stepup.PasswordRequired}[address == ""]; answer.Code != want {
		t.Errorf("step %q: refused %q with %s, want %s", step.Name, address, answer.Code, want)
	}
	user := "e2e_" + step.Role
	var rows []struct {
		Email *string `json:"email"`
	}
	if err := json.Unmarshal([]byte(w.Rows("SELECT email FROM users WHERE username = ?", []any{user})), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("step %q: the address of %s: %v", step.Name, user, err)
	}
	if now := rows[0].Email; now != nil && strings.EqualFold(*now, address) {
		t.Errorf("step %q: refused the address the account has: %q", step.Name, address)
	}
	w.Exec("UPDATE users SET email = ? WHERE username = ?", []any{address, user})
	return true
}

// profileColumns are the profile fields a save writes.
var profileColumns = []string{"first_name", "last_name", "email", "phone", "role_display", "avatar_url"}

// keptFields follows the profiles through the recording. At a profile
// save Node stored, each field the body leaves out must still hold what
// it held before the save (BUGS C3); it is then emptied, as Node's save
// emptied it. count is the number of fields so checked.
func keptFields(w *replay.World) (check func(t *testing.T, step replay.Step), count *int) {
	count = new(int)
	last := map[string]map[string]any{}
	read := func(role string) map[string]any {
		var rows []map[string]any
		raw := w.Rows("SELECT "+strings.Join(profileColumns, ", ")+" FROM users WHERE username = ?", []any{"e2e_" + role})
		if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 1 {
			w.T.Fatalf("the profile of %s: %s", role, raw)
		}
		return rows[0]
	}
	return func(t *testing.T, step replay.Step) {
		t.Helper()
		if step.Role == "" {
			return
		}
		if step.Method == http.MethodPut && step.Path == "/api/users/me/profile" && step.Status == http.StatusOK {
			var body map[string]json.RawMessage
			if step.Body != nil {
				_ = json.Unmarshal([]byte(*step.Body), &body)
			}
			before, after := last[step.Role], read(step.Role)
			for _, column := range profileColumns {
				if _, sent := body[column]; sent {
					continue
				}
				if before != nil {
					*count++
					if after[column] != before[column] {
						t.Errorf("step %q (C3): %s is %v, it was %v before the save", step.Name, column, after[column], before[column])
					}
				}
				w.Exec("UPDATE users SET "+column+" = '' WHERE username = ?", []any{"e2e_" + step.Role})
			}
		}
		last[step.Role] = read(step.Role)
	}, count
}

// randomToken is an enrollment token as a new template gets it.
var randomToken = regexp.MustCompile(`"[0-9a-f]{48}"`)
