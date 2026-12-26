package scim

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The address SCIM gives is the one single sign-on compares with, also
// when the provider did not vouch for the same address at a sign-in.
func TestSetProfileGivesTheSignOnAddress(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		id, err := sdb.Insert(ctx, `INSERT INTO users (username, password_hash, role, auth_provider) VALUES ('ada', 'x', 'viewer', 'scim')`)
		if err != nil {
			t.Fatal(err)
		}
		server := storetest.GoServer(t, sdb)
		address := "ada@example.test"
		if err := server.StoreSignOn(id, address, false, ""); err != nil {
			t.Fatal(err)
		}
		if got, err := server.SignOnAddress(id); err != nil || got != "" {
			t.Fatalf("before: %q, %v", got, err)
		}
		if err := NewStore(sdb, nil).SetProfile(ctx, id, &address, nil); err != nil {
			t.Fatal(err)
		}
		if got, err := server.SignOnAddress(id); err != nil || got != address {
			t.Errorf("after: %q, %v", got, err)
		}
	})
}
