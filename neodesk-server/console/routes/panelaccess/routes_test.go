package panelaccess_test

import (
	"context"
	"encoding/json"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/rolegrant"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The test accounts: admin is 1, operator 5, viewer 6 (routetest.RoleIDs).

const policy = `{
	"sections": [
		{"resource_key": "devices", "access_level": "write"},
		{"key": "group:operations", "access": "read"},
		{"resource_key": "devices", "access_level": "none"},
		{"resource_key": "no-such-section", "access_level": "read"},
		{"resource_key": " users ", "access_level": 2},
		{"resource_key": "tickets"},
		"not a row"
	],
	"features": [
		{"feature_key": "file_transfer", "enabled": false},
		{"key": "clipboard", "enabled": "true"},
		{"feature_key": "tunnel", "enabled": "yes"},
		{"feature_key": "no-such-feature", "enabled": true}
	]
}`

// What the policy stores for the viewer: each level capped at the viewer
// role's level (devices read, users none; group:operations at the level
// of tickets, the group's first section).
const (
	storedSections = `[{"resource_key":"devices","access_level":"read"},{"resource_key":"group:operations","access_level":"read"},{"resource_key":"users","access_level":"none"},{"resource_key":"tickets","access_level":"none"}]`
	storedFeatures = `[{"feature_key":"file_transfer","enabled":false},{"feature_key":"clipboard","enabled":true},{"feature_key":"tunnel","enabled":false}]`
	// Rows come back ordered by their key
	readSections = `[{"resource_key":"devices","access_level":"read"},{"resource_key":"group:operations","access_level":"read"},{"resource_key":"tickets","access_level":"none"},{"resource_key":"users","access_level":"none"}]`
	readFeatures = `[{"feature_key":"clipboard","enabled":true},{"feature_key":"file_transfer","enabled":false},{"feature_key":"tunnel","enabled":false}]`
)

// answer is the body of the policy routes, with the parts kept as text.
type answer struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	Data    struct {
		UserID    json.RawMessage `json:"user_id"`
		GroupGUID json.RawMessage `json:"group_guid"`
		Sections  json.RawMessage `json:"sections"`
		Features  json.RawMessage `json:"features"`
		Effective struct {
			SubjectType string `json:"subject_type"`
			SubjectID   string `json:"subject_id"`
			Sections    map[string]struct {
				Access string `json:"access"`
				Source string `json:"source"`
			} `json:"sections"`
			Features map[string]struct {
				Enabled bool   `json:"enabled"`
				Source  string `json:"source"`
			} `json:"features"`
			Groups json.RawMessage `json:"groups"`
		} `json:"effective"`
	} `json:"data"`
}

func decode(t *testing.T, got routetest.Answer) answer {
	t.Helper()
	var a answer
	if err := json.Unmarshal([]byte(got.Body), &a); err != nil {
		t.Fatalf("answer is not JSON: %v\n%s", err, got.Body)
	}
	return a
}

func exec(t *testing.T, db *store.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func eachDB(t *testing.T, fn func(t *testing.T, w *routetest.World)) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		fn(t, routetest.New(t, routetest.Options{DB: db}))
	})
}

func TestCatalogAndEffective(t *testing.T) {
	// The operator here stands for an account that reads Users, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "user.view")
	eachDB(t, func(t *testing.T, w *routetest.World) {
		catalog, err := json.Marshal(access.GetCatalog())
		if err != nil {
			t.Fatal(err)
		}
		operator := w.As("operator")
		if got := operator.Do("GET", "/api/panel/access/catalog", ""); got.Status != 200 || got.Body != `{"success":true,"data":`+string(catalog)+`}` {
			t.Errorf("catalog: %d %s", got.Status, got.Body)
		}
		got := operator.Do("GET", "/api/panel/access/effective", "")
		a := decode(t, got)
		if got.Status != 200 || !a.Success || !strings.HasPrefix(got.Body, `{"success":true,"data":{"subject_type":"user","subject_id":"5","sections":{"dashboard":{"access":"read","source":"role","role_ceiling":"read"}`) ||
			!strings.HasSuffix(got.Body, `"groups":[]}}`) {
			t.Errorf("effective: %d %s", got.Status, got.Body)
		}
	})
}

