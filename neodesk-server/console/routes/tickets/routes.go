// Package tickets holds the helpdesk routes under /api/tickets: tickets,
// their comments and their attachments.
//
// Reading needs the permission device.view, changing a ticket or
// commenting on it device.edit. A viewer sees the tickets assigned to it,
// and an account whose device scope is limited the tickets of the devices
// in its scope and the tickets of no device (mayRead), with their
// comments and attachments. Internal comments are for accounts with
// device.edit.
//
// The routes for devices under /api/tickets/nd take a device token
// instead of a session (device.go). A ticket the computer opened has the
// source "device"; when staff answer it in public or change its status,
// the computer's chat socket gets the frame ticket.updated (Push).
package tickets

import (
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

type handlers struct {
	d   *kit.Deps
	db  *store.DB
	log *kit.Logger
	// uploads is the folder of the attachment files.
	uploads string
	now     func() time.Time
	// random fills b with random bytes, for the names of stored files.
	random func(b []byte) (int, error)
	// push sends a frame to the chat sockets of a computer; nil sends
	// nothing
	push Push
}

// Push sends a frame of the chat (the type and its fields) to the chat
// sockets of version 2 a device has open (chat.Hub.ToDevice).
type Push func(device, typ string, fields map[string]any)

// Register adds the group's routes below the mount (/api/tickets). push
// reaches the computers' chat sockets.
func Register(d *kit.Deps, push Push) {
	h := newHandlers(d)
	h.push = push
	register(d, h)
}

func register(d *kit.Deps, h *handlers) {
	r := d.Router
	canRead := d.RequirePermission("device.view")
	canWrite := d.RequirePermission("device.edit")
	upload, files := d.Limits.Upload.Middleware, d.Limits.FileAccess.Middleware
	id, aid, cid := kit.Digits("id"), kit.Digits("aid"), kit.Digits("cid")
	attachmentBody := middleware.AttachmentBody(func(w http.ResponseWriter, r *http.Request, status int, err error) {
		d.WebUI.ServerError(w, r, err, status)
	})

	r.Get("/", h.list, requireAuth, canRead)
	r.Get("/stats", h.stats, requireAuth, canRead)
	r.Post("/", h.create, upload, requireAuth, canWrite)
	r.Get("/{id}", h.get, id, requireAuth, canRead)
	r.Patch("/{id}", h.update, id, requireAuth, canWrite)
	r.Delete("/{id}", h.remove, id, upload, requireAuth, canWrite)
	r.Post("/{id}/reopen", h.reopen, id, requireAuth, canWrite)
	r.Post("/{id}/comments", h.addComment, id, upload, requireAuth, canWrite)
	r.Get("/{id}/comments", h.comments, id, requireAuth, canRead)
	r.Patch("/{id}/comments/{cid}", h.editComment, id, cid, upload, requireAuth, canWrite)
	r.Delete("/{id}/comments/{cid}", h.deleteComment, id, cid, upload, requireAuth, canWrite)
	// The body of an upload is read by this route, after the checks: up
	// to AttachmentBodyLimit of JSON for a file of 25 MB
	r.Post("/{id}/attachments", h.attach, id, upload, requireAuth, canWrite, attachmentBody)
	r.Get("/{id}/attachments", h.attachments, id, files, requireAuth, canRead)
	r.Get("/attachments/{aid}", h.download, aid, files, requireAuth, canRead)

	// The computer's routes. Opening a ticket and replying read their body
	// after the token check, up to AttachmentBodyLimit for 25 MB of files
	device := d.RequireDeviceToken
	r.Post("/nd", h.createFromAgent, upload, device, attachmentBody)
	r.Get("/nd", h.listForAgent, device)
	r.Get("/nd/{id}", h.getForAgent, id, device)
	r.Post("/nd/{id}/comments", h.commentFromAgent, id, upload, device, attachmentBody)
	r.Get("/nd/{id}/attachments/{aid}", h.downloadForAgent, id, aid, files, device)
	r.Post("/nd/{id}/read", h.readForAgent, id, device)
}

// failure is the group's error answer: {"error":"..."}.
type failure struct {
	Error string `json:"error"`
}

func fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	kit.JSON(w, r, status, failure{Error: message})
}

