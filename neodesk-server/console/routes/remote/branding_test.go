package remote

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/brandmode"
	"github.com/neo-stk/neodesk/neodesk-server/console/branding"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The remote sign-in and guest pages read the console's branding as it
// is now: a name saved after the start shows at once, with no restart
// (BR17). The pages read d.Branding, the cache every branding write
// reloads.
func TestRemotePagesShowTheSavedBranding(t *testing.T) {
	db := storetest.Migrated(t)
	w := newWorld(t, db, "1.0.0", false)
	svc, err := branding.New(branding.Options{DB: db})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	svc.LoadBranding(ctx)
	w.deps.Branding = svc
	w.deps.Router, w.deps.Early = kit.NewRouter(), kit.NewRouter()
	src := w.sources("1.0.0")
	src.branding = defaultSources(w.deps).branding
	register(w.deps, src)
	appName := func(path string) string {
		rec := w.do(&vector{Request: request{Method: "GET", Path: path}})
		var page struct {
			AppName string `json:"app_name"`
			Page    struct {
				AppName string `json:"app_name"`
			} `json:"page"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		if page.AppName != "" {
			return page.AppName
		}
		return page.Page.AppName
	}
	if got := appName("/api/remote/login-info"); got != "NeoDesk" {
		t.Fatalf("before the save the sign-in page says %q", got)
	}
	update, err := branding.ParseJSON([]byte(`{"app_name":"Front Desk Remote","logo_dark_url":"/uploads/logo-00000000000000aa.png"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SaveBranding(ctx, update); err != nil {
		t.Fatal(err)
	}
	// A save alone leaves the mode; the hoster's branding shows in custom mode
	if got := appName("/api/remote/login-info"); got != "NeoDesk" {
		t.Errorf("a save in NeoDesk mode shows %q on the sign-in page, want NeoDesk", got)
	}
	if err := svc.SetMode(ctx, brandmode.Custom); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/remote/login-info", "/api/remote/guest-info"} {
		if got := appName(path); got != "Front Desk Remote" {
			t.Errorf("%s says %q after the save, want the saved name", path, got)
		}
	}
	// The logo for dark backgrounds reaches RemoteBrand
	rec := w.do(&vector{Request: request{Method: "GET", Path: "/api/remote/login-info"}})
	var page struct {
		Branding struct {
			LogoDarkURL string `json:"logo_dark_url"`
		} `json:"branding"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.Branding.LogoDarkURL != "/uploads/logo-00000000000000aa.png" {
		t.Errorf("the sign-in page's branding has logo_dark_url %q, want the saved one: %s", page.Branding.LogoDarkURL, rec.Body.String())
	}
}
