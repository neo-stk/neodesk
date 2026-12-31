package silentinstall_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/silentinstall"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/rolegrant"
)

const msiBytes = "MSI of the generic support release"

// silentInstallWorld is a console on SQLite and PostgreSQL with the enrollment
// tokens of the signal server's table, a folder, and, with release, an
// imported generic Support Agent release with an x64 MSI.
func silentInstallWorld(t *testing.T, release bool, test func(t *testing.T, w *routetest.World)) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		storetest.GoServer(t, sdb)
		ctx := context.Background()
		for _, row := range [][]any{
			{silentinstall.HashToken("0123456789abcdef0123456789abcdef"), "pending", "", 1, 0},
			{silentinstall.HashToken("usedusedusedusedusedusedusedused"), "active", "523456781", 1, 1},
			{silentinstall.HashToken("revokedrevokedrevokedrevokedrevo"), "revoked", "", 1, 0},
		} {
			if _, err := sdb.Exec(ctx, `INSERT INTO device_tokens (token_hash, token_prefix, name, status, peer_id, max_uses, use_count) VALUES (?, 'x', 'test', ?, ?, ?, ?)`, row...); err != nil {
				t.Fatal(err)
			}
		}
		// Rollout tokens (A278): one with places left, one used up, one past
		// its expiry that no clean-up marked expired yet
		for _, row := range [][]any{
			{silentinstall.HashToken("rolloutrolloutrolloutrolloutroll"), "active", 100, 40, "2999-01-01T00:00:00Z"},
			{silentinstall.HashToken("fullfullfullfullfullfullfullfull"), "active", 2, 2, "2999-01-01T00:00:00Z"},
			{silentinstall.HashToken("pastpastpastpastpastpastpastpast"), "pending", 100, 0, "2001-01-01T00:00:00Z"},
		} {
			if _, err := sdb.Exec(ctx, `INSERT INTO device_tokens (token_hash, token_prefix, name, status, peer_id, max_uses, use_count, expires_at, kind)
				VALUES (?, 'x', 'rollout', ?, '', ?, ?, ?, 'rollout')`, row...); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := sdb.Exec(ctx, `INSERT INTO folders (id, name) VALUES (7, 'Front office')`); err != nil {
			t.Fatal(err)
		}
		w := routetest.New(t, routetest.Options{DB: sdb})
		if release {
			dir := filepath.Join(w.DataDir, "modules", "neodesk-companion-releases", "support-v1.2.0")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			manifest := `{"release_tag":"support-v1.2.0","assets":[
				{"name":"neodesk-support-generic-windows-x86_64.zip","platform":"windows","arch":"x86_64","format":"zip"},
				{"name":"neodesk-support-generic-windows-x86_64.msi","platform":"windows","arch":"x86_64","format":"msi"}]}`
			for name, content := range map[string]string{
				"manifest.json": manifest,
				"neodesk-support-generic-windows-x86_64.msi": msiBytes,
				"neodesk-support-generic-windows-x86_64.zip": "zip",
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		test(t, w)
	})
}

// The setup names the server's values and the release's MSI; it is for
// accounts with enrollment.manage.
func TestSilentInstallSetupNamesTheServerAndTheMSI(t *testing.T) {
	silentInstallWorld(t, true, func(t *testing.T, w *routetest.World) {
		got := w.As("admin").Do(http.MethodGet, "/api/panel/companion/setup", "")
		var answer struct {
			Success bool                 `json:"success"`
			Server  silentinstall.Server `json:"server"`
			Release *silentinstall.Release
		}
		if err := json.Unmarshal([]byte(got.Body), &answer); err != nil || got.Status != http.StatusOK || !answer.Success {
			t.Fatalf("setup: %d %s", got.Status, got.Body)
		}
		if answer.Release == nil || answer.Release.Tag != "support-v1.2.0" || len(answer.Release.Packages) != 1 ||
			answer.Release.Packages[0] != (silentinstall.Package{
				Arch:        "x86_64",
				Name:        "neodesk-support-generic-windows-x86_64.msi",
				Size:        int64(len(msiBytes)),
				DownloadURL: "/downloads/companion/support-v1.2.0/neodesk-support-generic-windows-x86_64.msi",
			}) {
			t.Errorf("release = %+v, want the x64 MSI of support-v1.2.0", answer.Release)
		}
		if answer.Server.IDServer == "" {
			t.Errorf("server = %+v, want the ID server", answer.Server)
		}
		for _, role := range []string{"viewer", "operator"} {
			if got := w.As(role).Do(http.MethodGet, "/api/panel/companion/setup", ""); got.Status != http.StatusForbidden {
				t.Errorf("%s: %d, want 403", role, got.Status)
			}
		}
	})
}

