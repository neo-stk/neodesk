package backup

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
)

// storedSetting is the text of a row of settings.
func storedSetting(t *testing.T, in *install, key string) string {
	t.Helper()
	var v string
	if err := in.db.QueryRow(context.Background(), `SELECT value FROM settings WHERE key = ?`, key).Scan(&v); err != nil {
		t.Fatalf("setting %s: %v", key, err)
	}
	return v
}

// withBrandingService gives s a branding service on the install's
// database, loaded.
func withBrandingService(t *testing.T, in *install, s *Service) *branding.Service {
	t.Helper()
	b, err := branding.New(branding.Options{DB: in.db})
	if err != nil {
		t.Fatal(err)
	}
	b.LoadBranding(context.Background())
	s.o.Branding = b
	return b
}

// A full backup a console before 4.0.0 made (format version 1, camelCase
// members; testdata/before-4.0.0, made on main at e52ee72bc) restores: the
// manifest is read with the new names and what the restored tables hold
// gets the 4.0.0 names at once.
func TestRestoresAFullBackupFromBefore400(t *testing.T) {
	archive, err := os.ReadFile(filepath.Join("testdata", "before-4.0.0", "full.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	dialects(t, func(t *testing.T, dialect string) {
		ctx := context.Background()
		in := newInstall(t, dialect)
		s := in.service(t, "4.0.0")
		b := withBrandingService(t, in, s)

		check := s.ValidateFullBackup(archive)
		if !check.Valid || branding.Field(check.Manifest, "db_type") != "sqlite" || check.Manifest.(*branding.Object).Has("dbType") {
			t.Fatalf("validation %v %v, manifest %s", check.Valid, check.Errors, branding.Stringify(check.Manifest))
		}
		res, err := s.RestoreFullBackup(ctx, archive, RestoreOptions{Database: true})
		if err != nil || len(res.Warnings) != 0 {
			t.Fatalf("restore: %+v %v", res, err)
		}
		if got := b.StoredBranding().Text("app_name"); got != "Old Archive Desk" {
			t.Errorf("app_name after the restore: %q", got)
		}
		// The archive's account came with its dates: SQLite kept an empty
		// last_login, which PostgreSQL takes as no time at all
		var created string
		var neverSignedIn bool
		if err := in.db.QueryRow(ctx, `SELECT CAST(created_at AS TEXT), last_login IS NULL OR CAST(last_login AS TEXT) = ''
			FROM users WHERE username = 'old-admin'`).Scan(&created, &neverSignedIn); err != nil {
			t.Fatalf("the archive's account: %v", err)
		}
		if !strings.HasPrefix(created, "2026-12-09") || !neverSignedIn {
			t.Errorf("the archive's account: created_at %q, no last_login %v", created, neverSignedIn)
		}
		var prefs string
		if err := in.db.QueryRow(ctx, "SELECT accessibility FROM user_preferences WHERE user_id = 41").Scan(&prefs); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(prefs, `"reduce_motion":"on"`) || !strings.Contains(prefs, `"pause_live_updates":true`) || strings.Contains(prefs, `"reduceMotion"`) {
			t.Errorf("accessibility after the restore: %s", prefs)
		}
		var flow string
		if err := in.db.QueryRow(ctx, "SELECT flow_json FROM studio_flows WHERE id = 'flow-old'").Scan(&flow); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(flow, `"from_port":"out"`) || !strings.Contains(flow, `"unit_id":1`) || !strings.Contains(flow, `"widget_id":"w1"`) || camelMember(flow) {
			t.Errorf("studio flow after the restore: %s", flow)
		}
		for key, want := range map[string][]string{
			"scheduled_backup_config":         {`"interval_hours":24`, `"retention_count":7`, `"destination_type":"local"`, `"time_of_day":"03:00"`, `"changed_at":`},
			"scheduled_backup_status":         {`"last_success_at":`, `"last_sha256":`, `"last_pruned":`, `"last_error":null`},
			"server_attestation_result":       {`"max_connections":500`, `"ramp_steps":[{"connections":100,"cpu_percent":20.5`, `"final_metrics":{"cpu_percent":61.5`, `"ws_resolved":true`},
			"server_attestation_badge_config": {`"badge_title":"Tested capacity"`, `"tier_labels":{`, `"tier_label":`},
		} {
			got := storedSetting(t, in, key)
			for _, part := range want {
				if !strings.Contains(got, part) {
					t.Errorf("%s has no %s: %s", key, part, got)
				}
			}
			if camelMember(got) {
				t.Errorf("%s keeps a camelCase member: %s", key, got)
			}
		}
	})
}

