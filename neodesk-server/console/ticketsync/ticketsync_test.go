package ticketsync_test

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
	"github.com/neo-stk/neodesk/neodesk-server/console/ticketsync"
	"github.com/neo-stk/neodesk/neodesk-server/console/ticketsync/zammad"
)

type fakeTickets struct {
	mu          sync.Mutex
	nextID      int64
	nextComment int64
	nextAtt     int64
	tickets     map[int64]*ticketsync.LocalTicket
	comments    map[int64][]ticketsync.NewLocalComment
	attachments map[int64]*ticketsync.LocalAttachment
	users       map[string]string // email -> username
	emitted     []integrations.Event
	onEmit      func(integrations.Event)
}

func newFakeTickets() *fakeTickets {
	return &fakeTickets{
		nextID:      1,
		nextComment: 1,
		nextAtt:     1,
		tickets:     map[int64]*ticketsync.LocalTicket{},
		comments:    map[int64][]ticketsync.NewLocalComment{},
		attachments: map[int64]*ticketsync.LocalAttachment{},
		users:       map[string]string{"alice@example.com": "alice", "bob@example.com": "bob"},
	}
}

func (f *fakeTickets) Find(_ context.Context, id int64) (*ticketsync.LocalTicket, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tickets[id]
	if t == nil {
		return nil, nil
	}
	cp := *t
	return &cp, nil
}

func (f *fakeTickets) Open(ctx context.Context, req ticketsync.NewLocalTicket) (int64, error) {
	f.mu.Lock()
	id := f.nextID
	f.nextID++
	f.tickets[id] = &ticketsync.LocalTicket{
		ID:             id,
		Title:          req.Title,
		Description:    req.Description,
		Status:         req.Status,
		Priority:       req.Priority,
		Category:       req.Category,
		AssignedTo:     req.AssignedTo,
		Reporter:       req.Reporter,
		RequesterEmail: req.RequesterEmail,
		Source:         "sync",
	}
	f.mu.Unlock()
	if req.Linked != nil {
		if err := req.Linked(ctx, id); err != nil {
			return 0, err
		}
	}
	f.emit(integrations.Event{
		Type: integrations.TicketCreated,
		Data: map[string]any{"id": strconv.FormatInt(id, 10), "origin": req.Origin},
	})
	return id, nil
}

func (f *fakeTickets) Update(_ context.Context, id int64, patch ticketsync.LocalTicketPatch, origin string) error {
	f.mu.Lock()
	t := f.tickets[id]
	if t == nil {
		f.mu.Unlock()
		return nil
	}
	var changed []any
	if patch.Title != nil {
		t.Title = *patch.Title
		changed = append(changed, "title")
	}
	if patch.Status != nil {
		t.Status = *patch.Status
		changed = append(changed, "status")
	}
	if patch.Priority != nil {
		t.Priority = *patch.Priority
		changed = append(changed, "priority")
	}
	if patch.AssignedTo != nil {
		t.AssignedTo = *patch.AssignedTo
		changed = append(changed, "assigned_to")
	}
	f.mu.Unlock()
	f.emit(integrations.Event{
		Type: integrations.TicketChanged,
		Data: map[string]any{"id": strconv.FormatInt(id, 10), "origin": origin, "changed": changed},
	})
	return nil
}

func (f *fakeTickets) AddComment(ctx context.Context, req ticketsync.NewLocalComment) (int64, error) {
	f.mu.Lock()
	id := f.nextComment
	f.nextComment++
	f.comments[req.TicketID] = append(f.comments[req.TicketID], req)
	f.mu.Unlock()
	if req.Linked != nil {
		if err := req.Linked(ctx, id); err != nil {
			return 0, err
		}
	}
	f.emit(integrations.Event{
		Type: integrations.TicketCommented,
		Data: map[string]any{
			"id":     strconv.FormatInt(req.TicketID, 10),
			"origin": req.Origin,
			"comment": map[string]any{
				"id":       strconv.FormatInt(id, 10),
				"author":   req.Author,
				"body":     req.Body,
				"internal": req.Internal,
			},
		},
	})
	return id, nil
}

