package users_test

import (
	"context"
	"strconv"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// TestOwnSignInChangesOnYourAccount: on the Users page an admin can't set
// their own password or change their own email address, which Your
// account does after asking for the current password. Saving their own
// account with the address as it is still works, and another account's
// password and address still change.
func TestOwnSignInChangesOnYourAccount(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		w := world(t, storetest.Prepare(t, db, storetest.GoServerFirst), routetest.Options{Env: map[string]string{"LOGIN_RATE_LIMIT_MAX": "1000"}})
		ctx := context.Background()
		if db.IsPostgres() {
			if _, err := db.Exec(ctx, `SELECT setval(pg_get_serial_sequence('users', 'id'), (SELECT MAX(id) FROM users))`); err != nil {
				t.Fatal(err)
			}
		}
		own := strconv.FormatInt(routetest.RoleIDs["admin"], 10)
		if _, err := db.Exec(ctx, `UPDATE users SET email = 'admin@example.com' WHERE id = ?`, routetest.RoleIDs["admin"]); err != nil {
			t.Fatal(err)
		}
		hashOf := func() string {
			var hash string
			if err := db.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = ?`, routetest.RoleIDs["admin"]).Scan(&hash); err != nil {
				t.Fatal(err)
			}
			return hash
		}
		before := hashOf()
		admin := w.As("admin")
		// The test's language files (testdata/lang) lack the key, so the
		// answer names it: "Change your own sign-in on Your account."
		refused := `{"success":false,"error":"users.security_own"}`

		expect(t, "own password", admin.Do("PATCH", "/api/users/"+own, `{"password":"Taken-Over-1!"}`), 400, refused)
		expect(t, "own reset", admin.Do("POST", "/api/users/"+own+"/reset-password", `{"new_password":"Taken-Over-1!"}`), 400, refused)
		expect(t, "own address", admin.Do("PATCH", "/api/users/"+own, `{"email":"attacker@example.com"}`), 400, refused)
		expect(t, "own address taken away", admin.Do("PATCH", "/api/users/"+own, `{"email":""}`), 400, refused)
		if hashOf() != before {
			t.Error("the own password changed")
		}
		var email string
		if err := db.QueryRow(ctx, `SELECT COALESCE(email, '') FROM users WHERE id = ?`, routetest.RoleIDs["admin"]).Scan(&email); err != nil || email != "admin@example.com" {
			t.Errorf("own address afterwards: %q, %v", email, err)
		}

		// The edit sheet sends the address as it is with every save
		if got := admin.Do("PATCH", "/api/users/"+own, `{"email":" admin@example.com ","group_guids":[]}`); got.Status != 200 {
			t.Errorf("own save with the same address: %d %s", got.Status, got.Body)
		}

		id := createdID(t, admin.Do("POST", "/api/users", `{"username":"otto","password":"First-Pass-1!","role":"operator"}`))
		if got := admin.Do("PATCH", "/api/users/"+id, `{"password":"Second-Pass-2!","email":"otto@example.com"}`); got.Status != 200 {
			t.Errorf("another account: %d %s", got.Status, got.Body)
		}
		if got := admin.Do("POST", "/api/users/"+id+"/reset-password", `{"new_password":"Third-Pass-3!"}`); got.Status != 200 {
			t.Errorf("another account's reset: %d %s", got.Status, got.Body)
		}
	})
}