// A settings snapshot of a console before 4.0.0 restores with its
// branding, its groups and its settings under the 4.0.0 names.
func TestRestoresASnapshotFromBefore400(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "before-4.0.0", "snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	dialects(t, func(t *testing.T, dialect string) {
		ctx := context.Background()
		in := newInstall(t, dialect)
		s := in.service(t, "4.0.0")
		s.o.Groups = devicegroups.New(devicegroups.Options{DB: in.db})
		b := withBrandingService(t, in, s)

		data, err := branding.ParseJSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		if ok, errs := ValidateBackup(data); !ok {
			t.Fatalf("validation: %v", errs)
		}
		res := s.RestoreBackup(ctx, data, SnapshotOptions{Settings: true, Branding: true, Folders: true, Groups: true, AddressBooks: true})
		if len(res.Warnings) != 0 || !containsAll(res.Restored, "settings", "branding") {
			t.Fatalf("restore: %+v", res)
		}
		if got := b.StoredBranding().Text("app_name"); got != "Old Archive Desk" {
			t.Errorf("app_name after the restore: %q", got)
		}
		if got := storedSetting(t, in, "scheduled_backup_config"); !strings.Contains(got, `"interval_hours":24`) || camelMember(got) {
			t.Errorf("scheduled_backup_config: %s", got)
		}
	})
}

// A backup made now has format version 2 and no camelCase member in its
// manifest, its server part or its snapshot.
func TestBackupsOf400HaveSnakeCaseNames(t *testing.T) {
	ctx := context.Background()
	in := newInstall(t, "sqlite")
	s := in.snapshotService(t)
	withBrandingService(t, in, s)
	archive, _, err := s.CreateFullBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files, err := ExtractTarGz(archive, s.o.Limits)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"manifest.json", "goserver/data.json"} {
		data, ok := files.Get(name)
		if !ok {
			t.Fatalf("no %s", name)
		}
		if camelMember(string(data)) {
			t.Errorf("%s has a camelCase member: %s", name, data)
		}
	}
	if data, _ := files.Get("manifest.json"); !strings.Contains(string(data), `"_version": 2`) {
		t.Errorf("manifest: %s", data)
	}
	snap, err := s.CreateBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if text := branding.Stringify(snap); camelMember(text) || !strings.Contains(text, `"_version":2,`) {
		t.Errorf("snapshot: %v in %s", camelMemberName.FindAllString(text, -1), text)
	}
}

// camelMember reports whether a JSON text has a member named in
// camelCase, other than what the API server sends as it is (devices and
// audit events keep their own names).
func camelMember(text string) bool {
	for _, m := range camelMemberName.FindAllStringSubmatch(text, -1) {
		if !serverOwnNames[m[1]] {
			return true
		}
	}
	return false
}

func containsAll(list []string, want ...string) bool {
	for _, w := range want {
		found := false
		for _, item := range list {
			found = found || item == w
		}
		if !found {
			return false
		}
	}
	return true
}

var camelMemberName = regexp.MustCompile(`"([a-z][a-z0-9]*[A-Z][A-Za-z0-9]*)"\s*:`)

// serverOwnNames are none so far: a member the API server answers with is
// renamed in its own layer.
var serverOwnNames = map[string]bool{}
