package avatars_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestPicturesOfTheOwnOrganizations: an account sees the names and pictures
// of the members of its organizations and of the server's staff, one with a
// role for the whole server sees everybody's. The list and the picture's own
// address answer alike.
func TestPicturesOfTheOwnOrganizations(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		w := newWorld(t, db, nil)
		ids := map[string]int64{}
		for _, name := range []string{"acme-1", "acme-2", "globex-1", "both", "technician", "chief"} {
			ids[name] = w.user(name)
			w.picture(ids[name], "image/png", pngBytes(1, 32), "v-"+name, "upload", "")
		}
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.Exec(context.Background(), query, args...); err != nil {
				t.Fatal(err)
			}
		}
		exec(`UPDATE users SET role = 'global_admin' WHERE username = 'chief'`)
		for _, org := range []string{"acme", "globex"} {
			exec(`INSERT INTO organizations (id, name, slug) VALUES (?, ?, ?)`, org, org, org)
		}
		for i, m := range [][2]string{{"acme", "acme-1"}, {"acme", "acme-2"}, {"globex", "globex-1"}, {"acme", "both"}, {"globex", "both"}, {"acme", "chief"}} {
			exec(`INSERT INTO org_users (id, org_id, server_user_id, username, password_hash) VALUES (?, ?, ?, ?, 'x')`, fmt.Sprint("m", i), m[0], ids[m[1]], m[1])
		}
		all := []string{"acme-1", "acme-2", "globex-1", "both", "technician", "chief"}
		for _, c := range []struct {
			as, role string
			sees     []string
		}{
			{"acme-1", "viewer", []string{"acme-1", "acme-2", "both", "technician", "chief"}},
			{"globex-1", "operator", []string{"globex-1", "both", "technician", "chief"}},
			{"both", "viewer", all},
			{"technician", "operator", []string{"technician", "chief"}},
			{"chief", "global_admin", all},
		} {
			w.signInAs(ids[c.as], c.role)
			var list struct {
				Data struct {
					Users []struct {
						Username string `json:"username"`
					} `json:"users"`
				} `json:"data"`
			}
			rec := w.send(w.cookie, http.MethodGet, "/api/users/avatars", nil)
			if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
				t.Fatalf("the list as %s: %d %s", c.as, rec.Code, rec.Body)
			}
			var got []string
			for _, u := range list.Data.Users {
				got = append(got, u.Username)
			}
			want := slices.Clone(c.sees)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("the list as %s: %v, want %v", c.as, got, want)
			}
			for name, id := range ids {
				status := http.StatusNotFound
				if slices.Contains(c.sees, name) {
					status = http.StatusOK
				}
				if rec := w.send(w.cookie, http.MethodGet, fmt.Sprintf("/api/users/%d/avatar", id), nil); rec.Code != status {
					t.Errorf("the picture of %s as %s: %d, want %d", name, c.as, rec.Code, status)
				}
			}
		}
	})
}
