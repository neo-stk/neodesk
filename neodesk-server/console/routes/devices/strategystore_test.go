package devices

import (
	"context"
	"regexp"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// TestAssignmentKeys resolves the references of an assignment: a device
// by id, guid or uuid, getting the lower case of a uuid-shaped uuid as
// its guid and a random one otherwise, and keeping it; an account by
// guid, username or id. A check without write finds the same references
// and gives nothing a guid.
func TestAssignmentKeys(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		for _, q := range []string{
			`CREATE TABLE peers (id TEXT PRIMARY KEY, uuid TEXT DEFAULT '', guid TEXT DEFAULT '')`,
			`INSERT INTO peers (id, uuid, guid) VALUES ('U', 'AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEEE', '')`,
			`INSERT INTO peers (id, uuid, guid) VALUES ('N', 'not-a-uuid-at-all-but-36-chars-long', '')`,
			`INSERT INTO peers (id, uuid, guid) VALUES ('G', 'u-g', 'g1')`,
			`INSERT INTO users (id, username, password_hash, role, guid) VALUES (21, 'ann', 'x', 'viewer', ''), (22, 'bob', 'x', 'viewer', 'guid-bob')`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		for _, ref := range []string{"U", "N", "G"} {
			if got, err := resolvePeerAssignmentKey(ctx, db, ref, false); err != nil || (got != "" && got != "g1") {
				t.Errorf("checking device %s: %q, %v", ref, got, err)
			}
		}
		if got, err := resolveUserAssignmentKey(ctx, db, "ann", false); err != nil || got != "" {
			t.Errorf("checking account ann: %q, %v", got, err)
		}
		var written int
		if err := db.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM peers WHERE guid <> '') + (SELECT COUNT(*) FROM users WHERE username = 'ann' AND guid <> '')`).Scan(&written); err != nil || written != 1 {
			t.Errorf("guids after the checks: %d, %v; want only G's", written, err)
		}
		key := func(ref string) string {
			got, err := resolvePeerAssignmentKey(ctx, db, ref, true)
			if err != nil {
				return "error: " + err.Error()
			}
			return got
		}
		if got := key("U"); got != "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee" {
			t.Errorf("device with a uuid: %s", got)
		}
		if got := key("AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEEE"); got != "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee" {
			t.Errorf("by uuid, after the guid was stored: %s", got)
		}
		random := key("N")
		if !uuidV4.MatchString(random) || key("N") != random {
			t.Errorf("device without a uuid: %s, then %s", random, key("N"))
		}
		if got := key("g1"); got != "g1" {
			t.Errorf("by guid: %s", got)
		}
		for ref, want := range map[string]string{"nobody": "error: peer not found", "": "error: empty peer reference"} {
			if got := key(ref); got != want {
				t.Errorf("%q: %s, want %s", ref, got, want)
			}
		}
		user := func(ref string) string {
			got, err := resolveUserAssignmentKey(ctx, db, ref, true)
			if err != nil {
				return "error: " + err.Error()
			}
			return got
		}
		if got := user("22"); got != "guid-bob" {
			t.Errorf("account by id: %s", got)
		}
		ann := user("ann")
		if !uuidV4.MatchString(ann) || user("21") != ann {
			t.Errorf("account without a guid: %s, then by id %s", ann, user("21"))
		}
		if got := user("nobody"); got != "error: user not found" {
			t.Errorf("unknown account: %s", got)
		}
	})
}

// TestAssignmentKeysOfTwoAppsOnOneComputer: NeoDesk Desktop and the
// Companion on one computer are two devices with the computer's uuid
// (neo-stk/neodesk#616). Neither takes the uuid as the key of its
// assignments, so a strategy assigned to one never reaches the other, and
// the uuid alone names neither of them.
func TestAssignmentKeysOfTwoAppsOnOneComputer(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		for _, q := range []string{
			`CREATE TABLE peers (id TEXT PRIMARY KEY, uuid TEXT DEFAULT '', guid TEXT DEFAULT '')`,
			`INSERT INTO peers (id, uuid, guid) VALUES ('D1', 'AAAAAAAA-BBBB-4CCC-8DDD-111111111111', '')`,
			`INSERT INTO peers (id, uuid, guid) VALUES ('D2', 'AAAAAAAA-BBBB-4CCC-8DDD-111111111111', '')`,
			// A device that took its uuid as its key before the other app came
			`INSERT INTO peers (id, uuid, guid) VALUES ('E1', 'AAAAAAAA-BBBB-4CCC-8DDD-222222222222', 'aaaaaaaa-bbbb-4ccc-8ddd-222222222222')`,
			`INSERT INTO peers (id, uuid, guid) VALUES ('E2', 'AAAAAAAA-BBBB-4CCC-8DDD-222222222222', '')`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		key := func(ref string) string {
			got, err := resolvePeerAssignmentKey(ctx, db, ref, true)
			if err != nil {
				return "error: " + err.Error()
			}
			return got
		}
		d1, d2 := key("D1"), key("D2")
		if !uuidV4.MatchString(d1) || !uuidV4.MatchString(d2) || d1 == d2 {
			t.Errorf("two devices of one computer: keys %s and %s, want two random ones", d1, d2)
		}
		if key("D1") != d1 || key("D2") != d2 {
			t.Errorf("the keys changed: %s %s", key("D1"), key("D2"))
		}
		if got := key("AAAAAAAA-BBBB-4CCC-8DDD-111111111111"); got != "error: peer not found" {
			t.Errorf("the shared uuid names a device: %s", got)
		}
		e2 := key("E2")
		if e2 == "aaaaaaaa-bbbb-4ccc-8ddd-222222222222" || !uuidV4.MatchString(e2) {
			t.Errorf("the second app took the first one's key: %s", e2)
		}
		if got := key("aaaaaaaa-bbbb-4ccc-8ddd-222222222222"); got != "aaaaaaaa-bbbb-4ccc-8ddd-222222222222" {
			t.Errorf("the first device's key names %s", got)
		}
		if id, err := peerIDOfReference(ctx, db, "aaaaaaaa-bbbb-4ccc-8ddd-222222222222"); err != nil || id != "E1" {
			t.Errorf("the first device's key: %q, %v; want E1", id, err)
		}
	})
}