func TestUserPolicy(t *testing.T) {
	eachDB(t, func(t *testing.T, w *routetest.World) {
		admin := w.As("admin")
		got := admin.Do("GET", "/api/panel/access/users/6", "")
		a := decode(t, got)
		if got.Status != 200 || string(a.Data.UserID) != "6" || string(a.Data.Sections) != "[]" || string(a.Data.Features) != "[]" ||
			a.Data.Effective.SubjectID != "6" || a.Data.Effective.Sections["devices"].Access != "read" || a.Data.Effective.Sections["devices"].Source != "role" {
			t.Fatalf("before: %d %s", got.Status, got.Body)
		}
		if !strings.HasPrefix(got.Body, `{"success":true,"data":{"user_id":6,"sections":[],"features":[],"effective":{"subject_type":"user","subject_id":"6",`) {
			t.Errorf("order of the answer: %s", got.Body)
		}

		got = admin.Do("PUT", "/api/panel/access/users/6", policy)
		a = decode(t, got)
		if got.Status != 200 || string(a.Data.UserID) != "6" || string(a.Data.Sections) != storedSections || string(a.Data.Features) != storedFeatures {
			t.Fatalf("save: %d %s", got.Status, got.Body)
		}
		eff := a.Data.Effective
		if eff.Sections["devices"].Access != "read" || eff.Sections["devices"].Source != "user" ||
			eff.Sections["tickets"].Access != "none" || eff.Sections["chat"].Access != "read" || eff.Sections["chat"].Source != "user" ||
			eff.Features["file_transfer"].Enabled || eff.Features["file_transfer"].Source != "user" || !eff.Features["audio"].Enabled {
			t.Errorf("effective policy after the save: %s", got.Body)
		}

		// A row written above the role's level is capped when it is read.
		exec(t, w.DB, "UPDATE panel_access_policies SET access_level = 'write' WHERE subject_id = '6' AND resource_key = 'devices'")
		got = admin.Do("GET", "/api/panel/access/users/6", "")
		if a = decode(t, got); a.Data.Effective.Sections["devices"].Access != "read" || !strings.Contains(string(a.Data.Sections), `{"resource_key":"devices","access_level":"write"}`) {
			t.Errorf("a stored row above the role: %d %s", got.Status, got.Body)
		}
		exec(t, w.DB, "UPDATE panel_access_policies SET access_level = 'read' WHERE subject_id = '6' AND resource_key = 'devices'")
		if rows := w.AuditRows(); len(rows) != 1 || rows[0] != "user_access_policy_updated|Updated access policy for user 6|"+routetest.ClientIP+"|1" {
			t.Errorf("audit log: %q", rows)
		}

		got = admin.Do("GET", "/api/panel/access/users/6", "")
		a = decode(t, got)
		if got.Status != 200 || string(a.Data.Sections) != readSections || string(a.Data.Features) != readFeatures {
			t.Errorf("after: %d %s", got.Status, got.Body)
		}

		got = admin.Do("PUT", "/api/panel/access/users/6", `{}`)
		a = decode(t, got)
		if got.Status != 200 || string(a.Data.Sections) != "[]" || string(a.Data.Features) != "[]" || a.Data.Effective.Sections["devices"].Source != "role" {
			t.Errorf("save {}: %d %s", got.Status, got.Body)
		}
	})
}

