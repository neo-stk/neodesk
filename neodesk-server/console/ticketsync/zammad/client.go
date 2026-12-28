package zammad

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
)

const (
	userAgent     = "NeoDesk-TicketSync/1"
	maxJSONBytes  = 8 << 20
	unassignedUID = 1 // Zammad built-in unassigned system user ("-")
)

type apiClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func newClient(baseURL, token string, client *http.Client) *apiClient {
	if client == nil {
		client = integrations.DefaultGuard.HTTPClient(30 * time.Second)
	}
	return &apiClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http:    client,
	}
}

func (a *apiClient) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, r)
	if err != nil {
		return errors.New("invalid Zammad request URL")
	}
	req.Header.Set("Authorization", "Token token="+a.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return sanitizeNetError(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBytes+1))
	if err != nil {
		return sanitizeNetError(err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if out == nil || len(bytes.TrimSpace(data)) == 0 {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return &ticketsync.ErrRetryable{Status: resp.StatusCode, Message: "Zammad returned invalid JSON"}
		}
		return nil
	}
	return classifyHTTPError(resp, data)
}

func (a *apiClient) download(ctx context.Context, path string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+path, nil)
	if err != nil {
		return nil, "", errors.New("invalid Zammad request URL")
	}
	req.Header.Set("Authorization", "Token token="+a.token)
	req.Header.Set("User-Agent", userAgent)
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, "", sanitizeNetError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, "", classifyHTTPError(resp, data)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, ticketsync.MaxAttachmentSize+1))
	if err != nil {
		return nil, "", sanitizeNetError(err)
	}
	if len(data) > ticketsync.MaxAttachmentSize {
		return nil, "", &ticketsync.ErrPermanent{Status: resp.StatusCode, Message: "attachment exceeds 25 MB limit"}
	}
	return data, resp.Header.Get("Content-Type"), nil
}

func sanitizeNetError(err error) error {
	if integrations.IsBlocked(err) {
		return &ticketsync.ErrPermanent{Message: err.Error()}
	}
	// Avoid leaking query parameters or secrets from *url.Error.
	var ue *url.Error
	if errors.As(err, &ue) {
		return &ticketsync.ErrRetryable{Message: "Zammad connection failed: " + ue.Err.Error()}
	}
	return &ticketsync.ErrRetryable{Message: "Zammad connection failed: " + err.Error()}
}

func classifyHTTPError(resp *http.Response, body []byte) error {
	excerpt := strings.TrimSpace(string(body))
	if len(excerpt) > 500 {
		excerpt = excerpt[:500]
	}
	msg := fmt.Sprintf("Zammad answered HTTP %d", resp.StatusCode)
	var apiErr struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &apiErr) == nil && strings.TrimSpace(apiErr.Error) != "" {
		msg = fmt.Sprintf("Zammad HTTP %d: %s", resp.StatusCode, strings.TrimSpace(apiErr.Error))
	}
	switch {
	case resp.StatusCode == http.StatusGone:
		return &ticketsync.ErrPermanent{Status: resp.StatusCode, Message: msg, Excerpt: excerpt, Disable: true}
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return &ticketsync.ErrRetryable{Status: resp.StatusCode, Message: msg, Excerpt: excerpt, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	default:
		return &ticketsync.ErrPermanent{Status: resp.StatusCode, Message: msg, Excerpt: excerpt}
	}
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

type zUser struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Firstname string `json:"firstname"`
	Lastname  string `json:"lastname"`
	Email     string `json:"email"`
	Active    bool   `json:"active"`
	RoleIDs   []int  `json:"role_ids"`
}

func (u zUser) displayName() string {
	name := strings.TrimSpace(u.Firstname + " " + u.Lastname)
	if name != "" {
		return name
	}
	if u.Email != "" {
		return u.Email
	}
	return u.Login
}

func (u zUser) identifier() string {
	if u.Email != "" {
		return u.Email
	}
	return u.Login
}

type zGroup struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

type zState struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