func (f *fakeTickets) Attach(ctx context.Context, ticketID, commentID int64, by string, d ticketsync.AttachmentData, origin string, linked func(ctx context.Context, id int64) error) (int64, error) {
	f.mu.Lock()
	id := f.nextAtt
	f.nextAtt++
	f.attachments[id] = &ticketsync.LocalAttachment{
		LocalAttachmentMeta: ticketsync.LocalAttachmentMeta{
			ID:         id,
			CommentID:  commentID,
			Filename:   d.Name,
			Mimetype:   d.Type,
			SizeBytes:  int64(len(d.Data)),
			UploadedBy: by,
		},
		Data: append([]byte(nil), d.Data...),
	}
	f.mu.Unlock()
	if err := linked(ctx, id); err != nil {
		f.mu.Lock()
		delete(f.attachments, id)
		f.mu.Unlock()
		return 0, err
	}
	f.emit(integrations.Event{
		Type: integrations.TicketChanged,
		Data: map[string]any{
			"id":         strconv.FormatInt(ticketID, 10),
			"origin":     origin,
			"changed":    []any{"attachments"},
			"attachment": map[string]any{"id": strconv.FormatInt(id, 10)},
		},
	})
	return id, nil
}

func (f *fakeTickets) ReadAttachment(_ context.Context, id int64) (*ticketsync.LocalAttachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attachments[id], nil
}