// serverError answers what every route's catch block answered.
func (h *handlers) serverError(w http.ResponseWriter, r *http.Request, what string, err error) {
	h.log.Error(what+":", err)
	fail(w, r, http.StatusInternalServerError, "Internal server error")
}

type done struct {
	Success bool `json:"success"`
}

// requireAuth lets a signed-in account through and answers 401 otherwise.
func requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if kit.User(r) == nil {
			fail(w, r, http.StatusUnauthorized, "Authentication required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// The values a ticket's status, priority and category can have.
var (
	validStatuses   = []string{"open", "in_progress", "resolved", "closed"}
	validPriorities = []string{"low", "medium", "high", "critical"}
	validCategories = []string{"general", "hardware", "software", "network", "access", "other"}
)

// oneOf reports whether v is one of the texts.
func oneOf(v jsbind.Value, texts []string) bool {
	if !v.IsString() {
		return false
	}
	for _, text := range texts {
		if v.Str() == text {
			return true
		}
	}
	return false
}

// slaHours is the time a ticket of each priority may take.
var slaHours = map[string]int{"critical": 4, "high": 8, "medium": 24, "low": 72}

// slaDue is the time a ticket of the priority is due, as the text the
// route stored: the hours are added to the clock reading in the server's
// time zone, and the result is written in UTC with milliseconds.
func (h *handlers) slaDue(priority string) string {
	hours, known := slaHours[priority]
	if !known {
		hours = slaHours["medium"]
	}
	zone := serverzone.Location()
	now := h.now().In(zone)
	due := time.Date(now.Year(), now.Month(), now.Day(), now.Hour()+hours, now.Minute(), now.Second(), now.Nanosecond(), zone)
	return httpx.ISOTime(due)
}

// maxTitle is the longest title a ticket takes from the console, in
// characters as the form counts them (its field holds 200, as a mail's
// title does).
const maxTitle = 200

// maxID is the largest id an id column holds: SERIAL on PostgreSQL.
const maxID = 1<<31 - 1

// ticketID is +req.params[name]: the digits of the path as a number. ok is
// false for a number beyond maxID, which names no row on either database.
func ticketID(r *http.Request, name string) (id jsbind.Value, ok bool) {
	n := jsbind.ParseNumber(r.PathValue(name))
	if n > maxID {
		return jsbind.Undefined, false
	}
	return jsbind.Number(n), true
}

// ticketOf reads the ticket the address names; nil when there is none
// or the account may not read it.
func (h *handlers) ticketOf(r *http.Request) (*ticket, error) {
	id, ok := ticketID(r, "id")
	if !ok {
		return nil, nil
	}
	return h.readable(r, id)
}

// readable is the ticket with the id when the account may read it, nil
// when there is none or it may not.
func (h *handlers) readable(r *http.Request, id jsbind.Value) (*ticket, error) {
	t, err := ticketByID(r.Context(), h.db, id)
	if err != nil || t == nil {
		return nil, err
	}
	reach, err := h.reach(r)
	if err != nil || !mayRead(r, reach, t) {
		return nil, err
	}
	return t, nil
}

// deviceScope is the device scope of the request's account, nil when it
// sees every device: whether there is a limit is decided first, and only
// for an account that has one is the scope read over every device of the
// device layer, deleted ones included.
func (h *handlers) deviceScope(r *http.Request) (*access.DeviceScope, error) {
	ctx := r.Context()
	return h.d.DeviceGroups.LimitedScope(ctx, kit.User(r), func() []*goapi.Object {
		return h.d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{IncludeDeleted: true})
	})
}

// reach is which tickets the request's account reads by their device.
func (h *handlers) reach(r *http.Request) (access.TicketReach, error) {
	scope, err := h.deviceScope(r)
	if err != nil {
		return access.TicketReach{}, err
	}
	return h.d.Access.TicketReach(r.Context(), scope, kit.User(r).Username)
}

// mayRead reports whether the account may read the ticket, its comments
// and its attachments, and change it: a viewer only the tickets assigned
// to it, an account whose device scope is limited only the tickets of a
// device in its scope and, as the setting says, those of no device
// (access.TicketReach).
func mayRead(r *http.Request, reach access.TicketReach, t *ticket) bool {
	user := kit.User(r)
	if user.Role == "viewer" && (!t.AssignedTo.Valid || t.AssignedTo.String != user.Username) {
		return false
	}
	return reach.Reads(t.DeviceID.String, t.AssignedTo.String, t.Source, t.CreatedBy)
}

// deviceInScope reports whether the device a ticket is written for is in
// the scope: no device ("" or null) always is.
func deviceInScope(scope *access.DeviceScope, device string) bool {
	return device == "" || scope.Has(device)
}

// number is `${n}` for a row id.
func number(id jsbind.Cell) string { return id.Value().ToString() }

// audit writes an audit log entry for the signed-in account. A failure
// is ignored.
func (h *handlers) audit(r *http.Request, action, details string) {
	_ = h.d.Audit.Write(r.Context(), kit.User(r).ID, action, details, kit.ClientIP(r))
}

type ticketList struct {
	Tickets []ticket `json:"tickets"`
	Total   int      `json:"total"`
}

// filterKeys are the query parameters that filter the list, each on the
// column of its name.
var filterKeys = []string{"status", "priority", "category", "assigned_to", "device_id", "source"}

// list answers GET /api/tickets?status=&priority=&category=&assigned_to=
// &device_id=&source=&search=. source=device lists the tickets the
// computers opened. A viewer gets the tickets assigned to it, whatever
// assigned_to says, and an account whose device scope is limited those it
// may read (mayRead). A filter is one text: given twice, in
// brackets or as an object it is refused.
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	user := kit.User(r)
	var filters []filter
	for _, key := range filterKeys {
		value := jsbind.Query(r.URL.RawQuery, key)
		if key == "assigned_to" && user.Role == "viewer" {
			value = jsbind.String(user.Username)
		}
		if !value.IsUndefined() && !value.IsString() {
			fail(w, r, http.StatusBadRequest, "Invalid "+key)
			return
		}
		if value.Truthy() {
			filters = append(filters, filter{key, value})
		}
	}
	search := jsbind.Query(r.URL.RawQuery, "search")
	if !search.Truthy() {
		search = jsbind.Undefined
	}
	reach, err := h.reach(r)
	if err != nil {
		h.serverError(w, r, "List error", err)
		return
	}
	tickets, err := listTickets(r.Context(), h.db, filters, search, reach)
	if err != nil {
		h.serverError(w, r, "List error", err)
		return
	}
	all := make([]*ticket, len(tickets))
	for i := range tickets {
		all[i] = &tickets[i]
	}
	nameDevices(r.Context(), h.db, all...)
	kit.JSON(w, r, http.StatusOK, ticketList{Tickets: tickets, Total: len(tickets)})
}

