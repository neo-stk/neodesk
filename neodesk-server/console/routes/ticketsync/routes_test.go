package ticketsync_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
)

const base = "/api/integrations/ticket-sync"

func data(t *testing.T, res routetest.Answer, into any) {
	t.Helper()
	if res.Status != http.StatusOK {
		t.Fatalf("status %d: %s", res.Status, res.Body)
	}
	var out struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil || !out.Success {
		t.Fatalf("answer %s (%v)", res.Body, err)
	}
	if into != nil {
		if err := json.Unmarshal(out.Data, into); err != nil {
			t.Fatalf("data %s: %v", out.Data, err)
		}
	}
}

func sign256(secret string, raw []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestTicketSyncRoutesPermissionsSecretsAndBinding(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		for _, role := range []string{"viewer", "operator"} {
			if res := w.As(role).Do("GET", base+"/connections", ""); res.Status != http.StatusForbidden {
				t.Errorf("%s GET connections: %d", role, res.Status)
			}
			if res := w.As(role).Do("POST", base+"/connections", `{"kind":"zammad"}`); res.Status != http.StatusForbidden {
				t.Errorf("%s POST connections: %d", role, res.Status)
			}
		}
		if res := w.SignedOut().Do("GET", base+"/connections", ""); res.Status != http.StatusUnauthorized && res.Status != http.StatusForbidden {
			t.Errorf("signed-out GET connections: %d", res.Status)
		}

		a := w.As("admin")
		const token = "zmd-secret-api-token-12345"

		// SSRF guard: refuse loopback, link-local, metadata, localhost; allow LAN.
		for _, badURL := range []string{
			"http://127.0.0.1:8080",
			"http://localhost:8080",
			"http://169.254.169.254/latest/meta-data",
		} {
			res := a.Do("POST", base+"/connections", `{"kind":"zammad","name":"Bad","url":"`+badURL+`","secrets":{"api_token":"`+token+`"}}`)
			if res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"invalid_url"`) {
				t.Errorf("expected SSRF refusal for %s, got %d %s", badURL, res.Status, res.Body)
			}
		}

		// Neither a query nor a fragment belongs to the address.
		for _, more := range []string{"/desk?x=", "/desk?", "/desk#part"} {
			res := a.Do("POST", base+"/connections", `{"kind":"zammad","name":"More","url":"https://192.168.10.20`+more+`","secrets":{"api_token":"`+token+`"}}`)
			if res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"invalid_url"`) {
				t.Errorf("address with %s: %d %s", more, res.Status, res.Body)
			}
		}

		var made ticketsync.View
		data(t, a.Do("POST", base+"/connections", `{"kind":"zammad","name":"Zammad LAN","url":"https://192.168.10.20","settings":{"group":"Support"},"secrets":{"api_token":"`+token+`"}}`), &made)
		if !strings.HasPrefix(made.ID, "tsy_") || made.Secrets["api_token"] != integrations.Mask || made.WebhookSecret == "" {
			t.Fatalf("unexpected created view: %+v", made)
		}
		firstSecret := made.WebhookSecret

		// Reading back never returns webhook_secret and masks api_token.
		var got ticketsync.View
		data(t, a.Do("GET", base+"/connections/"+made.ID, ""), &got)
		if got.WebhookSecret != "" || got.Secrets["api_token"] != integrations.Mask {
			t.Fatalf("read back leaked or dropped mask: %+v", got)
		}

		// Stored-secret server binding: changing origin or disabling tls_verify refuses masked/omitted api_token.
		for _, body := range []string{
			`{"url":"https://192.168.10.21"}`,
			`{"url":"http://192.168.10.20","secrets":{"api_token":"********"}}`,
			`{"settings":{"tls_verify":false}}`,
			`{"settings":{"tls_verify":false},"secrets":{"api_token":"********"}}`,
		} {
			res := a.Do("PATCH", base+"/connections/"+made.ID, body)
			if res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"invalid_secrets.api_token"`) {
				t.Errorf("expected binding refusal for %s, got %d %s", body, res.Status, res.Body)
			}
		}
		// Certificate checking is on or off, and the audit log says which.
		if res := a.Do("PATCH", base+"/connections/"+made.ID, `{"settings":{"tls_verify":"false"}}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"invalid_settings.tls_verify"`) {
			t.Errorf("tls_verify as text: %d %s", res.Status, res.Body)
		}
		for _, verify := range []string{"false", "true"} {
			data(t, a.Do("PATCH", base+"/connections/"+made.ID, `{"settings":{"tls_verify":`+verify+`},"secrets":{"api_token":"`+token+`"}}`), nil)
		}
		if rows := strings.Join(w.AuditRows(), "\n"); !strings.Contains(rows, ", certificate verification off") || !strings.Contains(rows, ", certificate verification on") {
			t.Errorf("audit log:\n%s", rows)
		}
		// Sending mask with unchanged origin succeeds.
		data(t, a.Do("PATCH", base+"/connections/"+made.ID, `{"name":"Zammad HQ","secrets":{"api_token":"********"}}`), &got)
		if got.Name != "Zammad HQ" {
			t.Fatalf("name not updated: %+v", got)
		}
		// Rotating webhook secret returns a fresh value once.
		var rotated struct {
			WebhookSecret string `json:"webhook_secret"`
		}
		data(t, a.Do("POST", base+"/connections/"+made.ID+"/webhook-secret", "{}"), &rotated)
		if rotated.WebhookSecret == "" || rotated.WebhookSecret == firstSecret {
			t.Fatalf("rotated secret bad: %q", rotated.WebhookSecret)
		}

		// Plaintext secret never stored in DB.
		var sealed string
		if err := db.QueryRow(t.Context(), `SELECT secrets_sealed FROM ticketsync_connections WHERE id = ?`, made.ID).Scan(&sealed); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(sealed, token) || strings.Contains(sealed, rotated.WebhookSecret) {
			t.Error("plaintext secret found in ticketsync_connections.secrets_sealed")
		}

		// Public webhook route: unknown ID -> 401; bad/missing sig -> 401.
		raw := []byte("{\"ticket\":{\"id\":1}}\n")
		if res := w.SignedOut().Do("POST", base+"/webhook/tsy_unknown", string(raw)); res.Status != http.StatusUnauthorized {
			t.Errorf("unknown webhook id: want 401, got %d %s", res.Status, res.Body)
		}
		if res := w.SignedOut().Do("POST", base+"/webhook/"+made.ID, string(raw)); res.Status != http.StatusUnauthorized {
			t.Errorf("missing sig: want 401, got %d %s", res.Status, res.Body)
		}
		req, _ := http.NewRequest(http.MethodPost, "http://"+w.Addr()+base+"/webhook/"+made.ID, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("bad sig: want 401, got %d", resp.StatusCode)
		}

		// Valid HMAC signature over raw bytes including trailing newline passes without session/CSRF.
		req, _ = http.NewRequest(http.MethodPost, "http://"+w.Addr()+base+"/webhook/"+made.ID, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hub-Signature-256", sign256(rotated.WebhookSecret, raw))
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("valid signed webhook with trailing newline: want 200, got %d", resp.StatusCode)
		}

		// Disable and delete.
		data(t, a.Do("PATCH", base+"/connections/"+made.ID, `{"enabled":false}`), &got)
		data(t, a.Do("DELETE", base+"/connections/"+made.ID, ""), nil)
		if res := a.Do("GET", base+"/connections/"+made.ID, ""); res.Status != http.StatusNotFound {
			t.Errorf("deleted connection: %d", res.Status)
		}

		// Audit entries exist and contain no secrets.
		rows := strings.Join(w.AuditRows(), "\n")
		for _, act := range []string{"ticket_sync_created|", "ticket_sync_changed|", "ticket_sync_secret_rotated|", "ticket_sync_disabled|", "ticket_sync_deleted|"} {
			if !strings.Contains(rows, act) {
				t.Errorf("missing audit %s in:\n%s", act, rows)
			}
		}
		for _, sec := range []string{token, firstSecret, rotated.WebhookSecret} {
			if strings.Contains(rows, sec) {
				t.Errorf("secret leaked in audit log:\n%s", rows)
			}
		}
	})
}

func TestTicketExternalLinksAndCleanup(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db})
		a := w.As("admin")
		// Allow loopback only if needed — here we use mock httptest for sync-ticket,
		// and check external_links directly on GET /api/tickets/{id}.
		zSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/tickets" {
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 55, "number": "90055", "title": "Need mouse", "article_ids": []int64{701}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		}))
		defer zSrv.Close()
		w.Server.Deps().Integrations.Guard().AllowLoopback = true

		// Create a ticket and verify external_links is omitted when unlinked.
		res := a.Do("POST", "/api/tickets", `{"title":"Need mouse","description":"Broken wheel","priority":"low","category":"hardware"}`)
		if res.Status != http.StatusOK && res.Status != http.StatusCreated {
			t.Fatalf("create ticket: %d %s", res.Status, res.Body)
		}
		var created struct {
			Ticket struct {
				ID int64 `json:"id"`
			} `json:"ticket"`
		}
		if err := json.Unmarshal([]byte(res.Body), &created); err != nil || created.Ticket.ID == 0 {
			t.Fatalf("parse created ticket: %s (%v)", res.Body, err)
		}
		tid := strconv.FormatInt(created.Ticket.ID, 10)
		detail := a.Do("GET", "/api/tickets/"+tid, "")
		if detail.Status != http.StatusOK {
			t.Fatalf("get ticket: %d %s", detail.Status, detail.Body)
		}
		if strings.Contains(detail.Body, "external_links") {
			t.Fatalf("unlinked ticket should omit external_links: %s", detail.Body)
		}

		// Create connection, sync ticket, confirm external_links appears.
		var conn ticketsync.View
		data(t, a.Do("POST", base+"/connections", `{"kind":"zammad","name":"Zammad","url":"`+zSrv.URL+`","secrets":{"api_token":"tok"}}`), &conn)
		var ext ticketsync.ExternalLink
		data(t, a.Do("POST", base+"/connections/"+conn.ID+"/sync-ticket/"+tid, "{}"), &ext)
		if ext.RemoteID != "55" || ext.RemoteNumber != "90055" {
			t.Fatalf("sync-ticket response: %+v", ext)
		}
		detail = a.Do("GET", "/api/tickets/"+tid, "")
		if !strings.Contains(detail.Body, `"external_links"`) || !strings.Contains(detail.Body, `"90055"`) {
			t.Fatalf("linked ticket missing external_links: %s", detail.Body)
		}

		// Deleting the NeoDesk ticket removes sync link rows.
		if del := a.Do("DELETE", "/api/tickets/"+tid, ""); del.Status != http.StatusOK {
			t.Fatalf("delete ticket: %d %s", del.Status, del.Body)
		}
		var count int
		if err := db.QueryRow(t.Context(), `SELECT COUNT(*) FROM ticketsync_links WHERE ticket_id = ?`, created.Ticket.ID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("expected 0 remaining links after delete, got %d (%v)", count, err)
		}
	})
}

// Sending one ticket is for accounts that may read it, takes tickets of
// the connection's scope only and is in the audit log.
func TestSendingOneTicketFollowsReadersAndScope(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db, Roles: routetest.Overrides{"viewer": {"server.config": true}}})
		a := w.As("admin")
		created := 0
		zSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/tickets" {
				created++
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 55, "number": "90055", "title": "Need mouse", "article_ids": []int64{701}})
		}))
		defer zSrv.Close()
		w.Server.Deps().Integrations.Guard().AllowLoopback = true
		if _, err := db.Exec(t.Context(), `INSERT INTO device_groups (guid, name) VALUES ('g-1', 'Fernhill')`); err != nil {
			t.Fatal(err)
		}
		if res := a.Do("POST", "/api/tickets", `{"title":"Need mouse"}`); res.Status != http.StatusCreated {
			t.Fatalf("create ticket: %d %s", res.Status, res.Body)
		}
		connect := func(scope string) string {
			var conn ticketsync.View
			data(t, a.Do("POST", base+"/connections", `{"kind":"zammad","name":"Zammad","url":"`+zSrv.URL+`","secrets":{"api_token":"tok"}`+scope+`}`), &conn)
			return base + "/connections/" + conn.ID + "/sync-ticket/"
		}
		all, group := connect(""), connect(`,"scope_type":"device_group","scope_id":"1"`)

		if res := w.As("viewer").Do("POST", all+"1", "{}"); res.Status != http.StatusNotFound {
			t.Errorf("an account that may not read the ticket: %d %s", res.Status, res.Body)
		}
		if res := a.Do("POST", all+"99", "{}"); res.Status != http.StatusNotFound {
			t.Errorf("no such ticket: %d %s", res.Status, res.Body)
		}
		if res := a.Do("POST", group+"1", "{}"); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"invalid_ticket"`) {
			t.Errorf("a ticket outside the scope: %d %s", res.Status, res.Body)
		}
		if created != 0 {
			t.Fatalf("%d tickets sent", created)
		}
		data(t, a.Do("POST", all+"1", "{}"), nil)
		if created != 1 {
			t.Errorf("%d tickets sent", created)
		}
		found := false
		for _, row := range w.AuditRows() {
			found = found || strings.Contains(row, "ticket_sync_run|") && strings.HasSuffix(strings.Split(row, "|")[1], ": ticket #1")
		}
		if !found {
			t.Errorf("audit log %q", w.AuditRows())
		}
	})
}