func (f *fakeTickets) TicketAttachments(_ context.Context, _ int64) ([]ticketsync.LocalAttachmentMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]ticketsync.LocalAttachmentMeta, 0, len(f.attachments))
	for _, a := range f.attachments {
		out = append(out, a.LocalAttachmentMeta)
	}
	slices.SortFunc(out, func(a, b ticketsync.LocalAttachmentMeta) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func (f *fakeTickets) UserByEmail(_ context.Context, email string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.users[strings.ToLower(email)], nil
}

func (f *fakeTickets) UserEmail(_ context.Context, username string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for email, u := range f.users {
		if u == username {
			return email, nil
		}
	}
	return "", nil
}

func (f *fakeTickets) UserDisplayName(_ context.Context, username string) string { return username }

func (f *fakeTickets) emit(ev integrations.Event) {
	f.mu.Lock()
	f.emitted = append(f.emitted, ev)
	cb := f.onEmit
	f.mu.Unlock()
	if cb != nil {
		cb(ev)
	}
}

func strPtr(s string) *string { return &s }

func itoa(n int) string { return strconv.Itoa(n) }

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func newTestService(t *testing.T, db *store.DB, ft *fakeTickets, nowFn func() time.Time, change ...func(*ticketsync.Options)) *ticketsync.Service {
	t.Helper()
	zammad.Register()
	if err := integrations.Ensure(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if err := ticketsync.Ensure(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, err := integrations.BoxFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	options := ticketsync.Options{
		DB:      db,
		Box:     box,
		Guard:   func() *integrations.Guard { return &integrations.Guard{AllowLoopback: true} },
		Tickets: ft,
		BaseURL: func() string { return "https://nd.example.com" },
		Now:     nowFn,
	}
	for _, c := range change {
		c(&options)
	}
	return ticketsync.New(options)
}

func TestTwoWaySyncAndThreeLayerLoopGuard(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		var mu sync.Mutex
		createHits := 0
		updateHits := 0
		articleHits := 0

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tickets":
				createHits++
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": 200, "number": "90200", "title": "Router down",
					"article_ids": []int64{700}, "updated_at": "2026-12-28T10:00:00Z",
				})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ticket_articles/by_ticket/200":
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"id": 700, "body": "Initial\n\n---\nNeoDesk ticket #1: https://nd.example.com/tickets?id=1"},
					{"id": 701, "from": "Agent Z", "body": "Checking switch", "internal": true},
				})
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tags/add":
				_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tags" && r.URL.Query().Get("o_id") == "201":
				_ = json.NewEncoder(w).Encode(map[string]any{"tags": []string{"neodesk"}})
			case r.Method == http.MethodPut && r.URL.Path == "/api/v1/tickets/200":
				updateHits++
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": 200, "number": "90200", "title": "Router down", "updated_at": "2026-12-28T10:01:00Z",
				})
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ticket_articles":
				articleHits++
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 702})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ticket_states":
				_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "name": "new"}, {"id": 2, "name": "open"}, {"id": 4, "name": "closed"}})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ticket_priorities":
				_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 2, "name": "2 normal"}, {"id": 3, "name": "3 high"}})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/groups":
				_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "name": "Support"}})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/users/search":
				_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 9, "email": "alice@example.com", "active": true}})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ticket_attachment/200/703/88":
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte("trace"))
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tickets/search":
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"id": 200, "number": "90200", "title": "Router down", "group": "Support", "state": "closed", "priority": "3 high", "owner_id": 9, "owner": "alice@example.com", "updated_at": "2026-12-28T10:10:00Z"},
				})
			}
		}))
		defer srv.Close()

		ft := newFakeTickets()
		ft.tickets[1] = &ticketsync.LocalTicket{ID: 1, Title: "Router down", Description: "No ping", Status: "open", Priority: "medium", AssignedTo: "alice"}
		svc := newTestService(t, db, ft, time.Now)

		conn, whSecret, err := svc.Create(t.Context(), ticketsync.Input{
			Kind:     zammad.Kind,
			Name:     strPtr("Main Zammad"),
			URL:      strPtr(srv.URL),
			Settings: &map[string]any{"group": "Support", "import_new": true},
			Secrets:  &map[string]string{"api_token": "tok"},
		}, "admin")
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		// Layer 1 check: events emitted with origin "sync:<connID>" must not target connID.
		sink := svc.Sink()
		targets, err := sink.Targets(t.Context(), integrations.Event{
			Type: integrations.TicketChanged,
			Data: map[string]any{"id": "1", "origin": ticketsync.Origin(conn.ID), "changed": []any{"status"}},
		})
		if err != nil || len(targets) != 0 {
			t.Fatalf("Layer 1 loop guard failed: targets=%v err=%v", targets, err)
		}
		targets, err = sink.Targets(t.Context(), integrations.Event{
			Type: integrations.TicketChanged,
			Data: map[string]any{"id": "1", "origin": "console", "changed": []any{"comments"}},
		})
		if err != nil || len(targets) != 0 {
			t.Fatalf("comment edit-only event should be ignored: targets=%v err=%v", targets, err)
		}

		// Push NeoDesk ticket #1 -> Zammad #200.
		link, err := svc.SyncTicket(t.Context(), conn.ID, 1)
		if err != nil || link.RemoteID != "200" {
			t.Fatalf("SyncTicket: %+v %v", link, err)
		}
		if createHits != 1 {
			t.Fatalf("createHits = %d", createHits)
		}

		// Echo webhook for the exact ticket & initial article #700 we just created:
		// Layer 2 (article ledger) + Layer 3 (LastRemote*) must drop it without updates/comments.
		echo := []byte(`{"ticket":{"id":200,"number":"90200","title":"Router down","state":{"name":"open"},"priority":{"name":"2 normal"},"group":{"name":"Support"},"owner":{"email":"alice@example.com"},"updated_at":"2026-12-28T10:00:00Z"},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":700,"body":"Initial"}}`)
		res, err := svc.HandleWebhook(t.Context(), conn.ID, ticketsync.WebhookRequest{
			Headers: http.Header{"X-Hub-Signature-256": {sign(whSecret, echo)}},
			RawBody: echo,
		})
		if err != nil {
			t.Fatalf("echo webhook: %v", err)
		}
		if res.Updated != 0 || res.Comments != 0 || res.Skipped != 1 {
			t.Fatalf("expected echo dropped (Updated=0 Comments=0 Skipped=1), got %+v", res)
		}
		if updateHits != 0 || articleHits != 0 {
			t.Fatalf("echo bounced back to Zammad: updates=%d articles=%d", updateHits, articleHits)
		}

		// Real Zammad update: state closed, priority 3 high, owner bob, new internal comment + attachment.
		remoteChange := []byte(`{"ticket":{"id":200,"number":"90200","title":"Router down","state":{"name":"closed"},"priority":{"name":"3 high"},"group":{"name":"Support"},"owner":{"email":"bob@example.com"},"updated_at":"2026-12-28T10:05:00Z"},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":703,"from":"Bob Tech","body":"Replaced SFP","internal":true,"attachments":[{"id":88,"filename":"trace.txt","size":5,"preferences":{"Content-Type":"text/plain"}}]}}`)
		res, err = svc.HandleWebhook(t.Context(), conn.ID, ticketsync.WebhookRequest{
			Headers: http.Header{"X-Hub-Signature-256": {sign(whSecret, remoteChange)}},
			RawBody: remoteChange,
		})
		if err != nil {
			t.Fatalf("remote change webhook: %v", err)
		}
		if res.Updated != 1 || res.Comments != 1 || res.Files != 1 {
			t.Fatalf("expected 1 update, 1 comment, 1 file, got %+v", res)
		}
		tk := ft.tickets[1]
		if tk.Status != "closed" || tk.Priority != "high" || tk.AssignedTo != "bob" {
			t.Fatalf("local ticket not updated: %+v", tk)
		}
		if len(ft.comments[1]) != 1 || !ft.comments[1][0].Internal || ft.comments[1][0].Origin != ticketsync.Origin(conn.ID) {
			t.Fatalf("local comment wrong: %+v", ft.comments[1])
		}

		// Reopen from remote via webhook with the same updated_at as the next poll:
		// webhooks must not hide the ticket from the poll (they only carry one article).
		reopen := []byte(`{"ticket":{"id":200,"number":"90200","title":"Router down","state":{"name":"open"},"priority":{"name":"3 high"},"group":{"name":"Support"},"owner":{"email":"bob@example.com"},"updated_at":"2026-12-28T10:10:00Z"}}`)
		if _, err := svc.HandleWebhook(t.Context(), conn.ID, ticketsync.WebhookRequest{
			Headers: http.Header{"X-Hub-Signature-256": {sign(whSecret, reopen)}},
			RawBody: reopen,
		}); err != nil {
			t.Fatalf("reopen webhook: %v", err)
		}
		if ft.tickets[1].Status != "open" {
			t.Fatalf("expected reopened status 'open', got %q", ft.tickets[1].Status)
		}

		// import_new skips tickets NeoDesk made and mismatched groups.
		selfOriginated := []byte(`{"ticket":{"id":201,"title":"Loop","group":{"name":"Support"},"state":{"name":"open"},"priority":{"name":"2 normal"}},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":710,"body":"Body"}}`)
		res, err = svc.HandleWebhook(t.Context(), conn.ID, ticketsync.WebhookRequest{
			Headers: http.Header{"X-Hub-Signature-256": {sign(whSecret, selfOriginated)}},
			RawBody: selfOriginated,
		})
		if err != nil || res.Imported != 0 || res.Skipped != 1 {
			t.Fatalf("self-originated import should skip: %+v %v", res, err)
		}
		otherGroup := []byte(`{"ticket":{"id":202,"title":"Sales lead","group":{"name":"Sales"},"state":{"name":"open"},"priority":{"name":"2 normal"}},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":711,"body":"Hello"}}`)
		res, err = svc.HandleWebhook(t.Context(), conn.ID, ticketsync.WebhookRequest{
			Headers: http.Header{"X-Hub-Signature-256": {sign(whSecret, otherGroup)}},
			RawBody: otherGroup,
		})
		if err != nil || res.Imported != 0 || res.Skipped != 1 {
			t.Fatalf("other-group import should skip: %+v %v", res, err)
		}

		// PollChanges picks up article 701 and status closed, skips already-seen 700.
		res, err = svc.PollNow(t.Context(), conn.ID)
		if err != nil || res.Updated != 1 || res.Comments != 1 {
			t.Fatalf("PollNow: %+v %v", res, err)
		}
		if ft.tickets[1].Status != "closed" {
			t.Fatalf("expected closed after poll, got %q", ft.tickets[1].Status)
		}

		// LinksForTicket + ForgetTicket.
		links, err := svc.LinksForTicket(t.Context(), 1)
		if err != nil || len(links) != 1 || links[0].RemoteNumber != "90200" {
			t.Fatalf("LinksForTicket: %+v %v", links, err)
		}
		svc.ForgetTicket(t.Context(), 1)
		links, err = svc.LinksForTicket(t.Context(), 1)
		if err != nil || len(links) != 0 {
			t.Fatalf("ForgetTicket did not clear links: %+v %v", links, err)
		}
	})
}