// Without an imported release the setup says so and the download is 409.
func TestSilentInstallInstallerNeedsARelease(t *testing.T) {
	silentInstallWorld(t, false, func(t *testing.T, w *routetest.World) {
		if got := w.As("admin").Do(http.MethodGet, "/api/panel/companion/setup", ""); !strings.Contains(got.Body, `"release":null`) {
			t.Errorf("setup without a release: %s", got.Body)
		}
		got := w.As("admin").Do(http.MethodPost, "/api/panel/companion/installer", `{"token":"0123456789abcdef0123456789abcdef"}`)
		if got.Status != http.StatusConflict || !strings.Contains(got.Body, `"code":"no_release"`) {
			t.Errorf("download without a release: %d %s", got.Status, got.Body)
		}
	})
}

// The download is the release's MSI as neodesk-companion.msi with an
// install.cmd that installs it silently with the token and the group.
func TestSilentInstallInstallerCarriesTheProperties(t *testing.T) {
	silentInstallWorld(t, true, func(t *testing.T, w *routetest.World) {
		got := w.As("admin").Do(http.MethodPost, "/api/panel/companion/installer", `{"token":"0123456789abcdef0123456789abcdef","group":7}`)
		if got.Status != http.StatusOK || got.Header.Get("Content-Type") != "application/zip" {
			t.Fatalf("download: %d %s %.200s", got.Status, got.Header.Get("Content-Type"), got.Body)
		}
		if cd := got.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, `attachment; filename="neodesk-companion-`) {
			t.Errorf("Content-Disposition = %q", cd)
		}
		files := unzip(t, got.Body)
		if files[silentinstall.MSIName] != msiBytes {
			t.Errorf("%s = %q, want the release's MSI", silentinstall.MSIName, files[silentinstall.MSIName])
		}
		cmd := files["install.cmd"]
		for _, want := range []string{
			`msiexec /i "%~dp0neodesk-companion.msi" /qn SERVER=`,
			" TOKEN=0123456789abcdef0123456789abcdef GROUP=7\r\n",
			"net session >nul 2>&1\r\n",
		} {
			if !strings.Contains(cmd, want) {
				t.Errorf("install.cmd lacks %q:\n%s", want, cmd)
			}
		}
		if !strings.Contains(cmd, " KEY=") && !strings.Contains(cmd, " API=") {
			t.Errorf("install.cmd names neither KEY nor API:\n%s", cmd)
		}
	})
}

// A rollout token with places left gives an installer, although
// computers joined with it already.
func TestSilentInstallInstallerTakesARolloutToken(t *testing.T) {
	silentInstallWorld(t, true, func(t *testing.T, w *routetest.World) {
		got := w.As("admin").Do(http.MethodPost, "/api/panel/companion/installer", `{"token":"rolloutrolloutrolloutrolloutroll"}`)
		if got.Status != http.StatusOK {
			t.Fatalf("download with a rollout token: %d %.300s", got.Status, got.Body)
		}
		if cmd := unzip(t, got.Body)["install.cmd"]; !strings.Contains(cmd, " TOKEN=rolloutrolloutrolloutrolloutroll") {
			t.Errorf("install.cmd lacks the token:\n%s", cmd)
		}
	})
}