// PA13, TH9, TH10: the account id of the path is written in digits and
// is a number an account id can be; anything else finds no account, on
// both databases, before any query.
func TestUserIDMustBeDigits(t *testing.T) {
	eachDB(t, func(t *testing.T, w *routetest.World) {
		admin := w.As("admin")
		for _, id := range []string{"6", "0006"} {
			got := admin.Do("GET", "/api/panel/access/users/"+id, "")
			if a := decode(t, got); got.Status != 200 || string(a.Data.UserID) != "6" || a.Data.Effective.SubjectID != "6" {
				t.Errorf("user %q: %d %s", id, got.Status, got.Body)
			}
		}
		notFound := `{"success":false,"error":"User not found"}`
		for _, id := range []string{"999", "-6", "0", "0x6", "6x", "%206", "6.9", "%2B6", "abc", "x6",
			"99999999999999999999999", "-99999999999999999999999", "3000000000"} {
			if got := admin.Do("GET", "/api/panel/access/users/"+id, ""); got.Status != 404 || got.Body != notFound {
				t.Errorf("user %q: %d %s", id, got.Status, got.Body)
			}
			if got := admin.Do("PUT", "/api/panel/access/users/"+id, policy); got.Status != 404 || got.Body != notFound {
				t.Errorf("save user %q: %d %s", id, got.Status, got.Body)
			}
		}
		if got := admin.Do("GET", "/api/panel/access/users/999", "", "Accept-Language", "de"); got.Status != 404 || got.Body != `{"success":false,"error":"Benutzer nicht gefunden"}` {
			t.Errorf("in German: %d %s", got.Status, got.Body)
		}
		var stored int
		if err := w.DB.QueryRow(context.Background(), "SELECT COUNT(*) FROM panel_access_policies WHERE subject_id = ?", "6").Scan(&stored); err != nil || stored != 0 {
			t.Errorf("rows stored for account 6 by saves that named another id: %d %v", stored, err)
		}
		if rows := w.AuditRows(); len(rows) != 0 {
			t.Errorf("audit log after saves that found no account: %q", rows)
		}
	})
}

func TestGroupPolicy(t *testing.T) {
	eachDB(t, func(t *testing.T, w *routetest.World) {
		exec(t, w.DB, "INSERT INTO user_groups (guid, name) VALUES ('team-1', 'Team')")
		admin := w.As("admin")

		got := admin.Do("GET", "/api/panel/access/groups/team-1", "")
		a := decode(t, got)
		if got.Status != 200 || string(a.Data.GroupGUID) != `"team-1"` || string(a.Data.Sections) != "[]" || a.Data.Effective.SubjectType != "group" ||
			a.Data.Effective.SubjectID != "team-1" || a.Data.Effective.Sections["devices"].Access != "none" || a.Data.Effective.Sections["devices"].Source != "unset" {
			t.Fatalf("before: %d %s", got.Status, got.Body)
		}
		if !strings.HasPrefix(got.Body, `{"success":true,"data":{"group_guid":"team-1","sections":[],"features":[],"effective":{"subject_type":"group","subject_id":"team-1",`) || strings.Contains(got.Body, `"groups"`) {
			t.Errorf("order of the answer: %s", got.Body)
		}

		// A group's policy is stored as given: the group has no members, and
		// its levels are not capped at any role (BUGS UM2, DECISIONS A70).
		given := `{"sections":[{"resource_key":"settings","access_level":"write"},{"resource_key":"devices","access_level":"read"}],"features":[{"feature_key":"audio","enabled":false}]}`
		got = admin.Do("PUT", "/api/panel/access/groups/team-1", given)
		if a = decode(t, got); got.Status != 200 ||
			!strings.HasPrefix(got.Body, `{"success":true,"data":{"group_guid":"team-1","sections":[{"resource_key":"settings","access_level":"write"},{"resource_key":"devices","access_level":"read"}],"features":[{"feature_key":"audio","enabled":false}],"effective":{`) ||
			a.Data.Effective.Sections["settings"].Access != "write" || a.Data.Effective.Sections["settings"].Source != "group" {
			t.Errorf("save the policy: %d %s", got.Status, got.Body)
		}
		if rows := w.AuditRows(); len(rows) != 1 || !strings.HasPrefix(rows[0], "user_group_access_policy_updated|Updated access policy for group team-1|") {
			t.Errorf("audit log after a save: %q", rows)
		}
		got = admin.Do("GET", "/api/panel/access/groups/team-1", "")
		if a = decode(t, got); got.Status != 200 || string(a.Data.Sections) != `[{"resource_key":"devices","access_level":"read"},{"resource_key":"settings","access_level":"write"}]` ||
			string(a.Data.Features) != `[{"feature_key":"audio","enabled":false}]` {
			t.Errorf("after: %d %s", got.Status, got.Body)
		}
		// One without section rows clears them.
		if got = admin.Do("PUT", "/api/panel/access/groups/team-1", `{}`); got.Status != 200 ||
			!strings.HasPrefix(got.Body, `{"success":true,"data":{"group_guid":"team-1","sections":[],"features":[],"effective":{`) {
			t.Errorf("save nothing: %d %s", got.Status, got.Body)
		}
		if rows := w.AuditRows(); len(rows) != 2 {
			t.Errorf("audit log after a save without rows: %q", rows)
		}

		// Stored rows are read as they are: a group has no ceiling.
		exec(t, w.DB, "INSERT INTO panel_access_policies (subject_type, subject_id, resource_key, access_level) VALUES ('group', 'team-1', 'settings', 'write')")
		got = admin.Do("GET", "/api/panel/access/groups/team-1", "")
		if a = decode(t, got); a.Data.Effective.Sections["settings"].Access != "write" || a.Data.Effective.Sections["settings"].Source != "group" {
			t.Errorf("a stored group row: %d %s", got.Status, got.Body)
		}

		notFound := `{"success":false,"error":"User group not found"}`
		for _, guid := range []string{"team-2", "TEAM-1", "no%20such%2Fgroup"} {
			if got := admin.Do("GET", "/api/panel/access/groups/"+guid, ""); got.Status != 404 || got.Body != notFound {
				t.Errorf("group %q: %d %s", guid, got.Status, got.Body)
			}
			if got := admin.Do("PUT", "/api/panel/access/groups/"+guid, policy); got.Status != 404 || got.Body != notFound {
				t.Errorf("save group %q: %d %s", guid, got.Status, got.Body)
			}
		}
		if got := admin.Do("GET", "/api/panel/access/groups/team-2", "", "Accept-Language", "de"); got.Body != `{"success":false,"error":"Benutzergruppe nicht gefunden"}` {
			t.Errorf("in German: %s", got.Body)
		}

		// A group whose guid a policy subject cannot be is refused with the reason
		exec(t, w.DB, "INSERT INTO user_groups (guid, name) VALUES ('odd guid', 'Odd')")
		if got := admin.Do("PUT", "/api/panel/access/groups/odd%20guid", policy); got.Status != 400 || got.Body != `{"success":false,"error":"Invalid policy subject"}` {
			t.Errorf("save for a guid with a space: %d %s", got.Status, got.Body)
		}
		if rows := w.AuditRows(); len(rows) != 2 {
			t.Errorf("audit log after refused saves: %q; want only the two saves", rows)
		}
	})
}