type zPriority struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

type zRole struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type zAttachment struct {
	ID          int64             `json:"id"`
	Filename    string            `json:"filename"`
	Size        json.RawMessage   `json:"size"`
	Preferences map[string]any    `json:"preferences"`
}

func (a zAttachment) sizeBytes() int64 {
	s := strings.Trim(strings.TrimSpace(string(a.Size)), `"`)
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func (a zAttachment) mimeType() string {
	if a.Preferences != nil {
		for _, k := range []string{"Content-Type", "Mime-Type", "mime-type"} {
			if v, ok := a.Preferences[k].(string); ok && v != "" {
				mt, _, _ := strings.Cut(v, ";")
				return strings.TrimSpace(mt)
			}
		}
	}
	return "application/octet-stream"
}

type zArticle struct {
	ID          int64           `json:"id"`
	TicketID    int64           `json:"ticket_id"`
	Sender      string          `json:"sender"`
	Type        string          `json:"type"`
	From        string          `json:"from"`
	Subject     string          `json:"subject"`
	Body        string          `json:"body"`
	ContentType string          `json:"content_type"`
	Internal    bool            `json:"internal"`
	CreatedBy   json.RawMessage `json:"created_by"`
	Attachments []zAttachment   `json:"attachments"`
}

func (a zArticle) createdByName() string {
	raw := bytes.TrimSpace(a.CreatedBy)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	if raw[0] == '{' {
		var u zUser
		if json.Unmarshal(raw, &u) == nil {
			return u.displayName()
		}
	}
	return ""
}

type zTicket struct {
	ID         int64   `json:"id"`
	Number     string  `json:"number"`
	Title      string  `json:"title"`
	GroupID    int64   `json:"group_id"`
	StateID    int64   `json:"state_id"`
	PriorityID int64   `json:"priority_id"`
	OwnerID    int64   `json:"owner_id"`
	CustomerID int64   `json:"customer_id"`
	ArticleIDs []int64 `json:"article_ids"`
	UpdatedAt  string  `json:"updated_at"`
	CreatedAt  string  `json:"created_at"`
}

func (c *Connector) Test(ctx context.Context, conn *ticketsync.Connection, secrets map[string]string, client *http.Client) (ticketsync.TestResult, error) {
	start := time.Now()
	api := newClient(conn.URL, secrets["api_token"], client)
	res := ticketsync.TestResult{}
	var me zUser
	if err := api.doJSON(ctx, http.MethodGet, "/api/v1/users/me", nil, &me); err != nil {
		res.Error = err.Error()
		res.DurationMS = time.Since(start).Milliseconds()
		return res, nil
	}
	res.User = me.displayName()
	if me.Email != "" && res.User != me.Email {
		res.User = res.User + " (" + me.Email + ")"
	}
	var groups []zGroup
	if err := api.doJSON(ctx, http.MethodGet, "/api/v1/groups", nil, &groups); err != nil {
		res.Error = "Authenticated, but could not list groups: " + err.Error()
		res.DurationMS = time.Since(start).Milliseconds()
		return res, nil
	}
	targetGroup := settingString(conn.Settings, "group")
	for _, g := range groups {
		res.Groups = append(res.Groups, g.Name)
		if strings.EqualFold(g.Name, targetGroup) {
			res.GroupFound = true
		}
	}
	if !res.GroupFound && targetGroup != "" {
		res.Warning = fmt.Sprintf("Connected, but group %q was not found in Zammad.", targetGroup)
	}
	res.OK = true
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}

func (c *Connector) Discover(ctx context.Context, conn *ticketsync.Connection, secrets map[string]string, client *http.Client) (ticketsync.Discovery, error) {
	api := newClient(conn.URL, secrets["api_token"], client)
	out := ticketsync.Discovery{
		Groups:     []ticketsync.DiscoveryOption{},
		States:     []ticketsync.DiscoveryOption{},
		Priorities: []ticketsync.DiscoveryOption{},
		Agents:     []ticketsync.DiscoveryOption{},
	}
	var groups []zGroup
	if err := api.doJSON(ctx, http.MethodGet, "/api/v1/groups", nil, &groups); err != nil {
		return out, err
	}
	for _, g := range groups {
		out.Groups = append(out.Groups, ticketsync.DiscoveryOption{ID: strconv.FormatInt(g.ID, 10), Name: g.Name})
	}
	var states []zState
	if err := api.doJSON(ctx, http.MethodGet, "/api/v1/ticket_states", nil, &states); err != nil {
		return out, err
	}
	for _, st := range states {
		out.States = append(out.States, ticketsync.DiscoveryOption{ID: strconv.FormatInt(st.ID, 10), Name: st.Name})
	}
	var prios []zPriority
	if err := api.doJSON(ctx, http.MethodGet, "/api/v1/ticket_priorities", nil, &prios); err != nil {
		return out, err
	}
	for _, p := range prios {
		out.Priorities = append(out.Priorities, ticketsync.DiscoveryOption{ID: strconv.FormatInt(p.ID, 10), Name: p.Name})
	}

	// Best-effort agent list (requires admin.user or user listing access).
	var roles []zRole
	agentRoleID := 0
	if err := api.doJSON(ctx, http.MethodGet, "/api/v1/roles", nil, &roles); err == nil {
		for _, r := range roles {
			if strings.EqualFold(r.Name, "Agent") {
				agentRoleID = r.ID
				break
			}
		}
	}
	var users []zUser
	if err := api.doJSON(ctx, http.MethodGet, "/api/v1/users?per_page=100", nil, &users); err != nil {
		out.Warning = "Could not list agents from Zammad; enter assignee emails manually if needed."
		return out, nil
	}
	for _, u := range users {
		if !u.Active || u.ID == unassignedUID {
			continue
		}
		if agentRoleID != 0 {
			isAgent := false
			for _, rid := range u.RoleIDs {
				if rid == agentRoleID {
					isAgent = true
					break
				}
			}
			if !isAgent {
				continue
			}
		}
		out.Agents = append(out.Agents, ticketsync.DiscoveryOption{
			ID:    strconv.FormatInt(u.ID, 10),
			Name:  u.displayName(),
			Email: u.identifier(),
		})
	}
	return out, nil
}

func (a *apiClient) resolveAgentID(ctx context.Context, emailOrLogin string) (int64, string, error) {
	emailOrLogin = strings.TrimSpace(emailOrLogin)
	if emailOrLogin == "" {
		return 0, "", nil
	}
	var found []zUser
	q := url.QueryEscape(emailOrLogin)
	if err := a.doJSON(ctx, http.MethodGet, "/api/v1/users/search?query="+q+"&limit=10", nil, &found); err != nil {
		return 0, "", err
	}
	for _, u := range found {
		if u.ID == unassignedUID || !u.Active {
			continue
		}
		if strings.EqualFold(u.Email, emailOrLogin) || strings.EqualFold(u.Login, emailOrLogin) {
			return u.ID, u.identifier(), nil
		}
	}
	return 0, "", nil
}

func (a *apiClient) loadRefs(ctx context.Context) (states map[int64]string, prios map[int64]string, groups map[int64]string, err error) {
	states = map[int64]string{}
	prios = map[int64]string{}
	groups = map[int64]string{}
	var st []zState
	if err = a.doJSON(ctx, http.MethodGet, "/api/v1/ticket_states", nil, &st); err != nil {
		return
	}
	for _, s := range st {
		states[s.ID] = s.Name
	}
	var pr []zPriority
	if err = a.doJSON(ctx, http.MethodGet, "/api/v1/ticket_priorities", nil, &pr); err != nil {
		return
	}
	for _, p := range pr {
		prios[p.ID] = p.Name
	}
	var gr []zGroup
	if err = a.doJSON(ctx, http.MethodGet, "/api/v1/groups", nil, &gr); err != nil {
		return
	}
	for _, g := range gr {
		groups[g.ID] = g.Name
	}
	return
}

func formatInitialBody(req ticketsync.CreateTicketRequest) string {
	var b strings.Builder
	desc := strings.TrimSpace(req.Description)
	if desc != "" {
		b.WriteString(desc)
		b.WriteString("\n\n")
	}
	b.WriteString("---")
	if req.LocalURL != "" {
		b.WriteString("\nNeoDesk ticket #" + strconv.FormatInt(req.LocalID, 10) + ": " + req.LocalURL)
	} else {
		b.WriteString("\nNeoDesk ticket #" + strconv.FormatInt(req.LocalID, 10))
	}
	if req.DeviceID != "" {
		if req.DeviceName != "" {
			b.WriteString("\nDevice: " + req.DeviceName + " (" + req.DeviceID + ")")
		} else {
			b.WriteString("\nDevice: " + req.DeviceID)
		}
	}
	if req.Reporter != "" {
		b.WriteString("\nReporter: " + req.Reporter)
	}
	if req.Category != "" {
		b.WriteString("\nCategory: " + req.Category)
	}
	return strings.TrimSpace(b.String())
}

func encodeAttachments(atts []ticketsync.AttachmentData) []map[string]any {
	if len(atts) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(atts))
	for _, a := range atts {
		mime := a.Type
		if mime == "" {
			mime = "application/octet-stream"
		}
		out = append(out, map[string]any{
			"filename":  a.Name,
			"data":      base64.StdEncoding.EncodeToString(a.Data),
			"mime-type": mime,
		})
	}
	return out
}