// stats answers GET /api/tickets/stats over the tickets the account may
// read (mayRead).
func (h *handlers) stats(w http.ResponseWriter, r *http.Request) {
	assignee := jsbind.Undefined
	if user := kit.User(r); user.Role == "viewer" {
		assignee = jsbind.String(user.Username)
	}
	reach, err := h.reach(r)
	if err != nil {
		h.serverError(w, r, "Stats error", err)
		return
	}
	stats, err := countTickets(r.Context(), h.db, assignee, reach)
	if err != nil {
		h.serverError(w, r, "Stats error", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, stats)
}

// text reads a body member that has to be text with something in it, a
// title or a comment: the trimmed text, and whether there is one. A value
// that is no text has none.
func text(v jsbind.Value) (trimmed string, ok bool) {
	if !v.IsString() {
		return "", false
	}
	trimmed = jsbind.Trim(v.Str())
	return trimmed, trimmed != ""
}

// optionalText reports whether a body member is text, null or missing.
func optionalText(v jsbind.Value) bool {
	return v.IsString() || v.IsNull() || v.IsUndefined()
}

type created struct {
	Success bool          `json:"success"`
	Ticket  createdTicket `json:"ticket"`
}

type createdTicket struct {
	ID    jsbind.Cell `json:"id"`
	Title string      `json:"title"`
}

// create answers POST /api/tickets with the body
// {title, description?, priority?, category?, device_id?, assigned_to?}.
func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	rawTitle := jsbind.Of(body.Get("title"))
	title, ok := text(rawTitle)
	if !ok {
		fail(w, r, http.StatusBadRequest, "Title is required")
		return
	}
	if utf16Length(title) > maxTitle {
		fail(w, r, http.StatusBadRequest, "Title is too long")
		return
	}
	priority, category := jsbind.Of(body.Get("priority")), jsbind.Of(body.Get("category"))
	if priority.Truthy() && !oneOf(priority, validPriorities) {
		fail(w, r, http.StatusBadRequest, "Invalid priority. Valid: "+strings.Join(validPriorities, ", "))
		return
	}
	if category.Truthy() && !oneOf(category, validCategories) {
		fail(w, r, http.StatusBadRequest, "Invalid category. Valid: "+strings.Join(validCategories, ", "))
		return
	}
	if !h.textMembers(w, r, "description", "device_id", "assigned_to") || !h.assigneeKnown(w, r, jsbind.Of(body.Get("assigned_to"))) {
		return
	}
	device := jsbind.Of(body.Get("device_id"))
	if device.IsString() && utf16Length(jsbind.Trim(device.Str())) > 64 {
		fail(w, r, http.StatusBadRequest, "Invalid device_id")
		return
	}
	if !h.deviceAllowed(w, r, device) {
		return
	}
	user := kit.User(r)
	effective := priority.Or(jsbind.String("medium"))
	id, err := createTicket(r.Context(), h.db, newTicket{
		Title:       jsbind.String(title),
		Description: jsbind.Of(body.Get("description")).Or(jsbind.String("")),
		Priority:    effective,
		Category:    category.Or(jsbind.String("general")),
		DeviceID:    deviceValue(device),
		CreatedBy:   jsbind.String(user.Username),
		AssignedTo:  jsbind.Of(body.Get("assigned_to")).Or(jsbind.Null),
		SLADueAt:    jsbind.String(h.slaDue(effective.Str())),
	})
	if err != nil {
		h.serverError(w, r, "Create error", err)
		return
	}
	h.audit(kit.ForDevice(r, deviceText(device)), "ticket_created", "Ticket #"+number(id)+": "+rawTitle.Str())
	h.emit(r, integrations.TicketCreated, id.Value(), originConsole, nil)
	h.log.Info("#" + number(id) + " created by " + user.Username + ": " + rawTitle.Str())
	kit.JSON(w, r, http.StatusCreated, created{Success: true, Ticket: createdTicket{ID: id, Title: title}})
}

