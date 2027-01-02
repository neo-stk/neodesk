package settings_test

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// uploadedBackground uploads a PNG background with target (none for "")
// and returns its file name.
func uploadedBackground(t *testing.T, a *routetest.Agent, target string) string {
	t.Helper()
	parts := []part{{field: "background", name: "wall.png", contentType: "image/png", content: pngBytes}}
	if target != "" {
		parts = append(parts, part{field: "target", content: []byte(target)})
	}
	res := upload(t, a, "/api/settings/branding/upload-background", parts...)
	url, _ := decode(t, res.Body)["url"].(string)
	if res.Status != http.StatusOK || !strings.HasPrefix(url, "/uploads/bg-") {
		t.Fatalf("upload with target %q: %d %s", target, res.Status, res.Body)
	}
	return strings.TrimPrefix(url, "/uploads/")
}

// inUse is the list of backgrounds as name -> in_use.
func inUse(t *testing.T, a *routetest.Agent) map[string]any {
	t.Helper()
	res := a.Do("GET", "/api/settings/branding/backgrounds", "")
	if res.Status != http.StatusOK {
		t.Fatalf("backgrounds: %d %s", res.Status, res.Body)
	}
	out := map[string]any{}
	list, _ := decode(t, res.Body)["data"].([]any)
	for _, item := range list {
		o := item.(map[string]any)
		out[o["name"].(string)] = o["in_use"]
	}
	return out
}

// TestUnusedBackgroundsCanBeDeleted: the background list says which
// pictures the settings or a saved profile use, and DELETE
// /api/settings/branding/backgrounds/{name} deletes one that nothing uses
// (#409). One in use is 409 and stays, a name that is no uploaded
// background 404; only branding editors may delete.
func TestUnusedBackgroundsCanBeDeleted(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin := w.As("admin")
		uploads := filepath.Join(w.DataDir, "uploads")
		unused := uploadedBackground(t, admin, "")
		applied := uploadedBackground(t, admin, "login_bg_image_url")
		inProfile := uploadedBackground(t, admin, "")
		// a profile keeps the picture after the settings let go of it
		admin.Do("POST", "/api/settings/branding", `{"agent_bg_image_url":"/uploads/`+inProfile+`","agent_bg_type":"image"}`)
		if res := admin.Do("POST", "/api/settings/branding/profiles", `{"name":"With agent wallpaper"}`); res.Status != http.StatusOK {
			t.Fatalf("profile: %d %s", res.Status, res.Body)
		}
		admin.Do("POST", "/api/settings/branding", `{"agent_bg_image_url":"","agent_bg_type":"default"}`)
		inCSS := uploadedBackground(t, admin, "")
		admin.Do("POST", "/api/settings/branding", `{"custom_css":"body { background: url(/uploads/`+inCSS+`) }"}`)

		want := map[string]any{unused: false, applied: true, inProfile: true, inCSS: true}
		if got := inUse(t, admin); len(got) != len(want) || got[unused] != false || got[applied] != true || got[inProfile] != true || got[inCSS] != true {
			t.Errorf("in_use: %v, want %v", got, want)
		}

		path := func(name string) string { return "/api/settings/branding/backgrounds/" + name }
		if res := w.As("viewer").Do("DELETE", path(unused), ""); res.Status != http.StatusForbidden {
			t.Errorf("viewer: %d %s", res.Status, res.Body)
		}
		auditBefore := len(w.AuditRows())
		for _, name := range []string{applied, inProfile, inCSS} {
			if res := admin.Do("DELETE", path(name), ""); res.Status != http.StatusConflict || res.Body != `{"success":false,"error":"Picture is in use"}` {
				t.Errorf("in use %s: %d %s", name, res.Status, res.Body)
			}
		}
		if err := os.WriteFile(filepath.Join(uploads, "elsewhere.png"), pngBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"bg-0123456789abcdef.png", "elsewhere.png", "logo-0123456789abcdef.png", "bg-0123456789abcdef.png.bak"} {
			if res := admin.Do("DELETE", path(name), ""); res.Status != http.StatusNotFound || res.Body != `{"success":false,"error":"Picture not found"}` {
				t.Errorf("no such picture %s: %d %s", name, res.Status, res.Body)
			}
		}
		if rows := w.AuditRows(); len(rows) != auditBefore {
			t.Errorf("refused deletes were audited: %v", rows[auditBefore:])
		}

		res := admin.Do("DELETE", path(unused), "")
		if res.Status != http.StatusOK || res.Body != `{"success":true,"message":"Background deleted"}` {
			t.Fatalf("delete: %d %s", res.Status, res.Body)
		}
		if got := lastAudit(t, w); got != "branding_bg_delete|Deleted background: "+unused+"|127.0.0.1|1" {
			t.Errorf("audit: %s", got)
		}
		if res := admin.Do("DELETE", path(unused), ""); res.Status != http.StatusNotFound {
			t.Errorf("deleted twice: %d %s", res.Status, res.Body)
		}
		left := files(t, uploads)
		sort.Strings(left)
		wantLeft := []string{applied, inProfile, inCSS, "elsewhere.png"}
		sort.Strings(wantLeft)
		if strings.Join(left, ",") != strings.Join(wantLeft, ",") {
			t.Errorf("uploads after the delete: %v, want %v", left, wantLeft)
		}
	})
}