// RV13: a policy is saved only for an account the caller may change, the
// rule of the users routes: its own, or one whose role it could give. A
// user group's policy counts for each member.
func TestPolicySaveOnlyForAnAccountTheCallerMayChange(t *testing.T) {
	eachDB(t, func(t *testing.T, w *routetest.World) {
		exec(t, w.DB, "INSERT INTO user_groups (guid, name) VALUES ('admins', 'Admins'), ('team', 'Team'), ('empty', 'Empty')")
		exec(t, w.DB, "INSERT INTO user_group_members (user_group_id, user_id) SELECT id, 5 FROM user_groups WHERE guid IN ('admins', 'team')")
		exec(t, w.DB, "INSERT INTO user_group_members (user_group_id, user_id) SELECT id, 2 FROM user_groups WHERE guid = 'admins'")
		const lower = `{"sections":[{"resource_key":"devices","access_level":"none"}],"features":[{"feature_key":"remote_control","enabled":false}]}`
		refused := `{"success":false,"error":"Cannot assign a role higher than your own"}`
		global := w.As("global_admin")
		for _, id := range []string{"1", "2", "3"} {
			if got := global.Do("PUT", "/api/panel/access/users/"+id, lower); got.Status != 403 || got.Body != refused {
				t.Errorf("global_admin saves for account %s: %d %s", id, got.Status, got.Body)
			}
		}
		if got := global.Do("PUT", "/api/panel/access/groups/admins", lower); got.Status != 403 || got.Body != refused {
			t.Errorf("global_admin saves for a group with a super admin in it: %d %s", got.Status, got.Body)
		}
		var stored int
		if err := w.DB.QueryRow(context.Background(), "SELECT COUNT(*) FROM panel_access_policies").Scan(&stored); err != nil || stored != 0 {
			t.Errorf("rows stored by refused saves: %d %v", stored, err)
		}
		if rows := w.AuditRows(); len(rows) != 0 {
			t.Errorf("audit log after refused saves: %q", rows)
		}
		for _, id := range []string{"4", "5", "7"} {
			if got := global.Do("PUT", "/api/panel/access/users/"+id, lower); got.Status != 200 {
				t.Errorf("global_admin saves for account %s: %d %s", id, got.Status, got.Body)
			}
		}
		for _, guid := range []string{"team", "empty"} {
			if got := global.Do("PUT", "/api/panel/access/groups/"+guid, lower); got.Status != 200 {
				t.Errorf("global_admin saves for group %s: %d %s", guid, got.Status, got.Body)
			}
		}
		admin := w.As("admin")
		if got := admin.Do("PUT", "/api/panel/access/users/2", lower); got.Status != 200 {
			t.Errorf("admin saves for the super admin: %d %s", got.Status, got.Body)
		}
		if got := admin.Do("PUT", "/api/panel/access/groups/admins", lower); got.Status != 200 {
			t.Errorf("admin saves for the group with a super admin: %d %s", got.Status, got.Body)
		}
	})
}

