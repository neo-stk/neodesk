package integrations_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/channelreach"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations/channels"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// Who isn't server-wide sees the channels without a limit, those of its
// organizations and those of the device groups open to it. A server-wide
// account sees them all, with the name of what each is limited to; a token
// that isn't full doesn't count as server-wide.
func TestAnAccountSeesTheChannelsItReaches(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		storetest.GoServer(t, db)
		w := routetest.New(t, routetest.Options{DB: db, Roles: replay.RoleOverrides{"operator": {"org.manage_devices": true}}})
		ctx := context.Background()
		var operator int64
		if err := db.QueryRow(ctx, `SELECT id FROM users WHERE role = 'operator'`).Scan(&operator); err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{
			`INSERT INTO organizations (id, name, slug) VALUES ('orga', 'Acme', 'acme'), ('orgb', 'Bolt', 'bolt')`,
			`INSERT INTO device_groups (guid, name) VALUES ('g-open', 'Tills')`,
			`INSERT INTO device_groups (guid, name) VALUES ('g-closed', 'Servers')`,
			`INSERT INTO device_group_user_access (device_group_id, user_id) SELECT g.id, u.id FROM device_groups g, users u WHERE g.guid = 'g-closed' AND u.role = 'viewer'`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(ctx, `INSERT INTO org_users (id, org_id, username, password_hash, server_user_id, role) VALUES ('m1', 'orga', 'x', 'x', ?, 'user')`, operator); err != nil {
			t.Fatal(err)
		}
		group := func(guid string) (id string) {
			if err := db.QueryRow(ctx, `SELECT CAST(id AS TEXT) FROM device_groups WHERE guid = ?`, guid).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return id
		}
		admin := w.As("admin")
		ids := map[string]string{}
		for name, scope := range map[string]string{"All": `"",""`, "Acme": `"organization","orga"`, "Bolt": `"organization","orgb"`,
			"Tills": `"device_group","` + group("g-open") + `"`, "Servers": `"device_group","` + group("g-closed") + `"`} {
			kind, id, _ := strings.Cut(scope, ",")
			var made view
			data(t, admin.Do("POST", "/api/integrations/targets", `{"kind":"slack","name":"`+name+`","events":[],"secrets":{"webhook_url":"https://hooks.slack.com/services/T0/B0/x"},
				"scope_type":`+kind+`,"scope_id":`+id+`}`), &made)
			ids[name] = made.ID
		}
		names := func(role string) string {
			var got struct {
				Channels []struct {
					Name      string `json:"name"`
					ScopeName string `json:"scope_name"`
				} `json:"channels"`
			}
			data(t, w.As(role).Do("GET", "/api/integrations/channels", ""), &got)
			var out []string
			for _, c := range got.Channels {
				if c.Name != "All" && c.ScopeName != c.Name {
					t.Errorf("%s is limited to %q", c.Name, c.ScopeName)
				}
				out = append(out, c.Name)
			}
			return strings.Join(out, " ")
		}
		if got := names("admin"); got != "Acme All Bolt Servers Tills" {
			t.Errorf("an admin sees %s", got)
		}
		if got := names("operator"); got != "Acme All Tills" {
			t.Errorf("an operator of Acme sees %s", got)
		}
		// The picker asks which of the ones it can't name exist
		var asked struct {
			Outside []string `json:"outside"`
		}
		data(t, w.As("operator").Do("GET", "/api/integrations/channels?picked="+ids["Acme"]+","+ids["Bolt"]+",gone", ""), &asked)
		if len(asked.Outside) != 1 || asked.Outside[0] != ids["Bolt"] {
			t.Errorf("out of the operator's reach: %v, want Bolt's", asked.Outside)
		}
		var hook view
		data(t, admin.Do("POST", "/api/integrations/targets", `{"kind":"webhook","name":"Hook","url":"https://hooks.example.com/x","events":["alert.raised"]}`), &hook)
		deps := w.Server.Deps()
		all := []string{ids["All"], ids["Acme"], ids["Bolt"], ids["Tills"], ids["Servers"], hook.ID, "gone"}
		for _, tt := range []struct {
			who     string
			user    *session.User
			trusted bool
			want    int
		}{
			{"an admin", &session.User{ID: 1, Username: "a", Role: "admin"}, true, 0},
			{"an admin's token that isn't full", &session.User{ID: 1 << 40, Username: "a", Role: "admin"}, false, 3},
			{"an account that is gone", nil, true, 5},
		} {
			out, err := channels.Outside(ctx, deps.Integrations, all, channelreach.Of(ctx, db, deps.Access, tt.user, tt.trusted))
			if err != nil || len(out) != tt.want {
				t.Errorf("%s: %d of them out of reach (%v), want %d", tt.who, len(out), err, tt.want)
			}
		}
	})
}

// Who isn't server-wide can't give a rule a channel out of reach. A rule's
// channel ids are checked as they are stored. One the rule has already stays.
func TestARuleTakesOnlyChannelsInReach(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		storetest.GoServer(t, db)
		w := routetest.New(t, routetest.Options{DB: db, Roles: replay.RoleOverrides{"operator": {"server.config": true}}})
		ctx := context.Background()
		for _, q := range []string{
			`INSERT INTO organizations (id, name, slug) VALUES ('orgb', 'Bolt', 'bolt')`,
			`INSERT INTO alert_rules (id, name, condition_type) VALUES (71, 'Offline', 'device_offline')`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		admin, operator := w.As("admin"), w.As("operator")
		channel := func(name, scope string) string {
			var made view
			data(t, admin.Do("POST", "/api/integrations/targets", `{"kind":"slack","name":"`+name+`","events":[],"secrets":{"webhook_url":"https://hooks.slack.com/services/T0/B0/x"}`+scope+`}`), &made)
			return made.ID
		}
		open, bolt := channel("All", ""), channel("Bolt", `,"scope_type":"organization","scope_id":"orgb"`)
		const at = "/api/integrations/rule-channels/71"
		has := func() string {
			var got struct {
				Channels []string `json:"channels"`
			}
			data(t, admin.Do("GET", at, ""), &got)
			return strings.Join(got.Channels, ",")
		}
		for _, id := range []string{bolt, " " + bolt, bolt + `\t`} {
			if res := operator.Do("PUT", at, `{"channels":["`+open+`","`+id+`"]}`); res.Status != http.StatusForbidden || has() != "" {
				t.Errorf("a channel of Bolt as %q: %d %s, the rule has %q", id, res.Status, res.Body, has())
			}
		}
		if res := admin.Do("PUT", at, `{"channels":["`+bolt+`"]}`); res.Status != http.StatusOK {
			t.Fatalf("an admin: %d %s", res.Status, res.Body)
		}
		if res := operator.Do("PUT", at, `{"channels":["`+bolt+`","`+open+`"]}`); res.Status != http.StatusOK || !strings.Contains(has(), bolt) || !strings.Contains(has(), open) {
			t.Errorf("a channel added beside the one of Bolt: %d %s, the rule has %q", res.Status, res.Body, has())
		}
	})
}
