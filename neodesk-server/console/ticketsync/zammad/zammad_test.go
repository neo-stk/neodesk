package zammad

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
)

func signSHA256(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func signSHA1(secret string, body []byte) string {
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write(body)
	return "sha1=" + hex.EncodeToString(mac.Sum(nil))
}

func testConn(baseURL string) *ticketsync.Connection {
	c := &Connector{}
	s := c.DefaultSettings()
	s["group"] = "Support"
	s["default_customer"] = "fallback@example.com"
	s["link_field"] = "neodesk_url"
	return &ticketsync.Connection{
		ID:       "tsy_test",
		Kind:     Kind,
		Name:     "Zammad Test",
		URL:      baseURL,
		Settings: s,
		Mapping:  c.DefaultMapping(),
		Enabled:  true,
	}
}

func TestCreateUpdateCommentAndAttachments(t *testing.T) {
	var mu sync.Mutex
	var gotAuth []string
	var createdTicket map[string]any
	var updatedTicket map[string]any
	var addedArticles []map[string]any
	var tagAdded map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/users/search":
			if strings.Contains(r.URL.RawQuery, "alice") {
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"id": 12, "login": "alice", "email": "alice@example.com", "active": true},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{})

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tickets":
			_ = json.NewDecoder(r.Body).Decode(&createdTicket)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          101,
				"number":      "41001",
				"title":       createdTicket["title"],
				"group_id":    1,
				"state_id":    2,
				"priority_id": 2,
				"owner_id":    12,
				"article_ids": []int64{501},
				"updated_at":  "2026-12-28T10:00:00.000Z",
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ticket_articles/by_ticket/101":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":        501,
					"ticket_id": 101,
					"body":      "initial",
					"attachments": []map[string]any{
						{"id": 901, "filename": "diag.txt", "size": 5, "preferences": map[string]any{"Content-Type": "text/plain"}},
					},
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tags/add":
			_ = json.NewDecoder(r.Body).Decode(&tagAdded)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})

		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/tickets/101":
			_ = json.NewDecoder(r.Body).Decode(&updatedTicket)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":         101,
				"number":     "41001",
				"title":      "Printer fixed",
				"updated_at": "2026-12-28T10:05:00.000Z",
			})

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ticket_articles":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			addedArticles = append(addedArticles, body)
			id := 502 + len(addedArticles)
			resp := map[string]any{"id": id, "ticket_id": 101}
			if _, hasAtt := body["attachments"]; hasAtt {
				resp["attachments"] = []map[string]any{
					{"id": 910 + len(addedArticles), "filename": "log.txt"},
				}
			}
			_ = json.NewEncoder(w).Encode(resp)

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ticket_attachment/101/503/911":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("hello"))

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ticket_attachment/101/503/999":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(bytes.Repeat([]byte("a"), ticketsync.MaxAttachmentSize+10))

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	conn := &Connector{}
	cc := ticketsync.ClientContext{
		Connection: testConn(srv.URL),
		Secrets:    map[string]string{"api_token": "tok-secret"},
		HTTP:       srv.Client(),
	}

	rt, err := conn.CreateTicket(context.Background(), cc, ticketsync.CreateTicketRequest{
		LocalID:       42,
		LocalURL:      "https://nd.example.com/tickets?id=42",
		Title:         "Printer broken",
		Description:   "Tray 2 jammed",
		Status:        "open",
		Priority:      "3 high",
		Category:      "hardware",
		DeviceID:      "900100001",
		DeviceName:    "Reception PC",
		Reporter:      "Erika Muster",
		AssigneeEmail: "alice@example.com",
		Attachments: []ticketsync.AttachmentData{
			{LocalID: 7, Name: "diag.txt", Type: "text/plain", Data: []byte("hello")},
		},
	})
	if err != nil {
		t.Fatalf("CreateTicket: %v", err)
	}
	if rt.RemoteID != "101" || rt.RemoteNumber != "41001" || rt.InitialRemoteCommentID != "501" {
		t.Fatalf("unexpected remote ticket: %+v", rt)
	}
	if len(rt.Attachments) != 1 || rt.Attachments[0].LocalID != 7 || rt.Attachments[0].RemoteID != "901" {
		t.Fatalf("attachment refs mismatch: %+v", rt.Attachments)
	}
	if rt.RemoteURL != srv.URL+"/#ticket/zoom/101" {
		t.Fatalf("remote url: %q", rt.RemoteURL)
	}
	for _, h := range gotAuth {
		if h != "Token token=tok-secret" {
			t.Fatalf("bad Authorization header: %q", h)
		}
	}
	art := createdTicket["article"].(map[string]any)
	bodyText := art["body"].(string)
	for _, want := range []string{"Tray 2 jammed", "NeoDesk ticket #42: https://nd.example.com/tickets?id=42", "Device: Reception PC (900100001)", "Reporter: Erika Muster"} {
		if !strings.Contains(bodyText, want) {
			t.Errorf("initial body missing %q:\n%s", want, bodyText)
		}
	}
	if createdTicket["customer_id"] != "guess:fallback@example.com" {
		t.Errorf("customer_id = %v", createdTicket["customer_id"])
	}
	if createdTicket["neodesk_url"] != "https://nd.example.com/tickets?id=42" {
		t.Errorf("link_field = %v", createdTicket["neodesk_url"])
	}
	if createdTicket["owner_id"] != float64(12) {
		t.Errorf("owner_id = %v", createdTicket["owner_id"])
	}
	atts := art["attachments"].([]any)
	att0 := atts[0].(map[string]any)
	if att0["data"] != base64.StdEncoding.EncodeToString([]byte("hello")) {
		t.Errorf("encoded attachment mismatch: %v", att0)
	}
	if tagAdded["item"] != "neodesk" || tagAdded["object"] != "Ticket" || tagAdded["o_id"] != float64(101) {
		t.Errorf("tag add payload: %v", tagAdded)
	}

	// Update with unassign sends owner_id = 1.
	empty := ""
	title := "Printer fixed"
	state := "closed"
	st, err := conn.UpdateTicket(context.Background(), cc, "101", ticketsync.UpdateTicketRequest{
		Title:      &title,
		Status:     &state,
		AssignedTo: &empty,
	})
	if err != nil {
		t.Fatalf("UpdateTicket: %v", err)
	}
	if st.State != "closed" {
		t.Errorf("unexpected updated state: %+v", st)
	}
	if updatedTicket["owner_id"] != float64(unassignedUID) {
		t.Errorf("unassign owner_id = %v, want %d", updatedTicket["owner_id"], unassignedUID)
	}

	// Comment prefixes author and sets internal flag.
	rc, err := conn.AddComment(context.Background(), cc, "101", ticketsync.AddCommentRequest{
		Author:   "Bob Admin",
		Body:     "Replacing roller",
		Internal: true,
	})
	if err != nil {
		t.Fatalf("AddComment: %v", err)
	}
	if rc.RemoteCommentID != "503" {
		t.Errorf("comment id = %q", rc.RemoteCommentID)
	}
	if addedArticles[0]["body"] != "Bob Admin:\nReplacing roller" || addedArticles[0]["internal"] != true {
		t.Errorf("comment payload = %v", addedArticles[0])
	}

	// Standalone attachment creates a note article with attachment.
	ra, err := conn.AddAttachment(context.Background(), cc, "101", ticketsync.AddAttachmentRequest{
		UploadedBy: "Bob Admin",
		Attachment: ticketsync.AttachmentData{LocalID: 9, Name: "log.txt", Type: "text/plain", Data: []byte("logdata")},
	})
	if err != nil {
		t.Fatalf("AddAttachment: %v", err)
	}
	if ra.RemoteCommentID != "504" || ra.RemoteAttachmentID != "912" {
		t.Errorf("attachment result = %+v", ra)
	}

	// Download attachment succeeds under limit and fails over limit.
	dl, err := conn.DownloadAttachment(context.Background(), cc, "101", "503", "911")
	if err != nil || string(dl.Data) != "hello" || dl.Type != "text/plain" {
		t.Errorf("DownloadAttachment ok case: %+v %v", dl, err)
	}
	if _, err := conn.DownloadAttachment(context.Background(), cc, "101", "503", "999"); err == nil {
		t.Error("expected oversized attachment download to fail")
	}
}

