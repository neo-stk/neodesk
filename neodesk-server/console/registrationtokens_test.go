package console

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// On a managed or locked server the tokens of computers without an approval
// end once, with one server event that counts them; the computers and their
// join requests stay. Tokens of admitted computers stay, as do all in open
// mode. While the mode can't be read nothing changes, and a later try does it.
func TestRegistrationTokensAreCheckedOnce(t *testing.T) {
	for _, c := range []struct {
		name string
		// running are the modes of the tries, one after the other; "" fails
		running []string
		ends    bool
		// saved is the mode in the settings, which the environment overrides
		// when forced
		saved  string
		forced bool
	}{
		{name: "managed", running: []string{"managed", "managed"}, ends: true},
		{name: "locked", running: []string{"locked"}, ends: true},
		{name: "open, then managed", running: []string{"open", "managed"}},
		{name: "unread", running: []string{""}},
		{name: "unread, then managed", running: []string{"", "managed"}, ends: true},
		{name: "forced managed, open saved", running: []string{"managed"}, ends: true, saved: "open", forced: true},
		{name: "forced open, managed saved", running: []string{"open"}, saved: "managed", forced: true},
		{name: "managed, no mode saved", running: []string{"managed"}, ends: true, saved: "closed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sdb := storetest.Migrated(t)
			gdb := storetest.GoServer(t, sdb)
			cfg := config.DefaultConfig()
			w := newWorld(t, setup{db: sdb, api: api.New(cfg, gdb, peer.NewMap(), nil, "test").InternalHandler()})
			ctx := context.Background()
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := sdb.Exec(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			live := func() (devices []string) {
				t.Helper()
				rows, err := sdb.Query(ctx, "SELECT peer_id FROM device_tokens WHERE status = 'active' AND created_by = 'system' ORDER BY peer_id")
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				for rows.Next() {
					var id string
					if err := rows.Scan(&id); err != nil {
						t.Fatal(err)
					}
					devices = append(devices, id)
				}
				return devices
			}
			token := func(device, note string) {
				t.Helper()
				if _, err := w.s.Deps().Authn.IssueDeviceToken(ctx, device, note); err != nil {
					t.Fatal(err)
				}
			}

			nobody := []string{"NOBODY1", "NOBODY2", "JOINED1"}
			admitted := []string{"DEPLOYED1", "ENROLLED1", "HASKEY1", "INVITED1", "LANOK1", "TEMPLATE1", "TOKENED1"}
			token("INVITED1", "Issued at a join with invite 0123456789abcdef")
			for _, device := range append(slices.Clone(nobody), admitted...) {
				token(device, authn.NoteRegistrationToken)
			}
			token("OTHER1", "Issued at the approval of its registration")
			exec("INSERT INTO peers (id) VALUES ('NOBODY2'), ('ENROLLED1'), ('JOINED1')")
			exec("INSERT INTO peers (id, pk) VALUES ('HASKEY1', ?)", make([]byte, 32))
			exec("INSERT INTO server_config (key, value) VALUES ('device_public_key_ENROLLED1', 'a key'), ('enrollment_decision_JOINED1', ?), ('enrollment_decision_NOBODY1', ?)",
				`{"status":"approved"}`, `{"status":"rejected"}`)
			exec("INSERT INTO pending_registrations (device_id, status) VALUES ('LANOK1', 'approved'), ('NOBODY1', 'pending')")
			exec("INSERT INTO agent_templates (name, enrollment_token, enrolled_device_id) VALUES ('kiosk', 'a token', 'TEMPLATE1')")
			exec("INSERT INTO device_tokens (token_hash, peer_id, status, created_by) VALUES ('h1', 'TOKENED1', 'active', 'admin'), ('h2', 'deploy:DEPLOYED1', 'active', 'admin')")

			cfg.EnrollmentModeEnvOverride = c.forced
			if c.saved != "" {
				exec("INSERT INTO server_config (key, value) VALUES ('enrollment_mode', ?)", c.saved)
			}
			for _, mode := range c.running {
				cfg.EnrollmentMode = mode
				if mode == "" {
					// Saved as another one than the server runs in
					cfg.EnrollmentMode = "open"
					exec("INSERT INTO server_config (key, value) VALUES ('enrollment_mode', 'managed')")
				}
				if err := w.s.endRegistrationTokens(ctx, gdb); (err != nil) != (mode == "") {
					t.Fatalf("mode %q: %v", mode, err)
				}
			}

			want := append(slices.Clone(admitted), "OTHER1")
			if !c.ends {
				want = append(want, nobody...)
			}
			slices.Sort(want)
			if got := live(); !slices.Equal(got, want) {
				t.Errorf("live tokens of %v, want %v", got, want)
			}
			var events int
			var details string
			if err := sdb.QueryRow(ctx, "SELECT COUNT(*), COALESCE(MAX(details), '') FROM server_events WHERE action = 'token_revoked'").Scan(&events, &details); err != nil {
				t.Fatal(err)
			}
			if !c.ends && events != 0 || c.ends && (events != 1 || !strings.Contains(details, `"count":"3"`) || !strings.Contains(details, "NOBODY1, NOBODY2, JOINED1") || !strings.Contains(details, "stay")) {
				t.Errorf("%d server events, %s", events, details)
			}
			var kept int
			if err := sdb.QueryRow(ctx, `SELECT COUNT(*) FROM peers p JOIN server_config c ON c.key = 'enrollment_decision_' || p.id
				WHERE p.id = 'JOINED1' AND c.value = '{"status":"approved"}'`).Scan(&kept); err != nil || kept != 1 {
				t.Errorf("the approved computer or its approval is gone: %d, %v", kept, err)
			}
		})
	}
}