// TestResetCanRemoveUploadedPictures: Reset to default with
// remove_pictures deletes the uploaded logos and backgrounds that no saved
// profile uses; without it every picture stays (#409).
func TestResetCanRemoveUploadedPictures(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := world(t, db)
		admin := w.As("admin")
		uploads := filepath.Join(w.DataDir, "uploads")
		// a profile that keeps one wallpaper, saved before the rest
		inProfile := uploadedBackground(t, admin, "")
		admin.Do("POST", "/api/settings/branding", `{"login_bg_image_url":"/uploads/`+inProfile+`","login_bg_type":"image"}`)
		if res := admin.Do("POST", "/api/settings/branding/profiles", `{"name":"Keeps a wallpaper"}`); res.Status != http.StatusOK {
			t.Fatalf("profile: %d %s", res.Status, res.Body)
		}
		admin.Do("POST", "/api/settings/branding", `{"login_bg_image_url":"","login_bg_type":"default"}`)
		// pictures the settings use until the reset, and one nothing uses
		res := upload(t, admin, "/api/settings/branding/upload-logo", part{field: "logo", name: "logo.png", contentType: "image/png", content: pngBytes})
		logo := strings.TrimPrefix(decode(t, res.Body)["url"].(string), "/uploads/")
		admin.Do("POST", "/api/settings/branding", `{"logo_type":"image","logo_url":"/uploads/`+logo+`"}`)
		applied := uploadedBackground(t, admin, "bg_image_url")
		unused := uploadedBackground(t, admin, "")
		if err := os.WriteFile(filepath.Join(uploads, "elsewhere.png"), pngBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		all := files(t, uploads)

		res = admin.Do("POST", "/api/settings/branding/reset", `{}`)
		if res.Status != http.StatusOK || res.Body != `{"success":true,"message":"Branding reset to defaults"}` {
			t.Fatalf("reset: %d %s", res.Status, res.Body)
		}
		if got := files(t, uploads); strings.Join(got, ",") != strings.Join(all, ",") {
			t.Errorf("a plain reset removed pictures: %v, before %v", got, all)
		}

		res = admin.Do("POST", "/api/settings/branding/reset", `{"remove_pictures":true}`)
		removed := []string{logo, applied, unused}
		sort.Strings(removed)
		if res.Status != http.StatusOK || res.Body != `{"success":true,"message":"Branding reset to defaults","removed":["`+strings.Join(removed, `","`)+`"]}` {
			t.Fatalf("reset with pictures: %d %s", res.Status, res.Body)
		}
		if got := lastAudit(t, w); got != "branding_reset|Reset branding to defaults; pictures_deleted=3|127.0.0.1|1" {
			t.Errorf("audit: %s", got)
		}
		left := files(t, uploads)
		sort.Strings(left)
		wantLeft := []string{inProfile, "elsewhere.png"}
		sort.Strings(wantLeft)
		if strings.Join(left, ",") != strings.Join(wantLeft, ",") {
			t.Errorf("uploads after the reset: %v, want %v", left, wantLeft)
		}
		// only true asks for it
		if err := os.WriteFile(filepath.Join(uploads, unused), pngBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		admin.Do("POST", "/api/settings/branding/reset", `{"remove_pictures":"yes"}`)
		if _, err := os.Stat(filepath.Join(uploads, unused)); err != nil {
			t.Errorf(`remove_pictures "yes" removed a picture: %v`, err)
		}
	})
}