func (c *Connector) CreateTicket(ctx context.Context, cc ticketsync.ClientContext, req ticketsync.CreateTicketRequest) (ticketsync.RemoteTicket, error) {
	api := newClient(cc.Connection.URL, cc.Secrets["api_token"], cc.HTTP)
	group := settingString(cc.Connection.Settings, "group")
	customer := strings.TrimSpace(req.RequesterEmail)
	if customer == "" {
		customer = settingString(cc.Connection.Settings, "default_customer")
	}
	if customer == "" {
		customer = strings.TrimSpace(req.CreatorEmail)
	}

	article := map[string]any{
		"subject":      req.Title,
		"body":         formatInitialBody(req),
		"type":         "note",
		"content_type": "text/plain",
		"internal":     false,
	}
	if encoded := encodeAttachments(req.Attachments); len(encoded) > 0 {
		article["attachments"] = encoded
	}

	payload := map[string]any{
		"title":   req.Title,
		"group":   group,
		"article": article,
	}
	if req.Status != "" {
		payload["state"] = req.Status
	}
	if req.Priority != "" {
		payload["priority"] = req.Priority
	}
	if customer != "" {
		payload["customer_id"] = "guess:" + customer
	} else {
		var me zUser
		if err := api.doJSON(ctx, http.MethodGet, "/api/v1/users/me", nil, &me); err == nil && me.ID > 0 {
			payload["customer_id"] = me.ID
		}
	}
	ownerEmail := ""
	if req.AssigneeEmail != "" {
		if uid, ident, err := api.resolveAgentID(ctx, req.AssigneeEmail); err == nil && uid > 0 {
			payload["owner_id"] = uid
			ownerEmail = ident
		}
	}
	if field := settingString(cc.Connection.Settings, "link_field"); field != "" && req.LocalURL != "" {
		payload[field] = req.LocalURL
	}

	var created zTicket
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/tickets", payload, &created); err != nil {
		return ticketsync.RemoteTicket{}, err
	}
	remoteID := strconv.FormatInt(created.ID, 10)
	rt := ticketsync.RemoteTicket{
		RemoteID:     remoteID,
		RemoteNumber: created.Number,
		RemoteURL:    c.TicketURL(cc.Connection, remoteID),
		State:        req.Status,
		Priority:     req.Priority,
		Owner:        ownerEmail,
		Title:        created.Title,
		UpdatedAt:    created.UpdatedAt,
	}
	if len(created.ArticleIDs) > 0 {
		rt.InitialRemoteCommentID = strconv.FormatInt(created.ArticleIDs[0], 10)
	}
	// Resolve exact initial article & attachment IDs for Layer 2 echo suppression.
	if len(req.Attachments) > 0 || rt.InitialRemoteCommentID == "" {
		var articles []zArticle
		if err := api.doJSON(ctx, http.MethodGet, "/api/v1/ticket_articles/by_ticket/"+remoteID, nil, &articles); err == nil && len(articles) > 0 {
			first := articles[0]
			rt.InitialRemoteCommentID = strconv.FormatInt(first.ID, 10)
			rt.Attachments = matchAttachmentRefs(req.Attachments, first.Attachments)
		}
	}
	// Best-effort tag so Zammad agents can filter synced tickets.
	_ = api.doJSON(ctx, http.MethodPost, "/api/v1/tags/add", map[string]any{
		"item":   "neodesk",
		"object": "Ticket",
		"o_id":   created.ID,
	}, nil)
	return rt, nil
}

