//go:build zammadlive

package zammad_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync/zammad"
)

type memTickets struct {
	mu          sync.Mutex
	nextID      int64
	nextComment int64
	nextAtt     int64
	tickets     map[int64]*ticketsync.LocalTicket
	comments    map[int64][]ticketsync.NewLocalComment
	attachments map[int64]*ticketsync.LocalAttachment
	users       map[string]string
}

func newMemTickets(users map[string]string) *memTickets {
	return &memTickets{
		nextID:      1,
		nextComment: 1,
		nextAtt:     1,
		tickets:     map[int64]*ticketsync.LocalTicket{},
		comments:    map[int64][]ticketsync.NewLocalComment{},
		attachments: map[int64]*ticketsync.LocalAttachment{},
		users:       users,
	}
}

func (m *memTickets) Find(_ context.Context, id int64) (*ticketsync.LocalTicket, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.tickets[id]
	if t == nil {
		return nil, nil
	}
	cp := *t
	return &cp, nil
}

func (m *memTickets) Open(ctx context.Context, req ticketsync.NewLocalTicket) (int64, error) {
	m.mu.Lock()
	id := m.nextID
	m.nextID++
	m.tickets[id] = &ticketsync.LocalTicket{
		ID: id, Title: req.Title, Description: req.Description, Status: req.Status,
		Priority: req.Priority, Category: req.Category, AssignedTo: req.AssignedTo,
		Reporter: req.Reporter, RequesterEmail: req.RequesterEmail, Source: "sync",
	}
	m.mu.Unlock()
	if req.Linked != nil {
		if err := req.Linked(ctx, id); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func (m *memTickets) Update(_ context.Context, id int64, patch ticketsync.LocalTicketPatch, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.tickets[id]
	if t == nil {
		return nil
	}
	if patch.Title != nil {
		t.Title = *patch.Title
	}
	if patch.Status != nil {
		t.Status = *patch.Status
	}
	if patch.Priority != nil {
		t.Priority = *patch.Priority
	}
	if patch.AssignedTo != nil {
		t.AssignedTo = *patch.AssignedTo
	}
	return nil
}

func (m *memTickets) AddComment(ctx context.Context, req ticketsync.NewLocalComment) (int64, error) {
	m.mu.Lock()
	id := m.nextComment
	m.nextComment++
	m.comments[req.TicketID] = append(m.comments[req.TicketID], req)
	m.mu.Unlock()
	if req.Linked != nil {
		if err := req.Linked(ctx, id); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func (m *memTickets) Attach(ctx context.Context, ticketID, commentID int64, by string, d ticketsync.AttachmentData, _ string, linked func(ctx context.Context, id int64) error) (int64, error) {
	m.mu.Lock()
	id := m.nextAtt
	m.nextAtt++
	m.attachments[id] = &ticketsync.LocalAttachment{
		LocalAttachmentMeta: ticketsync.LocalAttachmentMeta{
			ID: id, CommentID: commentID, Filename: d.Name, Mimetype: d.Type, SizeBytes: int64(len(d.Data)), UploadedBy: by,
		},
		Data: append([]byte(nil), d.Data...),
	}
	m.mu.Unlock()
	return id, linked(ctx, id)
}

func (m *memTickets) ReadAttachment(_ context.Context, id int64) (*ticketsync.LocalAttachment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.attachments[id], nil
}

func (m *memTickets) TicketAttachments(_ context.Context, _ int64) ([]ticketsync.LocalAttachmentMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ticketsync.LocalAttachmentMeta
	for _, a := range m.attachments {
		out = append(out, a.LocalAttachmentMeta)
	}
	return out, nil
}

func (m *memTickets) UserByEmail(_ context.Context, email string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.users[strings.ToLower(email)], nil
}

func (m *memTickets) UserEmail(_ context.Context, username string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for email, u := range m.users {
		if u == username {
			return email, nil
		}
	}
	return "", nil
}

func (m *memTickets) UserDisplayName(_ context.Context, username string) string { return username }

func zammadAPI(t *testing.T, baseURL, token, method, path string, body any, out any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, strings.TrimRight(baseURL, "/")+path, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Token token="+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("%s %s -> %d: %s", method, path, resp.StatusCode, string(raw))
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s decode: %v (%s)", method, path, err, string(raw))
		}
	}
}

func strPtr(s string) *string { return &s }

func TestLiveZammadConnector(t *testing.T) {
	zURL := os.Getenv("ZAMMAD_URL")
	zToken := os.Getenv("ZAMMAD_TOKEN")
	whSecret := os.Getenv("ZAMMAD_WEBHOOK_SECRET")
	whListen := os.Getenv("ZAMMAD_WEBHOOK_LISTEN") // e.g. 0.0.0.0:19876
	if zURL == "" || zToken == "" {
		t.Fatal("ZAMMAD_URL and ZAMMAD_TOKEN must be set")
	}
	if whSecret == "" {
		whSecret = "whsec_live_test_secret_123456"
	}
	if whListen == "" {
		whListen = "0.0.0.0:19876"
	}
	agentEmail := os.Getenv("ZAMMAD_AGENT_EMAIL")
	if agentEmail == "" {
		agentEmail = "agent2@example.com"
	}
	groupName := os.Getenv("ZAMMAD_GROUP")
	if groupName == "" {
		groupName = "Users"
	}

	zammad.Register()
	db, err := store.OpenSQLite(t.TempDir() + "/live.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := integrations.Ensure(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if err := ticketsync.Ensure(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{7}, 32)
	box, err := integrations.BoxFromKey(key)
	if err != nil {
		t.Fatal(err)
	}

	mt := newMemTickets(map[string]string{agentEmail: "agent2"})
	mt.tickets[1] = &ticketsync.LocalTicket{
		ID:          1,
		Title:       "Live NeoDesk Printer Test",
		Description: "Paper jam on tray 2",
		Status:      "open",
		Priority:    "high",
		Category:    "hardware",
		DeviceID:    "900123456",
		DeviceName:  "Reception PC",
		Reporter:    "Erika Muster",
	}
	mt.nextID = 2
	mt.attachments[1] = &ticketsync.LocalAttachment{
		LocalAttachmentMeta: ticketsync.LocalAttachmentMeta{
			ID: 1, CommentID: 0, Filename: "diag.txt", Mimetype: "text/plain", SizeBytes: 12, UploadedBy: "admin",
		},
		Data: []byte("diag-content"),
	}
	mt.nextAtt = 2

	svc := ticketsync.New(ticketsync.Options{
		DB:      db,
		Box:     box,
		Guard:   func() *integrations.Guard { return &integrations.Guard{AllowLoopback: true} },
		Tickets: mt,
		BaseURL: func() string { return "https://nd.fernhill-it.example" },
	})

	conn, _, err := svc.Create(t.Context(), ticketsync.Input{
		Kind:     zammad.Kind,
		Name:     strPtr("Live Zammad"),
		URL:      strPtr(zURL),
		Settings: &map[string]any{"group": groupName, "sync_attachments": true, "import_new": false},
		Secrets:  &map[string]string{"api_token": zToken, ticketsync.SecretWebhook: whSecret},
	}, "admin")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// 1. Test + Discover.
	testRes, err := svc.Test(t.Context(), conn.ID)
	if err != nil || !testRes.OK || !testRes.GroupFound {
		t.Fatalf("Test failed: %+v %v", testRes, err)
	}
	t.Logf("Test OK as %s, groups=%v", testRes.User, testRes.Groups)

	disc, err := svc.Discover(t.Context(), conn.ID)
	if err != nil || len(disc.Groups) == 0 || len(disc.States) == 0 || len(disc.Priorities) == 0 {
		t.Fatalf("Discover failed: %+v %v", disc, err)
	}
	t.Logf("Discover OK: %d groups, %d states, %d priorities, %d agents (warn=%q)",
		len(disc.Groups), len(disc.States), len(disc.Priorities), len(disc.Agents), disc.Warning)

	// 2. Start webhook receiver BEFORE creating ticket so real Zammad trigger webhooks arrive.
	type whEvent struct {
		headers http.Header
		body    []byte
		res     ticketsync.PollResult
		err     error
	}
	var whMu sync.Mutex
	var whEvents []whEvent
	ln, err := net.Listen("tcp", whListen)
	if err != nil {
		t.Fatalf("listen %s: %v", whListen, err)
	}
	whSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		res, herr := svc.HandleWebhook(r.Context(), conn.ID, ticketsync.WebhookRequest{
			Headers: r.Header.Clone(),
			RawBody: raw,
		})
		whMu.Lock()
		whEvents = append(whEvents, whEvent{headers: r.Header.Clone(), body: raw, res: res, err: herr})
		whMu.Unlock()
		if herr != nil {
			t.Logf("webhook error: %v (sig256=%q sig1=%q)", herr, r.Header.Get("X-Hub-Signature-256"), r.Header.Get("X-Hub-Signature"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = whSrv.Serve(ln) }()
	t.Cleanup(func() { _ = whSrv.Close() })

	// 3. NeoDesk -> Zammad: create ticket with back-link, device info, attachment.
	link, err := svc.SyncTicket(t.Context(), conn.ID, 1)
	if err != nil {
		t.Fatalf("SyncTicket create: %v", err)
	}
	t.Logf("Created Zammad ticket id=%s number=%s url=%s", link.RemoteID, link.RemoteNumber, link.RemoteURL)

	// Verify "neodesk" tag in Zammad.
	var tagsResp struct {
		Tags []string `json:"tags"`
	}
	zammadAPI(t, zURL, zToken, http.MethodGet, "/api/v1/tags?object=Ticket&o_id="+link.RemoteID, nil, &tagsResp)
	foundTag := false
	for _, tg := range tagsResp.Tags {
		if tg == "neodesk" {
			foundTag = true
		}
	}
	if !foundTag {
		t.Fatalf("expected 'neodesk' tag on ticket %s, got %v", link.RemoteID, tagsResp.Tags)
	}

	// Verify initial article and attachment exist in Zammad.
	var articles []struct {
		ID          int64  `json:"id"`
		Body        string `json:"body"`
		Attachments []struct {
			ID       int64  `json:"id"`
			Filename string `json:"filename"`
		} `json:"attachments"`
	}
	zammadAPI(t, zURL, zToken, http.MethodGet, "/api/v1/ticket_articles/by_ticket/"+link.RemoteID, nil, &articles)
	if len(articles) == 0 || !strings.Contains(articles[0].Body, "NeoDesk ticket #1") || len(articles[0].Attachments) != 1 {
		t.Fatalf("unexpected initial Zammad articles: %+v", articles)
	}

	// Wait briefly for echo webhook from ticket creation and verify it was signed + dropped.
	time.Sleep(4 * time.Second)
	whMu.Lock()
	echoCount := len(whEvents)
	for i, ev := range whEvents {
		t.Logf("webhook[%d]: sig256=%v sig1=%v res=%+v err=%v", i,
			ev.headers.Get("X-Hub-Signature-256") != "", ev.headers.Get("X-Hub-Signature") != "", ev.res, ev.err)
		if ev.err != nil {
			t.Errorf("echo webhook[%d] returned error: %v", i, ev.err)
		}
		if ev.res.Updated != 0 || ev.res.Comments != 0 || ev.res.Imported != 0 {
			t.Errorf("echo webhook[%d] bounced back: %+v", i, ev.res)
		}
	}
	whMu.Unlock()
	t.Logf("Received %d echo webhook(s) from creation (all cleanly dropped)", echoCount)

	// 4. Outbound NeoDesk update, public comment, internal note, standalone attachment.
	zConn := &zammad.Connector{}
	cc := ticketsync.ClientContext{
		Connection: conn,
		Secrets:    map[string]string{"api_token": zToken},
		HTTP:       http.DefaultClient,
	}
	rcPub, err := zConn.AddComment(t.Context(), cc, link.RemoteID, ticketsync.AddCommentRequest{
		Author: "Admin", Body: "Outbound public comment", Internal: false,
	})
	if err != nil || rcPub.RemoteCommentID == "" {
		t.Fatalf("AddComment public: %+v %v", rcPub, err)
	}
	rcInt, err := zConn.AddComment(t.Context(), cc, link.RemoteID, ticketsync.AddCommentRequest{
		Author: "Admin", Body: "Outbound internal note", Internal: true,
	})
	if err != nil || rcInt.RemoteCommentID == "" {
		t.Fatalf("AddComment internal: %+v %v", rcInt, err)
	}
	ra, err := zConn.AddAttachment(t.Context(), cc, link.RemoteID, ticketsync.AddAttachmentRequest{
		UploadedBy: "Admin",
		Attachment: ticketsync.AttachmentData{LocalID: 2, Name: "out.txt", Type: "text/plain", Data: []byte("outbound-file")},
	})
	if err != nil || ra.RemoteAttachmentID == "" {
		t.Fatalf("AddAttachment: %+v %v", ra, err)
	}

	// 5. Simulate Zammad agent editing state/priority/owner + adding public comment + internal note with attachment.
	var agents []struct {
		ID    int64  `json:"id"`
		Email string `json:"email"`
	}
	zammadAPI(t, zURL, zToken, http.MethodGet, "/api/v1/users/search?query="+agentEmail, nil, &agents)
	if len(agents) == 0 {
		t.Fatalf("agent %s not found in Zammad", agentEmail)
	}
	zammadAPI(t, zURL, zToken, http.MethodPut, "/api/v1/tickets/"+link.RemoteID, map[string]any{
		"state":    "closed",
		"priority": "1 low",
		"owner_id": agents[0].ID,
	}, nil)
	tid, _ := strconv.ParseInt(link.RemoteID, 10, 64)
	zammadAPI(t, zURL, zToken, http.MethodPost, "/api/v1/ticket_articles", map[string]any{
		"ticket_id":    tid,
		"body":         "Agent public reply from Zammad",
		"content_type": "text/plain",
		"type":         "note",
		"internal":     false,
	}, nil)
	zammadAPI(t, zURL, zToken, http.MethodPost, "/api/v1/ticket_articles", map[string]any{
		"ticket_id":    tid,
		"body":         "Agent internal note from Zammad",
		"content_type": "text/plain",
		"type":         "note",
		"internal":     true,
		"attachments": []map[string]any{
			{
				"filename":  "zammad-reply.txt",
				"data":      base64.StdEncoding.EncodeToString([]byte("from-zammad")),
				"mime-type": "text/plain",
			},
		},
	}, nil)

	// Wait up to 20 seconds for webhooks to arrive (scheduler dispatches async).
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		mt.mu.Lock()
		tk := mt.tickets[1]
		hasPub, hasInt, hasFile := false, false, false
		for _, cm := range mt.comments[1] {
			if strings.Contains(cm.Body, "Agent public reply from Zammad") && !cm.Internal {
				hasPub = true
			}
			if strings.Contains(cm.Body, "Agent internal note from Zammad") && cm.Internal {
				hasInt = true
			}
		}
		for _, a := range mt.attachments {
			if a.Filename == "zammad-reply.txt" {
				hasFile = true
			}
		}
		mt.mu.Unlock()
		if tk.Status == "closed" && tk.Priority == "low" && tk.AssignedTo == "agent2" && hasPub && hasInt && hasFile {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}

	whMu.Lock()
	totalWH := len(whEvents)
	for i, ev := range whEvents {
		t.Logf("webhook[%d]: sig256=%v sig1=%v res=%+v err=%v", i,
			ev.headers.Get("X-Hub-Signature-256") != "", ev.headers.Get("X-Hub-Signature") != "", ev.res, ev.err)
		if ev.err != nil {
			t.Errorf("webhook[%d] failed: %v", i, ev.err)
		}
	}
	if totalWH > 0 {
		t.Logf("Webhook sample payload: %s", string(whEvents[len(whEvents)-1].body))
	}
	whMu.Unlock()
	t.Logf("Total webhooks received: %d", totalWH)
	if totalWH == 0 {
		t.Fatalf("expected real signed webhooks from Zammad, received 0")
	}

	// 6. Run PollChanges fallback — ensures anything missed by webhook (e.g. attachments) is synced,
	// and webhook-applied items are NOT duplicated!
	pollRes, err := svc.PollNow(t.Context(), conn.ID)
	if err != nil {
		t.Fatalf("PollNow: %v", err)
	}
	t.Logf("PollNow result: %+v", pollRes)

	mt.mu.Lock()
	tk := mt.tickets[1]
	comments := append([]ticketsync.NewLocalComment(nil), mt.comments[1]...)
	atts := make([]*ticketsync.LocalAttachment, 0, len(mt.attachments))
	for _, a := range mt.attachments {
		atts = append(atts, a)
	}
	mt.mu.Unlock()

	if tk.Status != "closed" || tk.Priority != "low" || tk.AssignedTo != "agent2" {
		t.Fatalf("local ticket state mismatch after webhook+poll: %+v", tk)
	}
	foundPub, foundInt := false, false
	for _, cm := range comments {
		if strings.Contains(cm.Body, "Agent public reply from Zammad") && !cm.Internal {
			foundPub = true
		}
		if strings.Contains(cm.Body, "Agent internal note from Zammad") && cm.Internal {
			foundInt = true
		}
	}
	if !foundPub || !foundInt {
		t.Fatalf("missing synced Zammad comments (pub=%v int=%v): %+v", foundPub, foundInt, comments)
	}
	foundFile := false
	for _, a := range atts {
		if a.Filename == "zammad-reply.txt" && string(a.Data) == "from-zammad" {
			foundFile = true
		}
	}
	if !foundFile {
		t.Fatalf("missing synced Zammad attachment: %+v", atts)
	}
	// Run PollNow again — must be completely idempotent (0 updates, 0 comments, 0 files).
	pollRes2, err := svc.PollNow(t.Context(), conn.ID)
	if err != nil {
		t.Fatalf("PollNow second run: %v", err)
	}
	if pollRes2.Updated != 0 || pollRes2.Comments != 0 || pollRes2.Files != 0 {
		t.Fatalf("second PollNow was not idempotent: %+v", pollRes2)
	}
	fmt.Printf("LIVE ZAMMAD OK: ticket=%s webhooks=%d comments=%d attachments=%d\n", link.RemoteID, totalWH, len(comments), len(atts))
}