// deviceAllowed checks the device a ticket is written for: none, or one
// in the account's device scope. It answers 403 for another and 500 for a
// failed scope check, and then reports false.
func (h *handlers) deviceAllowed(w http.ResponseWriter, r *http.Request, device jsbind.Value) bool {
	if !device.IsString() {
		return true
	}
	scope, err := h.deviceScope(r)
	if err != nil {
		h.serverError(w, r, "Device scope error", err)
		return false
	}
	if !deviceInScope(scope, jsbind.Trim(device.Str())) {
		fail(w, r, http.StatusForbidden, "Device is outside your device scope")
		return false
	}
	return true
}

// deviceText is deviceValue as text, "" for none.
func deviceText(v jsbind.Value) string {
	if v = deviceValue(v); v.IsString() {
		return v.Str()
	}
	return ""
}

// deviceValue is the device a ticket is about as it is stored: the id
// without the white space around it, null for none or an empty one.
func deviceValue(v jsbind.Value) jsbind.Value {
	if !v.IsString() {
		return jsbind.Null
	}
	if trimmed := jsbind.Trim(v.Str()); trimmed != "" {
		return jsbind.String(trimmed)
	}
	return jsbind.Null
}

// assigneeKnown checks the account a ticket is assigned to: none (missing,
// null or empty) or the username of an account. It answers 400 for a name
// no account has and 500 for a failed lookup, and then reports false.
func (h *handlers) assigneeKnown(w http.ResponseWriter, r *http.Request, v jsbind.Value) bool {
	if !v.IsString() || v.Str() == "" {
		return true
	}
	var n int
	if err := h.db.QueryRow(r.Context(), `SELECT COUNT(*) FROM users WHERE username = ?`, v.Str()).Scan(&n); err != nil {
		h.serverError(w, r, "Assignee lookup error", err)
		return false
	}
	if n == 0 {
		fail(w, r, http.StatusBadRequest, "Invalid assigned_to")
		return false
	}
	return true
}

