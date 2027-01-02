package generator_test

import (
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The old toml generator, the bundle list and a bundle's branding refuse
// a member under its name before 4.0.0 with the name it has now.
func TestGeneratorRequestsRefuseTheOldNames(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := replay.NewWorld(t, db, nil)
		for _, c := range []struct{ method, path, body, want string }{
			{"POST", "/api/generator/generate-config", `{"serverHost":"desk.example.com"}`,
				`{"success":false,"error":"serverHost is now named server_host; send server_host"}`},
			{"GET", "/api/generator/bundles?includeLegacy=1", "",
				`{"success":false,"error":"includeLegacy is now named include_legacy; send include_legacy"}`},
			{"POST", "/api/generator/preview", `{"branding":{"app_name":"Acme","primaryColor":"#123456"}}`,
				`{"success":false,"error":"primaryColor is now named primary_color; send primary_color"}`},
			{"POST", "/api/generator/bundles", `{"name":"x","branding":{"autoStart":true}}`,
				`{"success":false,"error":"autoStart is now named autostart; send autostart"}`},
		} {
			req := replay.Request{Role: "admin", Method: c.method, Path: c.path}
			if c.body != "" {
				req.Body = replay.Text(c.body)
			}
			if got := w.Do(req); got.Status != 400 || got.Body != c.want {
				t.Errorf("%s %s %s: %d %s, want 400 %s", c.method, c.path, c.body, got.Status, got.Body, c.want)
			}
		}
	})
}