func TestTestAndDiscover(t *testing.T) {
	usersStatus := http.StatusOK
	authStatus := http.StatusOK
	groupName := "Support"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if authStatus != http.StatusOK {
			w.WriteHeader(authStatus)
			_, _ = w.Write([]byte(`{"error":"Authentication required"}`))
			return
		}
		switch r.URL.Path {
		case "/api/v1/users/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 2, "firstname": "NeoDesk", "lastname": "Bot", "email": "bot@example.com"})
		case "/api/v1/groups":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "name": groupName, "active": true}})
		case "/api/v1/ticket_states":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "name": "new"}, {"id": 2, "name": "open"}})
		case "/api/v1/ticket_priorities":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "name": "1 low"}, {"id": 2, "name": "2 normal"}})
		case "/api/v1/roles":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 2, "name": "Agent"}, {"id": 3, "name": "Customer"}})
		case "/api/v1/users":
			if usersStatus != http.StatusOK {
				w.WriteHeader(usersStatus)
				_, _ = w.Write([]byte(`{"error":"Forbidden"}`))
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "login": "-", "active": true, "role_ids": []int{2}},
				{"id": 5, "firstname": "Alice", "lastname": "Tech", "email": "alice@example.com", "active": true, "role_ids": []int{2}},
				{"id": 6, "firstname": "Carl", "lastname": "Cust", "email": "carl@example.com", "active": true, "role_ids": []int{3}},
			})
		}
	}))
	defer srv.Close()

	c := &Connector{}
	conn := testConn(srv.URL)
	secrets := map[string]string{"api_token": "tok"}

	res, err := c.Test(context.Background(), conn, secrets, srv.Client())
	if err != nil || !res.OK || !res.GroupFound || res.Warning != "" || res.User != "NeoDesk Bot (bot@example.com)" {
		t.Fatalf("Test ok: %+v %v", res, err)
	}

	groupName = "Other"
	res, err = c.Test(context.Background(), conn, secrets, srv.Client())
	if err != nil || !res.OK || res.GroupFound || res.Warning == "" {
		t.Fatalf("Test missing group: %+v %v", res, err)
	}

	authStatus = http.StatusUnauthorized
	res, err = c.Test(context.Background(), conn, secrets, srv.Client())
	if err != nil || res.OK || !strings.Contains(res.Error, "401") {
		t.Fatalf("Test 401: %+v %v", res, err)
	}

	authStatus = http.StatusOK
	disc, err := c.Discover(context.Background(), conn, secrets, srv.Client())
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(disc.Groups) != 1 || len(disc.States) != 2 || len(disc.Priorities) != 2 || len(disc.Agents) != 1 || disc.Agents[0].Email != "alice@example.com" {
		t.Fatalf("Discover unexpected: %+v", disc)
	}

	usersStatus = http.StatusForbidden
	disc, err = c.Discover(context.Background(), conn, secrets, srv.Client())
	if err != nil || disc.Warning == "" || len(disc.Agents) != 0 {
		t.Fatalf("Discover users 403: %+v %v", disc, err)
	}
}