// textMembers checks that the members of the body are text, null or
// missing, and answers 400 naming the first that is not.
func (h *handlers) textMembers(w http.ResponseWriter, r *http.Request, members ...string) bool {
	for _, member := range members {
		if !optionalText(jsbind.Of(kit.Body(r).Get(member))) {
			fail(w, r, http.StatusBadRequest, "Invalid "+member)
			return false
		}
	}
	return true
}

// dueTime reads the time a ticket is due as the route stores it: an RFC
// 3339 time, written in UTC with milliseconds.
func dueTime(v jsbind.Value) (string, bool) {
	if !v.IsString() {
		return "", false
	}
	t, err := time.Parse(time.RFC3339Nano, v.Str())
	if err != nil {
		return "", false
	}
	return httpx.ISOTime(t), true
}

type ticketDetail struct {
	ticket
	Comments      []comment                 `json:"comments"`
	Attachments   []attachment              `json:"attachments"`
	ExternalLinks []ticketsync.ExternalLink `json:"external_links,omitempty"`
}

// visible drops the internal comments for an account without
// device.edit.
func visible(r *http.Request, comments []comment) []comment {
	if kit.HasPermission(r, "device.edit") {
		return comments
	}
	shown := []comment{}
	for _, c := range comments {
		if !c.IsInternal.True() {
			shown = append(shown, c)
		}
	}
	return shown
}

// get answers GET /api/tickets/{id}: the ticket with its comments and
// attachments.
func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	t, err := h.ticketOf(r)
	if err == nil && t == nil {
		fail(w, r, http.StatusNotFound, "Ticket not found")
		return
	}
	var comments []comment
	var attachments []attachment
	if err == nil {
		comments, err = ticketComments(r.Context(), h.db, t.id())
	}
	if err == nil {
		attachments, err = ticketAttachments(r.Context(), h.db, t.id())
	}
	if err != nil {
		h.serverError(w, r, "Detail error", err)
		return
	}
	nameDevices(r.Context(), h.db, t)
	var links []ticketsync.ExternalLink
	if h.d.TicketSync != nil {
		if got, lerr := h.d.TicketSync.LinksForTicket(r.Context(), idOf(t.ID)); lerr == nil && len(got) > 0 {
			links = got
		}
	}
	kit.JSON(w, r, http.StatusOK, ticketDetail{ticket: *t, Comments: visible(r, comments), Attachments: attachments, ExternalLinks: links})
}

