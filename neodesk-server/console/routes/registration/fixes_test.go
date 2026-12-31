package registration_test

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// An approval for a device the API server knows asks first whether the
// approver may see it: an operator with enrollment.approve and a limited
// scope is refused for a device outside it, and the device keeps its
// folder, name and tags; a request for a device nobody knows yet is
// approved as before (BUGS RV6).
func TestApprovalOfAKnownDeviceAsksForTheScope(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI()
		unread := false
		api.Fallback = func(c routetest.Call) routetest.Reply {
			path, _, _ := strings.Cut(c.Target, "?")
			switch {
			case unread && strings.HasPrefix(path, "/api/peers"):
				return routetest.Reply{Status: http.StatusServiceUnavailable, Body: `{"error":"unavailable"}`}
			case path == "/api/peers":
				return routetest.Reply{Status: http.StatusOK, Body: `[{"id":"DEV-HID"}]`}
			case path == "/api/peers/DEV-HID":
				return routetest.Reply{Status: http.StatusOK, Body: `{"id":"DEV-HID"}`}
			case path == "/api/remote-targets":
				return routetest.Reply{Status: http.StatusOK, Body: `[]`}
			}
			return routetest.Reply{Status: http.StatusNotFound, Body: `{"error":"not found"}`}
		}
		w := routetest.New(t, routetest.Options{DB: db, API: api, Roles: routetest.Overrides{"operator": {"enrollment.approve": true}}})
		ctx := context.Background()
		for _, stmt := range []string{
			"INSERT INTO pending_registrations (id, device_id, status) VALUES (1, 'DEV-HID', 'pending'), (2, 'DEV-NEW', 'pending')",
			"INSERT INTO folders (id, name) VALUES (1, 'Lab')",
			"INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('dg-closed', 'Closed', '', '', 'manual', '')",
			"INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 1 FROM device_groups WHERE guid = 'dg-closed'",
			"INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'DEV-HID' FROM device_groups WHERE guid = 'dg-closed'",
		} {
			if _, err := db.Exec(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
		operator := w.As("operator")
		body := `{"folder_id":1,"display_name":"Front desk","tags":"moved"}`
		if got := operator.Do(http.MethodPut, "/api/registrations/1/approve", body); got.Status != http.StatusForbidden {
			t.Errorf("a known device outside the scope: %d %s", got.Status, got.Body)
		}
		unread = true
		if got := operator.Do(http.MethodPut, "/api/registrations/1/approve", body); got.Status != http.StatusInternalServerError {
			t.Errorf("a device that can't be looked up: %d %s", got.Status, got.Body)
		}
		unread = false
		for _, call := range api.Calls() {
			if !strings.HasPrefix(call, "GET ") {
				t.Errorf("the API server was asked to change something: %s", call)
			}
		}
		var status string
		if err := db.QueryRow(ctx, "SELECT status FROM pending_registrations WHERE id = 1").Scan(&status); err != nil || status != "pending" {
			t.Errorf("status %q (%v), want pending", status, err)
		}
		var n int
		if err := db.QueryRow(ctx, "SELECT COUNT(*) FROM device_folder_assignments WHERE device_id = 'DEV-HID'").Scan(&n); err != nil || n != 0 {
			t.Errorf("DEV-HID has %d folder assignments (%v)", n, err)
		}

		if got := operator.Do(http.MethodPut, "/api/registrations/2/approve", body); got.Status != http.StatusOK {
			t.Errorf("a new device: %d %s", got.Status, got.Body)
		}
		if err := db.QueryRow(ctx, "SELECT COUNT(*) FROM device_folder_assignments WHERE device_id = 'DEV-NEW'").Scan(&n); err != nil || n != 1 {
			t.Errorf("DEV-NEW has %d folder assignments (%v)", n, err)
		}
	})
}