func TestParseWebhookSignaturesAndPayloads(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/ticket_states":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 2, "name": "open"}})
		case "/api/v1/ticket_priorities":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 3, "name": "3 high"}})
		case "/api/v1/groups":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 4, "name": "Support"}})
		case "/api/v1/users/9":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9, "email": "tech@example.com", "active": true})
		}
	}))
	defer srv.Close()

	c := &Connector{}
	secret := "whsec_0123456789abcdef"
	cc := ticketsync.ClientContext{
		Connection: testConn(srv.URL),
		Secrets:    map[string]string{"api_token": "tok", ticketsync.SecretWebhook: secret},
		HTTP:       srv.Client(),
	}

	// Nested objects + HTML article + trailing newline preserved in HMAC.
	raw := []byte("{\"ticket\":{\"id\":77,\"number\":\"10077\",\"title\":\"VPN down\",\"updated_at\":\"2026-12-28T12:00:00Z\",\"state\":{\"name\":\"open\"},\"priority\":\"3 high\",\"group\":{\"name\":\"Support\"},\"owner\":{\"id\":8,\"email\":\"owner@example.com\"},\"customer\":{\"firstname\":\"Erika\",\"lastname\":\"Muster\",\"email\":\"erika@example.com\"}},\"article\":{\"id\":301,\"from\":\"Erika Muster\",\"body\":\"<div>Line 1<br>Line 2<script>alert(1)</script></div>\",\"content_type\":\"text/html\",\"internal\":true,\"sender\":\"Customer\",\"created_at\":\"2026-12-28T12:00:00Z\",\"type\":\"note\",\"preferences\":{},\"attachments\":[{\"id\":801,\"filename\":\"err.png\",\"size\":\"123\",\"preferences\":{\"Content-Type\":\"image/png; charset=binary\"}}]}}\n")

	// Missing signature -> unauthorized.
	if _, err := c.ParseWebhook(context.Background(), cc, ticketsync.WebhookRequest{Headers: http.Header{}, RawBody: raw}); !errors.Is(err, ticketsync.ErrWebhookUnauthorized) {
		t.Fatalf("missing sig: want ErrWebhookUnauthorized, got %v", err)
	}
	// Wrong signature (computed without trailing newline) -> unauthorized.
	trimmedSig := signSHA256(secret, bytes.TrimSuffix(raw, []byte("\n")))
	if _, err := c.ParseWebhook(context.Background(), cc, ticketsync.WebhookRequest{
		Headers: http.Header{"X-Hub-Signature-256": {trimmedSig}},
		RawBody: raw,
	}); !errors.Is(err, ticketsync.ErrWebhookUnauthorized) {
		t.Fatalf("trimmed sig: want ErrWebhookUnauthorized, got %v", err)
	}

	// Valid SHA-256 signature over exact raw bytes.
	changes, err := c.ParseWebhook(context.Background(), cc, ticketsync.WebhookRequest{
		Headers: http.Header{"X-Hub-Signature-256": {signSHA256(secret, raw)}},
		RawBody: raw,
	})
	if err != nil || len(changes) != 1 {
		t.Fatalf("valid sha256 webhook: %+v %v", changes, err)
	}
	ch := changes[0]
	if ch.RemoteID != "77" || ch.State != "open" || ch.Priority != "3 high" || ch.Owner != "owner@example.com" || ch.CustomerEmail != "erika@example.com" {
		t.Fatalf("unexpected change fields: %+v", ch)
	}
	if len(ch.Comments) != 1 || ch.Comments[0].Body != "Line 1\nLine 2" || !ch.Comments[0].Internal {
		t.Fatalf("unexpected article: %+v", ch.Comments)
	}
	if len(ch.Comments[0].Attachments) != 1 || ch.Comments[0].Attachments[0].Size != 123 || ch.Comments[0].Attachments[0].Type != "image/png" {
		t.Fatalf("unexpected attachment: %+v", ch.Comments[0].Attachments)
	}

	// SHA-1 fallback with ID-only ticket fields (triggers API lookups).
	idOnly := []byte(`{"ticket":{"id":78,"state_id":2,"priority_id":3,"group_id":4,"owner_id":9,"article":[{"id":302,"body":"plain","internal":false,"sender":"Customer","type":"web","preferences":{},"created_at":"2026-12-28T12:00:00Z"}]}}`)
	changes, err = c.ParseWebhook(context.Background(), cc, ticketsync.WebhookRequest{
		Headers: http.Header{"X-Hub-Signature": {signSHA1(secret, idOnly)}},
		RawBody: idOnly,
	})
	if err != nil || len(changes) != 1 {
		t.Fatalf("sha1 id-only webhook: %+v %v", changes, err)
	}
	ch = changes[0]
	if ch.State != "open" || ch.Priority != "3 high" || ch.Group != "Support" || ch.Owner != "tech@example.com" || len(ch.Comments) != 1 {
		t.Fatalf("id-only lookup mismatch: %+v", ch)
	}

	// Real Zammad webhook format: article.created_by is a nested user object, not a string.
	objAuthor := []byte(`{"ticket":{"id":79,"state":{"name":"open"},"priority":{"name":"2 normal"},"group":{"name":"Support"},"owner_id":1},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":303,"from":"","created_by":{"id":3,"firstname":"Admin","lastname":"Tester","email":"admin@example.com"},"body":"From webhook object","internal":true,"attachments":[{"id":9,"filename":"note.txt","size":"11","preferences":{"Mime-Type":"text/plain"}}]}}`)
	changes, err = c.ParseWebhook(context.Background(), cc, ticketsync.WebhookRequest{
		Headers: http.Header{"X-Hub-Signature-256": {signSHA256(secret, objAuthor)}},
		RawBody: objAuthor,
	})
	if err != nil || len(changes) != 1 || len(changes[0].Comments) != 1 {
		t.Fatalf("webhook with object created_by failed: %+v %v", changes, err)
	}
	cm := changes[0].Comments[0]
	if cm.Author != "Admin Tester" || cm.Body != "From webhook object" || !cm.Internal || len(cm.Attachments) != 1 || cm.Attachments[0].Size != 11 {
		t.Fatalf("unexpected parsed webhook article: %+v", cm)
	}
}