// TH11: a save whose body is no object, or whose sections or features are
// there and no list, is refused with 400 and keeps the stored rows, for an
// account and for a user group.
func TestPolicySaveOfTheWrongShapeKeepsTheRows(t *testing.T) {
	eachDB(t, func(t *testing.T, w *routetest.World) {
		exec(t, w.DB, "INSERT INTO user_groups (guid, name) VALUES ('team-1', 'Team')")
		admin := w.As("admin")
		if got := admin.Do("PUT", "/api/panel/access/users/6", policy); got.Status != 200 {
			t.Fatalf("save: %d %s", got.Status, got.Body)
		}
		refused := `{"success":false,"error":"Invalid access policy"}`
		for _, body := range []string{
			`[{"sections":[{"resource_key":"devices","access_level":"write"}]}]`,
			`{"sections":"devices","features":{"audio":false}}`,
			`{"sections":{"devices":"write"}}`,
			`{"features":"audio"}`,
		} {
			if got := admin.Do("PUT", "/api/panel/access/users/6", body); got.Status != 400 || got.Body != refused {
				t.Errorf("save %s: %d %s", body, got.Status, got.Body)
			}
			if got := admin.Do("PUT", "/api/panel/access/groups/team-1", body); got.Status != 400 || got.Body != refused {
				t.Errorf("group save %s: %d %s", body, got.Status, got.Body)
			}
		}
		var stored int
		if err := w.DB.QueryRow(context.Background(), "SELECT COUNT(*) FROM panel_access_policies WHERE subject_type = 'user' AND subject_id = '6'").Scan(&stored); err != nil || stored == 0 {
			t.Errorf("rows of account 6 after the refused saves: %d %v", stored, err)
		}
	})
}

// TH12: the policy is stored before the audit entry is written; a failed
// audit entry is logged and the save still answers what it stored.
func TestPolicySaveAnswersWhenTheAuditEntryFails(t *testing.T) {
	eachDB(t, func(t *testing.T, w *routetest.World) {
		if _, err := w.DB.Exec(context.Background(), "DROP TABLE audit_log"); err != nil {
			t.Fatal(err)
		}
		got := w.As("admin").Do("PUT", "/api/panel/access/users/6", policy)
		if a := decode(t, got); got.Status != 200 || string(a.Data.UserID) != "6" {
			t.Fatalf("save with the audit log gone: %d %s", got.Status, got.Body)
		}
		var stored int
		if err := w.DB.QueryRow(context.Background(), "SELECT COUNT(*) FROM panel_access_policies WHERE subject_type = 'user' AND subject_id = '6'").Scan(&stored); err != nil || stored == 0 {
			t.Errorf("rows stored: %d %v", stored, err)
		}
	})
}