// A registration request for a new device counts against the limit of
// device registrations per address (ND_REGISTER_RATE_LIMIT_MAX), on the
// root mount and at /api/nd alike; a request for a device that has its
// registration counts not (BUGS RV8).
func TestRegisterRequestIsLimited(t *testing.T) {
	w := routetest.New(t, routetest.Options{Env: map[string]string{"ND_REGISTER_RATE_LIMIT_MAX": "2", "RATE_LIMIT_MAX": "1000"}})
	for i, c := range []struct {
		path string
		want int
	}{{"/api/nd/register-request", 200}, {"/register-request", 200}, {"/api/nd/register-request", 429}} {
		got := w.SignedOut().Do(http.MethodPost, c.path, `{"device_id":"limited-`+strconv.Itoa(i)+`"}`)
		if got.Status != c.want {
			t.Errorf("request %d at %s: %d %s, want %d", i+1, c.path, got.Status, got.Body, c.want)
		}
	}
	if got := w.SignedOut().Do(http.MethodPost, "/api/nd/register-request", `{"device_id":"limited-0"}`); got.Status != 200 {
		t.Errorf("a device that has its registration: %d %s", got.Status, got.Body)
	}
}

// New registrations are refused while 50 from the same address or 500 in
// all wait for a decision; a device that already has its registration
// still gets it, and decided ones do not count. The list holds at most
// 500 rows a page and counts all of them in total (BUGS RV8).
func TestPendingRegistrationsAreCapped(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"ND_REGISTER_RATE_LIMIT_MAX": "100000", "RATE_LIMIT_MAX": "100000"}})
		ctx := context.Background()
		insert := func(prefix, address, status string, n int) {
			t.Helper()
			var values []string
			var args []any
			for i := 0; i < n; i++ {
				values = append(values, "(?, ?, ?)")
				args = append(args, prefix+strconv.Itoa(i), address, status)
			}
			if _, err := db.Exec(ctx, "INSERT INTO pending_registrations (device_id, ip_address, status) VALUES "+strings.Join(values, ", "), args...); err != nil {
				t.Fatal(err)
			}
		}
		request := func(id string) (int, string) {
			got := w.SignedOut().Do(http.MethodPost, "/api/nd/register-request", `{"device_id":"`+id+`"}`)
			return got.Status, got.Body
		}
		insert("decided-", routetest.ClientIP, "rejected", 60)
		insert("local-", routetest.ClientIP, "pending", 49)
		if status, body := request("local-last"); status != 200 {
			t.Fatalf("the 50th from the address: %d %s", status, body)
		}
		if status, body := request("local-over"); status != 429 || body != `{"success":false,"error":"Too many pending registrations"}` {
			t.Errorf("the 51st from the address: %d %s", status, body)
		}
		if status, body := request("local-3"); status != 200 || !strings.Contains(body, `"status":"pending"`) {
			t.Errorf("a device that has its registration: %d %s", status, body)
		}

		insert("far-", "10.0.0.9", "pending", 450)
		var pending int
		if err := db.QueryRow(ctx, "SELECT COUNT(*) FROM pending_registrations WHERE status = 'pending'").Scan(&pending); err != nil || pending != 500 {
			t.Fatalf("%d pending (%v)", pending, err)
		}
		if _, err := db.Exec(ctx, "UPDATE pending_registrations SET status = 'rejected' WHERE device_id = 'local-0'"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, "UPDATE pending_registrations SET status = 'pending', ip_address = '10.0.0.10' WHERE device_id = 'decided-0'"); err != nil {
			t.Fatal(err)
		}
		if status, body := request("local-new"); status != 429 {
			t.Errorf("a new device with 500 pending in all: %d %s", status, body)
		}

		admin := w.As("admin")
		var page struct {
			Data  []map[string]any `json:"data"`
			Total float64          `json:"total"`
		}
		got := admin.Do(http.MethodGet, "/api/registrations", "")
		if err := json.Unmarshal([]byte(got.Body), &page); err != nil || len(page.Data) != 500 || page.Total != 560 {
			t.Errorf("the list: %d rows of %v (%v)", len(page.Data), page.Total, err)
		}
		got = admin.Do(http.MethodGet, "/api/registrations?status=rejected&limit=2&offset=1", "")
		if err := json.Unmarshal([]byte(got.Body), &page); err != nil || len(page.Data) != 2 || page.Total != 60 {
			t.Errorf("a page of two: %d rows of %v (%v) %s", len(page.Data), page.Total, err, got.Body)
		}
	})
}