func matchAttachmentRefs(local []ticketsync.AttachmentData, remote []zAttachment) []ticketsync.SyncedAttachmentRef {
	if len(local) == 0 || len(remote) == 0 {
		return nil
	}
	used := map[int]bool{}
	var refs []ticketsync.SyncedAttachmentRef
	for _, la := range local {
		for i, ra := range remote {
			if used[i] {
				continue
			}
			if ra.Filename == la.Name || i < len(local) && len(local) == len(remote) {
				used[i] = true
				refs = append(refs, ticketsync.SyncedAttachmentRef{
					LocalID:  la.LocalID,
					RemoteID: strconv.FormatInt(ra.ID, 10),
				})
				break
			}
		}
	}
	return refs
}

func (c *Connector) UpdateTicket(ctx context.Context, cc ticketsync.ClientContext, remoteID string, req ticketsync.UpdateTicketRequest) (ticketsync.RemoteTicketState, error) {
	api := newClient(cc.Connection.URL, cc.Secrets["api_token"], cc.HTTP)
	payload := map[string]any{}
	if req.Title != nil {
		payload["title"] = *req.Title
	}
	if req.Status != nil {
		payload["state"] = *req.Status
	}
	if req.Priority != nil {
		payload["priority"] = *req.Priority
	}
	resolvedOwner := ""
	if req.AssignedTo != nil {
		if *req.AssignedTo == "" {
			payload["owner_id"] = unassignedUID
		} else if req.AssigneeEmail != "" {
			uid, ident, err := api.resolveAgentID(ctx, req.AssigneeEmail)
			if err != nil {
				return ticketsync.RemoteTicketState{}, err
			}
			if uid > 0 {
				payload["owner_id"] = uid
				resolvedOwner = ident
			}
		}
	}
	if len(payload) == 0 {
		return ticketsync.RemoteTicketState{}, nil
	}
	var updated zTicket
	if err := api.doJSON(ctx, http.MethodPut, "/api/v1/tickets/"+url.PathEscape(remoteID), payload, &updated); err != nil {
		return ticketsync.RemoteTicketState{}, err
	}
	out := ticketsync.RemoteTicketState{
		Owner:     resolvedOwner,
		Title:     updated.Title,
		UpdatedAt: updated.UpdatedAt,
	}
	if req.Status != nil {
		out.State = *req.Status
	}
	if req.Priority != nil {
		out.Priority = *req.Priority
	}
	return out, nil
}