// What can't make a working install is refused before anything is sent.
func TestSilentInstallInstallerRefusesWhatCantWork(t *testing.T) {
	silentInstallWorld(t, true, func(t *testing.T, w *routetest.World) {
		for body, code := range map[string]string{
			`{}`:                "invalid_token",
			`{"token":"short"}`: "invalid_token",
			`{"token":"0123456789abcdef0123456789abcdee"}`:              "token_unknown",
			`{"token":"revokedrevokedrevokedrevokedrevo"}`:              "token_unknown",
			`{"token":"usedusedusedusedusedusedusedused"}`:              "token_used",
			`{"token":"fullfullfullfullfullfullfullfull"}`:              "token_full",
			`{"token":"pastpastpastpastpastpastpastpast"}`:              "token_unknown",
			`{"token":"0123456789abcdef0123456789abcdef","group":99}`:   "invalid_group",
			`{"token":"0123456789abcdef0123456789abcdef","group":"x"}`:  "invalid_group",
			`{"token":"0123456789abcdef0123456789abcdef","arch":"arm"}`: "no_release",
		} {
			got := w.As("admin").Do(http.MethodPost, "/api/panel/companion/installer", body)
			if got.Status < 400 || !strings.Contains(got.Body, `"code":"`+code+`"`) {
				t.Errorf("%s: %d %s, want %s", body, got.Status, got.Body, code)
			}
		}
		// A folder with an access list the account isn't on
		for _, q := range []string{
			`INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('folder_7', 'Front office', '', '', 'manual', '')`,
			`INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 1 FROM device_groups WHERE guid = 'folder_7'`,
		} {
			if _, err := w.DB.Exec(context.Background(), q); err != nil {
				t.Fatal(err)
			}
		}
		rolegrant.Grant(t, "operator", "enrollment.manage")
		for role, want := range map[string]int{"operator": http.StatusForbidden, "admin": http.StatusOK} {
			if got := w.As(role).Do(http.MethodPost, "/api/panel/companion/installer", `{"token":"0123456789abcdef0123456789abcdef","group":7}`); got.Status != want {
				t.Errorf("an installer of %s into a closed folder: %d, want %d", role, got.Status, want)
			}
		}
		if got := w.As("viewer").Do(http.MethodPost, "/api/panel/companion/installer", `{"token":"0123456789abcdef0123456789abcdef"}`); got.Status != http.StatusForbidden {
			t.Errorf("viewer: %d, want 403", got.Status)
		}
		// Only the console and the command line called the old addresses:
		// they are gone
		for method, path := range map[string]string{http.MethodGet: "/api/panel/receiver/setup", http.MethodPost: "/api/panel/receiver/installer"} {
			if got := w.As("admin").Do(method, path, `{"token":"0123456789abcdef0123456789abcdef"}`); got.Status != http.StatusNotFound {
				t.Errorf("%s %s after the rename: %d %s, want 404", method, path, got.Status, got.Body)
			}
		}
	})
}

func unzip(t *testing.T, body string) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader([]byte(body)), int64(len(body)))
	if err != nil {
		t.Fatalf("no zip: %v", err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		rc.Close()
		out[f.Name] = string(data)
	}
	return out
}

// The command and install.cmd quote what msiexec would split, and the
// batch file doubles a percent sign.
func TestSilentInstallCommandQuotesValues(t *testing.T) {
	p := silentinstall.Properties{
		Server: silentinstall.Server{IDServer: "support.example.com:21116", Key: "abc+/=", APIServer: "https://support.example.com/a b"},
		Token:  "tok%en", Group: 12,
	}
	want := `msiexec /i neodesk-companion.msi /qn SERVER=support.example.com:21116 KEY=abc+/= API="https://support.example.com/a b" TOKEN=tok%en GROUP=12`
	if got := silentinstall.Command(p); got != want {
		t.Errorf("Command:\n got  %s\n want %s", got, want)
	}
	if cmd := silentinstall.InstallCmd(p); !strings.Contains(cmd, ` TOKEN=tok%%en GROUP=12`) {
		t.Errorf("install.cmd does not double the percent sign:\n%s", cmd)
	}
	if got := silentinstall.Command(silentinstall.Properties{Server: silentinstall.Server{IDServer: "h", Key: "k"}, Token: "t"}); got != "msiexec /i neodesk-companion.msi /qn SERVER=h KEY=k TOKEN=t" {
		t.Errorf("without API and GROUP: %s", got)
	}
}