// An approval whose folder cannot be assigned is stored and audited, but
// answered as a failure that says what is missing, for a LAN registration
// and for the API server's enrollment queue alike (BUGS RV31).
func TestApprovalSaysWhenTheFolderFailed(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI().On("POST /api/enrollment/approve/DEV-E", http.StatusOK, `{"success":true,"device_id":"DEV-E"}`)
		w := routetest.New(t, routetest.Options{DB: db, API: api})
		ctx := context.Background()
		for _, stmt := range []string{
			"INSERT INTO pending_registrations (id, device_id, status) VALUES (1, 'DEV-F', 'pending')",
			"INSERT INTO folders (id, name) VALUES (1, 'Lab')",
			"DROP TABLE device_folder_assignments",
		} {
			if _, err := db.Exec(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
		admin := w.As("admin")
		const want = `"success":false,"error":"Approved, but the folder could not be assigned"`
		got := admin.Do(http.MethodPut, "/api/registrations/1/approve", `{"folder_id":1}`)
		if got.Status != http.StatusInternalServerError || !strings.Contains(got.Body, want) || !strings.Contains(got.Body, `"status":"approved"`) {
			t.Errorf("LAN approval: %d %s", got.Status, got.Body)
		}
		got = admin.Do(http.MethodPost, "/api/enrollment/approve/DEV-E", `{"folder_id":1}`)
		if got.Status != http.StatusInternalServerError || !strings.Contains(got.Body, want) {
			t.Errorf("enrollment approval: %d %s", got.Status, got.Body)
		}
		var approved int
		for _, row := range w.AuditRows() {
			if strings.HasPrefix(row, "registration_approved|") || strings.HasPrefix(row, "enrollment_approved|") {
				approved++
			}
		}
		if approved != 2 {
			t.Errorf("%d approvals audited, want 2: %q", approved, w.AuditRows())
		}
	})
}

// deviceKey is a device that signs its requests (nd-enrollment-v1).
type deviceKey struct {
	private ed25519.PrivateKey
	public  string
	sent    int
}

func newDeviceKey(t *testing.T) *deviceKey {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &deviceKey{private: private, public: base64.StdEncoding.EncodeToString(public)}
}