func (c *Connector) AddComment(ctx context.Context, cc ticketsync.ClientContext, remoteID string, req ticketsync.AddCommentRequest) (ticketsync.RemoteComment, error) {
	api := newClient(cc.Connection.URL, cc.Secrets["api_token"], cc.HTTP)
	tid, err := strconv.ParseInt(remoteID, 10, 64)
	if err != nil {
		return ticketsync.RemoteComment{}, &ticketsync.ErrPermanent{Message: "invalid Zammad ticket ID"}
	}
	body := req.Body
	if req.Author != "" {
		body = req.Author + ":\n" + body
	}
	payload := map[string]any{
		"ticket_id":    tid,
		"body":         body,
		"content_type": "text/plain",
		"type":         "note",
		"internal":     req.Internal,
	}
	if encoded := encodeAttachments(req.Attachments); len(encoded) > 0 {
		payload["attachments"] = encoded
	}
	var created zArticle
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/ticket_articles", payload, &created); err != nil {
		return ticketsync.RemoteComment{}, err
	}
	return ticketsync.RemoteComment{
		RemoteCommentID: strconv.FormatInt(created.ID, 10),
		Attachments:     matchAttachmentRefs(req.Attachments, created.Attachments),
	}, nil
}

func (c *Connector) AddAttachment(ctx context.Context, cc ticketsync.ClientContext, remoteID string, req ticketsync.AddAttachmentRequest) (ticketsync.RemoteAttachment, error) {
	api := newClient(cc.Connection.URL, cc.Secrets["api_token"], cc.HTTP)
	tid, err := strconv.ParseInt(remoteID, 10, 64)
	if err != nil {
		return ticketsync.RemoteAttachment{}, &ticketsync.ErrPermanent{Message: "invalid Zammad ticket ID"}
	}
	body := "Attached file: " + req.Attachment.Name
	if req.UploadedBy != "" {
		body += " (" + req.UploadedBy + ")"
	}
	payload := map[string]any{
		"ticket_id":    tid,
		"body":         body,
		"content_type": "text/plain",
		"type":         "note",
		"internal":     false,
		"attachments":  encodeAttachments([]ticketsync.AttachmentData{req.Attachment}),
	}
	var created zArticle
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/ticket_articles", payload, &created); err != nil {
		return ticketsync.RemoteAttachment{}, err
	}
	ra := ticketsync.RemoteAttachment{
		RemoteCommentID: strconv.FormatInt(created.ID, 10),
	}
	if len(created.Attachments) > 0 {
		ra.RemoteAttachmentID = strconv.FormatInt(created.Attachments[0].ID, 10)
	}
	return ra, nil
}