func TestInternalNoteModesAndAutoDisable(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		statusCode := http.StatusGone

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/tags":
				_, _ = w.Write([]byte(`{"tags":[]}`))
				return
			case "/api/v1/tickets/301":
				_, _ = w.Write([]byte(`{"id":301,"number":"301","title":"Note mode","group":"Users","state":"open","priority":"2 normal","owner_id":1}`))
				return
			case "/api/v1/ticket_articles/by_ticket/301":
				_, _ = w.Write([]byte(`[{"id":901,"from":"A","body":"Hello","internal":false}]`))
				return
			}
			w.WriteHeader(statusCode)
			_, _ = w.Write([]byte(`{"error":"gone"}`))
		}))
		defer srv.Close()

		ft := newFakeTickets()
		ft.tickets[1] = &ticketsync.LocalTicket{ID: 1, Title: "Test", Status: "open", Priority: "medium"}
		ft.nextID = 2
		svc := newTestService(t, db, ft, func() time.Time { return now })

		// 1. 410 Gone disables immediately.
		c1, wh1, err := svc.Create(t.Context(), ticketsync.Input{
			Kind:    zammad.Kind,
			Name:    strPtr("Gone"),
			URL:     strPtr(srv.URL),
			Secrets: &map[string]string{"api_token": "tok"},
		}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = svc.SyncTicket(t.Context(), c1.ID, 1)
		got, _ := svc.Get(t.Context(), c1.ID)
		if got.Enabled || got.DisabledReason != "gone" {
			t.Fatalf("expected 410 to disable with reason 'gone', got enabled=%v reason=%q", got.Enabled, got.DisabledReason)
		}

		// 2. 20 failures over >= 6h disables with reason 'failures'.
		statusCode = http.StatusInternalServerError
		c2, _, err := svc.Create(t.Context(), ticketsync.Input{
			Kind:    zammad.Kind,
			Name:    strPtr("Failing"),
			URL:     strPtr(srv.URL),
			Secrets: &map[string]string{"api_token": "tok"},
		}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 19; i++ {
			_, _ = svc.SyncTicket(t.Context(), c2.ID, 1)
		}
		got, _ = svc.Get(t.Context(), c2.ID)
		if !got.Enabled {
			t.Fatalf("should still be enabled before 6 hours: %+v", got)
		}
		now = now.Add(6*time.Hour + time.Minute)
		_, _ = svc.SyncTicket(t.Context(), c2.ID, 1)
		got, _ = svc.Get(t.Context(), c2.ID)
		if got.Enabled || got.DisabledReason != "failures" {
			t.Fatalf("expected 20 failures over 6h to disable with 'failures', got enabled=%v reason=%q", got.Enabled, got.DisabledReason)
		}

		// 3. Internal note modes: "internal" stays internal; "off" skips.
		mapping := (&zammad.Connector{}).DefaultMapping()
		c3, wh3, err := svc.Create(t.Context(), ticketsync.Input{
			Kind:    zammad.Kind,
			Name:    strPtr("Notes"),
			URL:     strPtr(srv.URL),
			Mapping: &mapping,
			Secrets: &map[string]string{"api_token": "tok"},
		}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		// Seed a link directly by importing a ticket (with import_new=true).
		_ = wh1
		_, _, err = svc.Update(t.Context(), c3.ID, ticketsync.Input{
			Settings: &map[string]any{"import_new": true},
		})
		if err != nil {
			t.Fatal(err)
		}
		payload := []byte(`{"ticket":{"id":301,"number":"301","title":"Note mode","group":{"name":"Users"},"state":{"name":"open"},"priority":{"name":"2 normal"}},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":901,"from":"A","body":"Hello","internal":false}}`)
		if _, err := svc.HandleWebhook(t.Context(), c3.ID, ticketsync.WebhookRequest{
			Headers: http.Header{"X-Hub-Signature-256": {sign(wh3, payload)}},
			RawBody: payload,
		}); err != nil {
			t.Fatal(err)
		}
		internalMsg := []byte(`{"ticket":{"id":301,"number":"301","title":"Note mode","group":{"name":"Users"},"state":{"name":"open"},"priority":{"name":"2 normal"}},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":902,"from":"A","body":"Secret note","internal":true}}`)
		if _, err := svc.HandleWebhook(t.Context(), c3.ID, ticketsync.WebhookRequest{
			Headers: http.Header{"X-Hub-Signature-256": {sign(wh3, internalMsg)}},
			RawBody: internalMsg,
		}); err != nil {
			t.Fatal(err)
		}
		if len(ft.comments[2]) != 1 || !ft.comments[2][0].Internal {
			t.Fatalf("expected the internal note to stay internal, got %+v", ft.comments[2])
		}
		// Switch mode to "off": next internal article is skipped.
		mapping.InternalNotes = ticketsync.InternalOff
		if _, _, err := svc.Update(t.Context(), c3.ID, ticketsync.Input{Mapping: &mapping}); err != nil {
			t.Fatal(err)
		}
		internalOff := []byte(`{"ticket":{"id":301,"number":"301","title":"Note mode","group":{"name":"Users"},"state":{"name":"open"},"priority":{"name":"2 normal"}},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":903,"from":"A","body":"Hidden","internal":true}}`)
		res, err := svc.HandleWebhook(t.Context(), c3.ID, ticketsync.WebhookRequest{
			Headers: http.Header{"X-Hub-Signature-256": {sign(wh3, internalOff)}},
			RawBody: internalOff,
		})
		if err != nil || res.Comments != 0 || res.Skipped != 1 {
			t.Fatalf("expected internal_off to skip, got %+v %v", res, err)
		}
	})
}

// A failure is noted whatever the ticket system's answer holds: PostgreSQL
// refuses a NUL in a text, and the failure would be neither shown nor counted.
func TestAFailureIsNotedWhateverTheAnswerHolds(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"down\u0000 gr\u00fc\u00dfe"}`))
		}))
		defer srv.Close()
		ft := newFakeTickets()
		ft.tickets[1] = &ticketsync.LocalTicket{ID: 1, Title: "Test", Status: "open", Priority: "medium"}
		svc := newTestService(t, db, ft, time.Now)
		c, _, err := svc.Create(t.Context(), ticketsync.Input{Kind: zammad.Kind, Name: strPtr("Zammad"), URL: strPtr(srv.URL),
			Secrets: &map[string]string{"api_token": "tok"}}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = svc.SyncTicket(t.Context(), c.ID, 1)
		if got, err := svc.Get(t.Context(), c.ID); err != nil || got.Failures != 1 || got.LastError != "Zammad HTTP 500: down gr\u00fc\u00dfe" {
			t.Errorf("after one failure: %+v %v", got, err)
		}
	})
}
