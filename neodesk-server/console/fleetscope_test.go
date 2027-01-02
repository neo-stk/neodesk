package console

import (
	"context"
	"errors"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/api"
	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// The device scope a fleet run of an account keeps to is the one the
// account has in the console: an operator given one of two devices
// reaches that one, an admin every device, and a name that is no account
// none (#382).
func TestFleetScopeOfAnAccount(t *testing.T) {
	db := storetest.Migrated(t)
	gdb := storetest.GoServer(t, db)
	apiSrv := api.New(config.DefaultConfig(), gdb, peer.NewMap(), nil, "test")
	// Fleet tasks need org.manage_devices, which the operator role is given
	// here: technicians don't hold it by default
	if err := gdb.SetRolePermission("operator", "org.manage_devices", true); err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, setup{db: db, api: apiSrv.InternalHandler(), options: func(o *Options) { o.Roles = gdb }})
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO peers (id) VALUES ('111000111')`,
		`INSERT INTO peers (id) VALUES ('222000222')`,
		`INSERT INTO user_peer_grants (user_id, peer_id) VALUES (5, '111000111')`,
		// Restricted: an operator sees only what it was given
		`INSERT INTO settings (key, value) VALUES ('device_scope_default', 'restricted')`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	allowed, err := w.s.FleetScope(ctx, "e2e_operator")
	if err != nil || allowed == nil {
		t.Fatalf("operator: %v, limited %v", err, allowed != nil)
	}
	if !allowed("111000111") || allowed("222000222") {
		t.Errorf("operator reaches 111000111 %v, 222000222 %v; want only the granted one", allowed("111000111"), allowed("222000222"))
	}
	if allowed, err := w.s.FleetScope(ctx, "e2e_admin"); err != nil || allowed != nil {
		t.Errorf("admin: %v, limited %v; want every device", err, allowed != nil)
	}
	// A disabled account, and one whose role lacks Fleet, reach nothing (#522)
	if _, err := db.Exec(ctx, `UPDATE users SET disabled = 1 WHERE username = 'e2e_super_admin'`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.FleetScope(ctx, "e2e_super_admin"); !errors.Is(err, api.ErrFleetAccountDisabled) {
		t.Errorf("a disabled account: %v, want ErrFleetAccountDisabled", err)
	}
	if _, err := w.s.FleetScope(ctx, "e2e_viewer"); !errors.Is(err, api.ErrFleetAccountNoFleet) {
		t.Errorf("a viewer: %v, want ErrFleetAccountNoFleet", err)
	}
	for _, name := range []string{"nobody", ""} {
		if _, err := w.s.FleetScope(ctx, name); !errors.Is(err, api.ErrFleetAccountGone) {
			t.Errorf("%q: %v, want ErrFleetAccountGone", name, err)
		}
	}
}