// update answers PATCH /api/tickets/{id}: every member of the body that
// names one of title, description, status, priority, category,
// assigned_to, sla_due_at and device_id is written, each checked: the
// title is text that is not empty, description is text or null,
// assigned_to is the username of an account, empty or null, status,
// priority and category are each one of the known ones, device_id is a
// device id, empty or null, and sla_due_at a time or null.
func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	t, err := h.ticketOf(r)
	if err != nil {
		h.serverError(w, r, "Update error", err)
		return
	}
	if t == nil {
		fail(w, r, http.StatusNotFound, "Ticket not found")
		return
	}
	body := kit.Body(r)
	status, priority, deviceID := jsbind.Of(body.Get("status")), jsbind.Of(body.Get("priority")), jsbind.Of(body.Get("device_id"))
	if body.Has("status") && !oneOf(status, validStatuses) {
		fail(w, r, http.StatusBadRequest, "Invalid status. Valid: "+strings.Join(validStatuses, ", "))
		return
	}
	if body.Has("priority") && !oneOf(priority, validPriorities) {
		fail(w, r, http.StatusBadRequest, "Invalid priority. Valid: "+strings.Join(validPriorities, ", "))
		return
	}
	// The device a ticket is about: a device id, or empty or null for none
	if !deviceID.IsUndefined() && !deviceID.IsNull() && (!deviceID.IsString() || utf16Length(jsbind.Trim(deviceID.Str())) > 64) {
		fail(w, r, http.StatusBadRequest, "Invalid device_id")
		return
	}
	// A ticket keeps a title
	if title, ok := text(jsbind.Of(body.Get("title"))); body.Has("title") && !ok {
		fail(w, r, http.StatusBadRequest, "Title is required")
		return
	} else if utf16Length(title) > maxTitle {
		fail(w, r, http.StatusBadRequest, "Title is too long")
		return
	}
	if !h.textMembers(w, r, "description", "assigned_to") || !h.assigneeKnown(w, r, jsbind.Of(body.Get("assigned_to"))) {
		return
	}
	if !h.deviceAllowed(w, r, deviceID) {
		return
	}
	if body.Has("category") && !oneOf(jsbind.Of(body.Get("category")), validCategories) {
		fail(w, r, http.StatusBadRequest, "Invalid category. Valid: "+strings.Join(validCategories, ", "))
		return
	}
	// The time a ticket is due, or null for none
	if due := jsbind.Of(body.Get("sla_due_at")); body.Has("sla_due_at") && !due.IsNull() {
		if _, ok := dueTime(due); !ok {
			fail(w, r, http.StatusBadRequest, "Invalid sla_due_at")
			return
		}
	}

	// A new status of open or in progress on a resolved or closed ticket
	// opens it again, as POST /reopen does
	reopening := body.Has("status") && closedStatus(t.Status.String) && !closedStatus(status.Str())
	if reopening {
		if reopening, err = reopenTicket(r.Context(), h.db, t.id(), status.Str(), h.slaDue(t.Priority.String), httpx.ISOTime(h.now())); err != nil {
			h.serverError(w, r, "Update error", err)
			return
		}
	}

	var changes []change
	for _, column := range []string{"title", "description", "status", "priority", "category", "assigned_to", "sla_due_at", "device_id"} {
		if !body.Has(column) {
			continue
		}
		value := jsbind.Of(body.Get(column))
		switch column {
		case "title":
			value = jsbind.String(jsbind.Trim(value.Str()))
		case "sla_due_at":
			if due, ok := dueTime(value); ok {
				value = jsbind.String(due)
			}
		case "device_id":
			value = deviceValue(value)
		}
		changes = append(changes, change{column, value})
	}
	if err := updateTicket(r.Context(), h.db, t.id(), changes); err != nil {
		h.serverError(w, r, "Update error", err)
		return
	}
	// A computer hears of a new status of the ticket it opened
	if status := jsbind.Of(body.Get("status")); body.Has("status") && t.fromDevice() && status.Str() != t.Status.String {
		h.tellDevice(r, t, status.Str())
	}
	columns := make([]string, len(changes))
	var others []string
	for i, c := range changes {
		columns[i] = c.column
		if c.column != "status" {
			others = append(others, c.column)
		}
	}
	extra := map[string]any{"changed": columns, "previous_status": t.Status.String}
	if reopening {
		// The reopening has its own entry; the other columns, if any, keep
		// theirs
		h.audit(kit.ForDevice(r, t.DeviceID.String), "ticket_reopened", reopenedDetails(t))
		if len(others) > 0 {
			h.audit(kit.ForDevice(r, t.DeviceID.String), "ticket_updated", "Ticket #"+number(t.ID)+" updated: "+strings.Join(others, ", "))
		}
		extra["reopened"] = true
	} else {
		h.audit(kit.ForDevice(r, t.DeviceID.String), "ticket_updated", "Ticket #"+number(t.ID)+" updated: "+strings.Join(columns, ", "))
	}
	newStatus := t.Status.String
	if body.Has("status") {
		newStatus = jsbind.Of(body.Get("status")).Str()
	}
	h.emit(r, statusEvent(t.Status.String, newStatus), t.id(), originConsole, extra)
	h.log.Info("#" + number(t.ID) + " updated by " + kit.User(r).Username)
	kit.JSON(w, r, http.StatusOK, done{Success: true})
}

