package mail

import (
	"context"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/brandmode"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The mail footer's contact takes the client branding's company, e-mail
// and website for its empty fields in custom mode only: in NeoDesk mode
// nothing of the hoster's client branding is applied.
func TestContactFallbackObeysTheBrandingMode(t *testing.T) {
	ctx := context.Background()
	db := storetest.Migrated(t)
	create := db.Pick(`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '')`)
	if _, err := db.Exec(ctx, create); err != nil {
		t.Fatal(err)
	}
	set := func(key, value string) {
		t.Helper()
		if _, err := db.Exec(ctx, `INSERT INTO server_config (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
			t.Fatal(err)
		}
	}
	set("branding_company_name", "Nordlicht IT")
	set("branding_email", "support@nordlicht-it.example")
	set("branding_website", "https://nordlicht-it.example")
	s := New(Options{DB: db})

	set(brandmode.Key, brandmode.Custom)
	if c := s.Contact(ctx); c.Organisation != "Nordlicht IT" || c.Email != "support@nordlicht-it.example" || c.URL != "https://nordlicht-it.example" {
		t.Errorf("custom mode: %+v, want the client branding's contact", c)
	}
	set(brandmode.Key, brandmode.NeoDesk)
	if c := s.Contact(ctx); c.Organisation != "" || c.Email != "" || c.URL != "" {
		t.Errorf("NeoDesk mode: %+v, want no contact", c)
	}
}