func (c *Connector) DownloadAttachment(ctx context.Context, cc ticketsync.ClientContext, remoteTicketID, remoteCommentID, remoteAttachmentID string) (ticketsync.AttachmentData, error) {
	api := newClient(cc.Connection.URL, cc.Secrets["api_token"], cc.HTTP)
	path := fmt.Sprintf("/api/v1/ticket_attachment/%s/%s/%s",
		url.PathEscape(remoteTicketID), url.PathEscape(remoteCommentID), url.PathEscape(remoteAttachmentID))
	data, contentType, err := api.download(ctx, path)
	if err != nil {
		return ticketsync.AttachmentData{}, err
	}
	mt, _, _ := strings.Cut(contentType, ";")
	return ticketsync.AttachmentData{
		RemoteID: remoteAttachmentID,
		Type:     strings.TrimSpace(mt),
		Data:     data,
	}, nil
}

func (c *Connector) PollChanges(ctx context.Context, cc ticketsync.ClientContext, links []ticketsync.Link, since time.Time) ([]ticketsync.RemoteChange, error) {
	api := newClient(cc.Connection.URL, cc.Secrets["api_token"], cc.HTTP)
	importNew := settingBool(cc.Connection.Settings, "import_new", false)
	if len(links) == 0 && !importNew {
		return nil, nil
	}
	states, prios, groups, err := api.loadRefs(ctx)
	if err != nil {
		return nil, err
	}
	targetGroup := settingString(cc.Connection.Settings, "group")
	linkByID := make(map[string]ticketsync.Link, len(links))
	for _, l := range links {
		linkByID[l.RemoteID] = l
	}

	ticketsMap := map[string]zTicket{}
	var recent []zTicket
	if err := api.doJSON(ctx, http.MethodGet, "/api/v1/tickets?per_page=100&sort_by=updated_at&order_by=desc", nil, &recent); err != nil {
		return nil, err
	}
	for _, tk := range recent {
		ticketsMap[strconv.FormatInt(tk.ID, 10)] = tk
	}
	// Ensure any linked ticket outside the newest 100 is still checked.
	for id := range linkByID {
		if _, ok := ticketsMap[id]; ok {
			continue
		}
		var tk zTicket
		if err := api.doJSON(ctx, http.MethodGet, "/api/v1/tickets/"+url.PathEscape(id), nil, &tk); err == nil && tk.ID > 0 {
			ticketsMap[id] = tk
		}
	}

	userCache := map[int64]zUser{}
	lookupUser := func(id int64) zUser {
		if id <= 0 || id == unassignedUID {
			return zUser{}
		}
		if u, ok := userCache[id]; ok {
			return u
		}
		var u zUser
		if err := api.doJSON(ctx, http.MethodGet, "/api/v1/users/"+strconv.FormatInt(id, 10), nil, &u); err == nil {
			userCache[id] = u
		}
		return u
	}

	var out []ticketsync.RemoteChange
	for id, tk := range ticketsMap {
		link, linked := linkByID[id]
		if linked {
			if tk.UpdatedAt != "" && tk.UpdatedAt == link.RemoteUpdatedAt {
				continue
			}
		} else {
			if !importNew {
				continue
			}
			if !strings.EqualFold(groups[tk.GroupID], targetGroup) {
				continue
			}
			if createdAt, err := time.Parse(time.RFC3339Nano, tk.CreatedAt); err == nil && !since.IsZero() && createdAt.Before(since) {
				continue
			}
		}
		var articles []zArticle
		if err := api.doJSON(ctx, http.MethodGet, "/api/v1/ticket_articles/by_ticket/"+url.PathEscape(id), nil, &articles); err != nil {
			return nil, err
		}
		ch := ticketsync.RemoteChange{
			RemoteID:     id,
			RemoteNumber: tk.Number,
			RemoteURL:    c.TicketURL(cc.Connection, id),
			Title:        tk.Title,
			Group:        groups[tk.GroupID],
			State:        states[tk.StateID],
			Priority:     prios[tk.PriorityID],
			UpdatedAt:    tk.UpdatedAt,
			HasState:     states[tk.StateID] != "",
			HasPriority:  prios[tk.PriorityID] != "",
			HasOwner:     true,
			HasTitle:     tk.Title != "",
		}
		if tk.OwnerID > 0 && tk.OwnerID != unassignedUID {
			ch.Owner = lookupUser(tk.OwnerID).identifier()
		}
		if !linked && tk.CustomerID > 0 {
			cu := lookupUser(tk.CustomerID)
			ch.CustomerName = cu.displayName()
			ch.CustomerEmail = cu.Email
		}
		for i, art := range articles {
			body := articlePlainText(art)
			if i == 0 && !linked {
				ch.Description = body
			}
			ch.Comments = append(ch.Comments, toCommentChange(art, body))
		}
		out = append(out, ch)
	}
	return out, nil
}

func articlePlainText(art zArticle) string {
	if strings.Contains(strings.ToLower(art.ContentType), "html") {
		return stripHTML(art.Body)
	}
	return strings.TrimSpace(art.Body)
}

func toCommentChange(art zArticle, body string) ticketsync.RemoteCommentChange {
	author := strings.TrimSpace(art.From)
	if author == "" {
		author = art.createdByName()
	}
	cm := ticketsync.RemoteCommentChange{
		RemoteCommentID: strconv.FormatInt(art.ID, 10),
		Author:          author,
		Body:            body,
		Internal:        art.Internal,
	}
	for _, a := range art.Attachments {
		cm.Attachments = append(cm.Attachments, ticketsync.RemoteAttachmentMeta{
			RemoteID: strconv.FormatInt(a.ID, 10),
			Name:     a.Filename,
			Type:     a.mimeType(),
			Size:     a.sizeBytes(),
		})
	}
	return cm
}