// reopen answers POST /api/tickets/{id}/reopen: a resolved or closed
// ticket is open again, without the times it was resolved and closed.
// 409 for a ticket that is open or in progress.
func (h *handlers) reopen(w http.ResponseWriter, r *http.Request) {
	t, err := h.ticketOf(r)
	if err != nil {
		h.serverError(w, r, "Reopen error", err)
		return
	}
	if t == nil {
		fail(w, r, http.StatusNotFound, "Ticket not found")
		return
	}
	reopened := false
	if closedStatus(t.Status.String) {
		if reopened, err = reopenTicket(r.Context(), h.db, t.id(), "open", h.slaDue(t.Priority.String), httpx.ISOTime(h.now())); err != nil {
			h.serverError(w, r, "Reopen error", err)
			return
		}
	}
	if !reopened {
		fail(w, r, http.StatusConflict, "Ticket is not resolved or closed")
		return
	}
	if t.fromDevice() {
		h.tellDevice(r, t, "open")
	}
	h.audit(kit.ForDevice(r, t.DeviceID.String), "ticket_reopened", reopenedDetails(t))
	h.emit(r, integrations.TicketChanged, t.id(), originConsole, map[string]any{"changed": []string{"status"}, "previous_status": t.Status.String, "reopened": true})
	h.log.Info("#" + number(t.ID) + " reopened by " + kit.User(r).Username)
	kit.JSON(w, r, http.StatusOK, done{Success: true})
}

// reopenedDetails is the audit text of a ticket opened again; t is the
// ticket as it was before.
func reopenedDetails(t *ticket) string {
	return "Ticket #" + number(t.ID) + " reopened (was " + t.Status.String + ")"
}

// utf16Length is s.length in JavaScript: the number of UTF-16 units.
func utf16Length(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xFFFF {
			n++
		}
	}
	return n
}

// remove answers DELETE /api/tickets/{id}: the ticket goes with its
// comments, its attachments and their files.
func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	t, err := h.ticketOf(r)
	if err == nil && t == nil {
		fail(w, r, http.StatusNotFound, "Ticket not found")
		return
	}
	var attachments []attachment
	if err == nil {
		attachments, err = ticketAttachments(r.Context(), h.db, t.id())
	}
	if err == nil {
		err = deleteTicket(r.Context(), h.db, t.id())
	}
	if err != nil {
		h.serverError(w, r, "Delete error", err)
		return
	}
	for _, a := range attachments {
		h.removeFile(a.StoragePath)
	}
	if h.d.TicketSync != nil {
		h.d.TicketSync.ForgetTicket(r.Context(), idOf(t.ID))
	}
	h.audit(kit.ForDevice(r, t.DeviceID.String), "ticket_deleted", "Ticket #"+number(t.ID)+": "+t.Title)
	h.log.Info("#" + number(t.ID) + " deleted by " + kit.User(r).Username)
	kit.JSON(w, r, http.StatusOK, done{Success: true})
}

// uploadsDir is the folder of the attachment files: data/attachments in
// the console's folder, where they always were. A console that has no
// such folder keeps them in its data folder.
func uploadsDir(cfg *config.Config) string {
	if cfg.ConsoleDir != "" {
		return filepath.Join(cfg.ConsoleDir, "data", "attachments")
	}
	return filepath.Join(cfg.DataDir, "attachments")
}

func newHandlers(d *kit.Deps) *handlers {
	h := &handlers{
		d:       d,
		db:      d.Store,
		log:     d.Log.Child("Tickets"),
		uploads: uploadsDir(d.Config),
		now:     time.Now,
		random:  randomBytes,
	}
	h.makeUploads()
	return h
}