// The pages of a poll follow each other by the time of the last change, also
// through more tickets of one moment than a page holds.
func TestPollChangesReadsEveryPage(t *testing.T) {
	at := func(sec int) string {
		return time.Date(2026, 12, 28, 9, 0, sec, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
	}
	var all []map[string]any
	for id := 1; id <= 330; id++ {
		sec := 1
		if id > 250 {
			sec = id - 250 + 1
		}
		all = append(all, map[string]any{"id": id, "number": strconv.Itoa(id), "title": "T", "group": "Support", "state": "open", "priority": "2 normal",
			"owner_id": 1, "created_at": at(0), "updated_at": at(sec)})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/tickets/search" {
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 100, "body": "update"}})
			return
		}
		var in struct {
			Condition map[string]struct{ Operator, Value string } `json:"condition"`
			Page      int                                         `json:"page"`
			PerPage   int                                         `json:"per_page"`
			OrderBy   string                                      `json:"order_by"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		since, err := time.Parse(time.RFC3339Nano, in.Condition["ticket.updated_at"].Value)
		if err != nil || in.OrderBy != "asc" || in.Condition["ticket.updated_at"].Operator != "after (absolute)" {
			t.Errorf("search %+v", in)
		}
		out := []map[string]any{}
		for _, tk := range all {
			if when, _ := time.Parse(time.RFC3339Nano, tk["updated_at"].(string)); !when.Before(since) {
				out = append(out, tk)
			}
		}
		from := min((in.Page-1)*in.PerPage, len(out))
		_ = json.NewEncoder(w).Encode(out[from:min(from+in.PerPage, len(out))])
	}))
	defer srv.Close()
	conn := testConn(srv.URL)
	cc := ticketsync.ClientContext{Connection: conn, Secrets: map[string]string{"api_token": "tok"}, HTTP: srv.Client()}
	links := map[string]ticketsync.Link{}
	for _, tk := range all {
		id := tk["number"].(string)
		links[id] = ticketsync.Link{RemoteID: id, TicketID: 1}
	}
	links["7"] = ticketsync.Link{RemoteID: "7", TicketID: 1, RemoteUpdatedAt: at(1)}
	links["8"] = ticketsync.Link{RemoteID: "8", TicketID: -1}
	seen := map[string]bool{}
	req := ticketsync.PollRequest{Since: time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC), First: true, Links: links}
	for range 10 {
		page, err := (&Connector{}).PollChanges(context.Background(), cc, req)
		if err != nil {
			t.Fatal(err)
		}
		for _, ch := range page.Changes {
			seen[ch.RemoteID] = true
		}
		req.Cursor, req.First = page.Cursor, false
		if !page.More {
			break
		}
	}
	if len(seen) != 328 || seen["7"] || seen["8"] || req.Cursor != at(81) {
		t.Errorf("%d tickets, unchanged %v, deleted here %v, cursor %s", len(seen), seen["7"], seen["8"], req.Cursor)
	}
}

func TestStripHTML(t *testing.T) {
	in := "<style>.x{}</style><p>Hello &amp; <b>world</b></p><div>Next<br/>line</div><script>evil()</script>"
	got := stripHTML(in)
	want := "Hello & world\nNext\nline"
	if got != want {
		t.Fatalf("stripHTML = %q, want %q", got, want)
	}
}
