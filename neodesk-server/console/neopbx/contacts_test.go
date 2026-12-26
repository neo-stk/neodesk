package neopbx

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

func TestPeopleByTextFindsTheFullName(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if _, err := db.Exec(ctx, "INSERT INTO users (id, username, password_hash, role, first_name, last_name) VALUES (70, 'jsmith', 'x', 'viewer', 'John', 'Özil')"); err != nil {
			t.Fatal(err)
		}
		for q, want := range map[string]int{"john özil": 1, "Özil": 1, "JOHN": 1, "john_özil": 0} {
			if got, err := PeopleByText(ctx, db, q); err != nil || len(got) != want {
				t.Errorf("%q: %d people, %v, want %d", q, len(got), err, want)
			}
		}
	})
}
