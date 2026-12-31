package onboard_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// keyHash is what an approval names a key by.
func keyHash(key string) string {
	raw, _ := base64.StdEncoding.DecodeString(key)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// TestAnAdminApprovesTheNewKeyOfAResetComputer: a reset computer that
// brings a new key to an invite is told what to do, its device page shows
// the new key, and once an administrator approves it the same invite lets
// the computer back in (L334).
func TestAnAdminApprovesTheNewKeyOfAResetComputer(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		admin := w.browser("admin")
		key := func() string {
			pub, _, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			return base64.StdEncoding.EncodeToString(pub)
		}
		join := func(code, publicKey string, proof ...string) answer {
			return w.app().do(http.MethodPost, "/api/onboard/join",
				`{"code":"`+code+`","device_id":"289485454","uuid":"machine-1","hostname":"ndlab-win11","platform":"windows","public_key":"`+publicKey+`"}`, proof...)
		}
		invite := func() string {
			return str(admin.do(http.MethodPost, "/api/onboard/invites", `{"name":"Lab","lifetime_hours":24,"uses":1}`).json(t), "code")
		}
		if res := join(invite(), key()); res.status != http.StatusOK {
			t.Fatalf("first join: %d %s", res.status, res.body)
		}

		code, newLab := invite(), newLabKey(t)
		newKey := newLab.b64
		res := join(code, newKey)
		if res.status != http.StatusForbidden || !strings.Contains(res.body, "Ask your administrator to approve the new key or to delete the device") {
			t.Fatalf("rejoin with a new key: %d %s", res.status, res.body)
		}
		page := admin.do(http.MethodGet, "/api/devices/289485454", "")
		if page.status != http.StatusOK || !strings.Contains(page.body, `"key_request":{`) || !strings.Contains(page.body, keyHash(newKey)) || !strings.Contains(page.body, `"hostname":"ndlab-win11"`) {
			t.Fatalf("device page: %d %s", page.status, page.body)
		}
		if res := w.browser("operator").do(http.MethodPost, "/api/onboard/devices/289485454/approve-key", `{}`); res.status != http.StatusForbidden {
			t.Errorf("an operator approved the key: %d %s", res.status, res.body)
		}
		for body, want := range map[string]int{`{}`: http.StatusBadRequest, `{"key":"` + strings.Repeat("0", 64) + `"}`: http.StatusConflict} {
			if res := admin.do(http.MethodPost, "/api/onboard/devices/289485454/approve-key", body); res.status != want {
				t.Errorf("approve with %s: %d %s, want %d", body, res.status, res.body, want)
			}
		}
		approval := `{"key":"` + keyHash(newKey) + `"}`
		if res := admin.do(http.MethodPost, "/api/onboard/devices/289485454/approve-key", approval); res.status != http.StatusOK {
			t.Fatalf("approve: %d %s", res.status, res.body)
		}
		if res := admin.do(http.MethodPost, "/api/onboard/devices/289485454/approve-key", approval); res.status != http.StatusNotFound {
			t.Errorf("approving twice: %d %s", res.status, res.body)
		}
		// A known ID: the computer proves the new key with its join
		if res := join(code, newKey, proofHeaders(t, newLab, "289485454")...); res.status != http.StatusOK {
			t.Fatalf("rejoin after the approval: %d %s", res.status, res.body)
		}
	})
}

// TestANewKeyIsApprovedOnlyWhereTheAccountSeesTheDevice: the right to admit
// computers covers the devices of the account.
func TestANewKeyIsApprovedOnlyWhereTheAccountSeesTheDevice(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := newWorld(t, sdb)
		if err := w.gdb.SetRolePermission("operator", "enrollment.approve", true); err != nil {
			t.Fatal(err)
		}
		admin, operator := w.browser("admin"), w.browser("operator")
		approval := map[string]string{}
		for _, id := range []string{"289485455", "289485456"} {
			for i, want := range []int{http.StatusOK, http.StatusForbidden} {
				code := str(admin.do(http.MethodPost, "/api/onboard/invites", `{"name":"Lab","lifetime_hours":24,"uses":1}`).json(t), "code")
				key := newLabKey(t).b64
				approval[id] = `{"key":"` + keyHash(key) + `"}`
				if res := w.app().do(http.MethodPost, "/api/onboard/join",
					`{"code":"`+code+`","device_id":"`+id+`","uuid":"machine-`+id+`","hostname":"lab","platform":"windows","public_key":"`+key+`"}`); res.status != want {
					t.Fatalf("join %d of %s: %d %s", i, id, res.status, res.body)
				}
			}
		}
		// A group with an access list closes the second one to everyone but
		// the admin
		for _, q := range []string{
			`INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-closed', 'Closed', '', '', 'manual', '')`,
			`INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 1 FROM device_groups WHERE guid = 'g-closed'`,
			`INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, '289485456' FROM device_groups WHERE guid = 'g-closed'`,
		} {
			if _, err := sdb.Exec(context.Background(), q); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range []struct {
			b    *browser
			id   string
			want int
		}{{operator, "289485455", http.StatusOK}, {operator, "289485456", http.StatusForbidden}, {admin, "289485456", http.StatusOK}} {
			if res := c.b.do(http.MethodPost, "/api/onboard/devices/"+c.id+"/approve-key", approval[c.id]); res.status != c.want {
				t.Errorf("approve the key of %s: %d %s, want %d", c.id, res.status, res.body, c.want)
			}
		}
	})
}