// proof are the headers of a status request for the device id.
func (k *deviceKey) proof(id string) []string {
	k.sent++
	at, nonce := time.Now().UTC().Format(time.RFC3339), strconv.Itoa(k.sent)
	payload := strings.Join([]string{"nd-enrollment-v1", "GET", "/api/nd/register-status", id, k.public, at, nonce}, "\n")
	return []string{"X-ND-Enrollment-Timestamp", at, "X-ND-Enrollment-Nonce", nonce,
		"X-ND-Enrollment-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(k.private, []byte(payload)))}
}

// An approved registration gives its device a device token: the first
// status request with a proof of its key after the approval carries it, any
// other leaves it due. It is issued in device_tokens on behalf of no account
// (L146) and kept only as its hash, and the device routes take it; later
// status requests carry "". A ban through the enrollment queue revokes it
// (BUGS RV1).
func TestApprovalGivesTheDeviceADeviceTokenOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		storetest.GoServerMigrate(t, db)
		api := routetest.NewAPI()
		api.Fallback = func(c routetest.Call) routetest.Reply {
			if path, _, _ := strings.Cut(c.Target, "?"); path == "/api/enrollment/reject/900100031" {
				return routetest.Reply{Status: http.StatusOK, Body: `{"success":true}`}
			}
			return routetest.Reply{Status: http.StatusNotFound, Body: `{"error":"not found"}`}
		}
		w := routetest.New(t, routetest.Options{DB: db, API: api})
		ctx := context.Background()
		if _, err := db.Exec(ctx, "INSERT INTO pending_registrations (id, device_id, status) VALUES (1, '900100031', 'pending'), (2, '900100032', 'pending')"); err != nil {
			t.Fatal(err)
		}
		admin := w.As("admin")
		got := admin.Do(http.MethodPut, "/api/registrations/1/approve", `{}`)
		var approved struct {
			Data struct {
				AccessToken *string `json:"access_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(got.Body), &approved); err != nil || got.Status != http.StatusOK || approved.Data.AccessToken == nil || *approved.Data.AccessToken != "" {
			t.Fatalf("approval: %d %s", got.Status, got.Body)
		}

		key, other := newDeviceKey(t), newDeviceKey(t)
		if _, err := db.Exec(ctx, "UPDATE pending_registrations SET public_key = ? WHERE id = 1", key.public); err != nil {
			t.Fatal(err)
		}
		device := w.SignedOut()
		status := func(headers ...string) string {
			t.Helper()
			got := device.Do(http.MethodGet, "/api/nd/register-status?device_id=900100031", "", headers...)
			var answer struct {
				Status string `json:"status"`
				Config struct {
					AccessToken string `json:"access_token"`
				} `json:"config"`
			}
			if err := json.Unmarshal([]byte(got.Body), &answer); err != nil || got.Status != http.StatusOK || answer.Status != "approved" {
				t.Fatalf("status: %d %s", got.Status, got.Body)
			}
			return answer.Config.AccessToken
		}
		for name, headers := range map[string][]string{"no proof": nil, "another key": other.proof("900100031"), "a proof for another device": key.proof("900100032")} {
			if token := status(headers...); token != "" {
				t.Errorf("a status with %s carries %q", name, token)
			}
		}
		if got := device.Do(http.MethodGet, "/api/nd/register-status?device_id=900100031", ""); !strings.Contains(got.Body, "identity proof is required") {
			t.Errorf("a status without a proof: %s, want it to say so", got.Body)
		}
		token := status(key.proof("900100031")...)
		if len(token) != 64 {
			t.Fatalf("the first status with a proof carries %q, want a token", token)
		}
		if again := status(key.proof("900100031")...); again != "" {
			t.Errorf("the second status carries %q", again)
		}
		hash := store.HashAccessToken(token)
		var peer, tokenStatus, createdBy, stored string
		if err := db.QueryRow(ctx, "SELECT peer_id, status, created_by FROM device_tokens WHERE token_hash = ?", hash).Scan(&peer, &tokenStatus, &createdBy); err != nil {
			t.Fatal(err)
		}
		if peer != "900100031" || tokenStatus != "active" || createdBy != "system" {
			t.Errorf("token row: device %q, status %q, created_by %q", peer, tokenStatus, createdBy)
		}
		if err := db.QueryRow(ctx, "SELECT access_token FROM pending_registrations WHERE id = 1").Scan(&stored); err != nil || stored != store.StoredAccessToken(hash) {
			t.Errorf("the registration keeps %q (%v), want the hash", stored, err)
		}
		var plain int
		if err := db.QueryRow(ctx, "SELECT (SELECT COUNT(*) FROM access_tokens WHERE token = ?) + (SELECT COUNT(*) FROM pending_registrations WHERE access_token = ?)", token, token).Scan(&plain); err != nil || plain != 0 {
			t.Errorf("%d rows keep the token itself (%v)", plain, err)
		}

		bearer := []string{"Authorization", "Bearer " + token}
		heartbeat := func() routetest.Answer {
			return device.Do(http.MethodPost, "/api/nd/heartbeat", `{"device_id":"900100031"}`, bearer...)
		}
		if got := heartbeat(); got.Status == http.StatusUnauthorized || got.Status == http.StatusForbidden {
			t.Errorf("heartbeat with the delivered token: %d %s", got.Status, got.Body)
		}
		if got := device.Do(http.MethodPost, "/api/nd/heartbeat", `{"device_id":"900100032"}`, bearer...); got.Status != http.StatusForbidden && got.Status != http.StatusUnauthorized {
			t.Errorf("heartbeat for another device with the token: %d %s", got.Status, got.Body)
		}
		if got := admin.Do(http.MethodPost, "/api/enrollment/reject/900100031", `{"ban":true}`); got.Status != http.StatusOK {
			t.Fatalf("ban: %d %s", got.Status, got.Body)
		}
		if got := heartbeat(); got.Status != http.StatusUnauthorized {
			t.Errorf("heartbeat after the ban: %d %s", got.Status, got.Body)
		}
	})
}

// The device token of an approved registration is held by no account:
// deleting the account that approved the device leaves the token working
// (BUGS L146, DECISIONS A171).
func TestDeletingTheApproverEndsNoDeviceToken(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		w := routetest.New(t, routetest.Options{DB: db})
		ctx := context.Background()
		key := newDeviceKey(t)
		if _, err := db.Exec(ctx, "INSERT INTO pending_registrations (id, device_id, status, public_key) VALUES (1, '900100041', 'pending', ?)", key.public); err != nil {
			t.Fatal(err)
		}
		if got := w.As("admin").Do(http.MethodPut, "/api/registrations/1/approve", `{}`); got.Status != http.StatusOK {
			t.Fatalf("approval: %d %s", got.Status, got.Body)
		}
		device := w.SignedOut()
		got := device.Do(http.MethodGet, "/api/nd/register-status?device_id=900100041", "", key.proof("900100041")...)
		var answer struct {
			Config struct {
				AccessToken string `json:"access_token"`
			} `json:"config"`
		}
		if err := json.Unmarshal([]byte(got.Body), &answer); err != nil || len(answer.Config.AccessToken) != 64 {
			t.Fatalf("status: %d %s", got.Status, got.Body)
		}
		bearer := []string{"Authorization", "Bearer " + answer.Config.AccessToken}
		heartbeat := func() routetest.Answer {
			return device.Do(http.MethodPost, "/api/nd/heartbeat", `{"device_id":"900100041"}`, bearer...)
		}
		if got := heartbeat(); got.Status == http.StatusUnauthorized || got.Status == http.StatusForbidden {
			t.Fatalf("heartbeat with the delivered token: %d %s", got.Status, got.Body)
		}
		if _, err := db.Exec(ctx, "DELETE FROM users WHERE id = ?", routetest.RoleIDs["admin"]); err != nil {
			t.Fatal(err)
		}
		if got := heartbeat(); got.Status == http.StatusUnauthorized || got.Status == http.StatusForbidden {
			t.Errorf("heartbeat after the approver's account was deleted: %d %s, want the token to work", got.Status, got.Body)
		}
	})
}

// An approval puts the device only into a folder that is there and open
// to the approver, as an invite and a move do: a folder closed to a
// limited approver is refused with 403 and an unknown folder with 404,
// before anything is approved.
func TestApprovalKeepsToTheApproversFolders(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI().On("POST /api/enrollment/approve/DEV-E", http.StatusOK, `{"success":true,"device_id":"DEV-E"}`)
		w := routetest.New(t, routetest.Options{DB: db, API: api, Roles: routetest.Overrides{"operator": {"enrollment.approve": true}}})
		ctx := context.Background()
		for _, stmt := range []string{
			"INSERT INTO pending_registrations (id, device_id, status) VALUES (1, 'DEV-F', 'pending'), (2, 'DEV-G', 'pending')",
			"INSERT INTO folders (id, name) VALUES (1, 'Closed'), (2, 'Open')",
			// Folder 1 is open to the admin (user 1) alone
			"INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('folder_1', 'Closed', 'NeoDesk folder access scope', '', 'manual', '')",
			"INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 1 FROM device_groups WHERE guid = 'folder_1'",
		} {
			if _, err := db.Exec(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
		operator := w.As("operator")
		for _, tc := range []struct {
			method, path, body string
			status             int
		}{
			{http.MethodPut, "/api/registrations/1/approve", `{"folder_id":1}`, http.StatusForbidden},
			{http.MethodPut, "/api/registrations/1/approve", `{"folder_id":99}`, http.StatusNotFound},
			{http.MethodPost, "/api/enrollment/approve/DEV-E", `{"folder_id":1}`, http.StatusForbidden},
			{http.MethodPost, "/api/enrollment/approve/DEV-E", `{"folder_id":"99"}`, http.StatusNotFound},
		} {
			if got := operator.Do(tc.method, tc.path, tc.body); got.Status != tc.status {
				t.Errorf("%s %s %s: %d %s, want %d", tc.method, tc.path, tc.body, got.Status, got.Body, tc.status)
			}
		}
		for _, call := range api.Calls() {
			if strings.HasPrefix(call, "POST ") {
				t.Errorf("the API server was asked to approve: %s", call)
			}
		}
		var status string
		if err := db.QueryRow(ctx, "SELECT status FROM pending_registrations WHERE id = 1").Scan(&status); err != nil || status != "pending" {
			t.Errorf("the refused registration: %q %v", status, err)
		}
		// A device that is in the closed folder already stays there
		if _, err := db.Exec(ctx, "INSERT INTO device_folder_assignments (device_id, folder_id) VALUES ('DEV-E', 1)"); err != nil {
			t.Fatal(err)
		}
		if got := operator.Do(http.MethodPost, "/api/enrollment/approve/DEV-E", `{"folder_id":2}`); got.Status != http.StatusForbidden {
			t.Errorf("approval that takes the device out of the closed folder: %d %s", got.Status, got.Body)
		}
		// So does one in a closed tag group, by its tags
		api.On("GET /api/peers/DEV-F", http.StatusOK, `{"id":"DEV-F","tags":["boss"]}`).On("GET /api/peers/DEV-H", http.StatusOK, `{"id":"DEV-H","tags":["boss"]}`)
		for _, stmt := range []string{
			"INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-boss', 'Boss', '', '', 'tag', 'boss')",
			"INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 1 FROM device_groups WHERE guid = 'g-boss'",
			"INSERT INTO user_peer_grants (user_id, peer_id) SELECT id, 'DEV-F' FROM users WHERE username = 'e2e_operator'",
			"INSERT INTO user_peer_grants (user_id, peer_id) SELECT id, 'DEV-H' FROM users WHERE username = 'e2e_operator'",
		} {
			if _, err := db.Exec(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
		for _, rt := range []struct{ method, path, body string }{
			{http.MethodPut, "/api/registrations/1/approve", `{"tags":"x","confirm_existing_device":true}`},
			{http.MethodPost, "/api/enrollment/approve/DEV-H", `{"tags":["x"]}`},
		} {
			if got := operator.Do(rt.method, rt.path, rt.body); got.Status != http.StatusForbidden {
				t.Errorf("%s with other tags: %d %s", rt.path, got.Status, got.Body)
			}
		}
		if _, err := db.Exec(ctx, "DELETE FROM user_peer_grants"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, "DELETE FROM device_groups WHERE guid = 'g-boss'"); err != nil {
			t.Fatal(err)
		}
		api.On("GET /api/peers/DEV-F", http.StatusNotFound, `{"error":"not found"}`)
		// The folder open to the operator, and the closed one for the admin
		if got := operator.Do(http.MethodPut, "/api/registrations/1/approve", `{"folder_id":2}`); got.Status != http.StatusOK {
			t.Errorf("approval into the open folder: %d %s", got.Status, got.Body)
		}
		if got := w.As("admin").Do(http.MethodPut, "/api/registrations/2/approve", `{"folder_id":1}`); got.Status != http.StatusOK {
			t.Errorf("the admin's approval into folder 1: %d %s", got.Status, got.Body)
		}
	})
}

// An approval with tags reads the device the server has for the computer
// first, and answers 500 when it can't.
func TestApprovalWithTagsReadsTheDevice(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		reads := 0
		api := routetest.NewAPI().On("POST /api/enrollment/approve/DEV-R", http.StatusOK, `{"success":true,"device_id":"DEV-R"}`)
		api.Fallback = func(c routetest.Call) routetest.Reply {
			if c.Method == http.MethodGet && c.Target == "/api/peers/DEV-R" {
				if reads++; reads == 1 {
					return routetest.Reply{Status: http.StatusOK, Body: `{"id":"DEV-R","tags":["a"]}`}
				}
			}
			return routetest.Reply{Status: http.StatusInternalServerError, Body: `{"error":"unavailable"}`}
		}
		w := routetest.New(t, routetest.Options{DB: db, API: api, Roles: routetest.Overrides{"operator": {"enrollment.approve": true}}})
		got := w.As("operator").Do(http.MethodPost, "/api/enrollment/approve/DEV-R", `{"tags":["x"]}`)
		if got.Status != http.StatusInternalServerError || strings.Contains(strings.Join(api.Calls(), "\n"), "POST /api/enrollment/approve/DEV-R") {
			t.Errorf("approval without a readable device: %d %s, want 500 and no approval", got.Status, got.Body)
		}
	})
}

// The command line sends the tags of an approval as a list
// (neodesk enrollment approve --tags a,b) up to version 3.7: the
// enrollment approval passes it on as the text of tags the API server
// takes (#603).
func TestApprovalTakesTagsAsAList(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		api := routetest.NewAPI().On("POST /api/enrollment/approve/DEV-E", http.StatusOK, `{"success":true,"device_id":"DEV-E"}`)
		w := routetest.New(t, routetest.Options{DB: db, API: api})
		admin := w.As("admin")
		got := admin.Do(http.MethodPost, "/api/enrollment/approve/DEV-E", `{"tags":["seed","lab"]}`)
		if got.Status != http.StatusOK || !strings.Contains(got.Body, `"success":true`) {
			t.Fatalf("enrollment approval: %d %s", got.Status, got.Body)
		}
		var sent string
		for _, c := range api.Calls() {
			if strings.HasPrefix(c, "POST /api/enrollment/approve/DEV-E ") {
				sent = c
			}
		}
		if !strings.Contains(sent, `"tags":"seed,lab"`) {
			t.Errorf("the API server got %q, want the tags as \"seed,lab\"", sent)
		}
	})
}
