// Package ticketsync holds the HTTP routes for external ticket system
// synchronization (package console/ticketsync): connection management,
// discovery, testing, manual polling, secret rotation, logs and the
// public HMAC-signed incoming webhook endpoint.
//
// Admin routes require server.config; webhook routes authenticate using
// the connection's HMAC signing secret over exact raw wire bytes.
package ticketsync

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/tickets"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
)

// Permission is required for all admin routes.
const Permission = "server.config"

// maxWebhookBody bounds incoming webhook payloads (2 MiB).
const maxWebhookBody = 2 << 20

type handlers struct {
	d   *kit.Deps
	log *kit.Logger
}

// Register adds all ticket sync routes.
func Register(d *kit.Deps) {
	h := &handlers{d: d, log: d.Log.Child("TICKETSYNC")}
	r := d.Router
	perm := d.RequirePermission(Permission)
	const base = "/api/integrations/ticket-sync"

	r.Get(base+"/connectors", h.connectors, d.RequireAuth, perm)
	r.Get(base+"/connections", h.list, d.RequireAuth, perm)
	r.Post(base+"/connections", h.create, d.RequireAuth, perm)
	r.Get(base+"/connections/{id}", h.get, d.RequireAuth, perm)
	r.Patch(base+"/connections/{id}", h.update, d.RequireAuth, perm)
	r.Delete(base+"/connections/{id}", h.remove, d.RequireAuth, perm)
	r.Post(base+"/connections/{id}/test", h.test, d.RequireAuth, perm)
	r.Post(base+"/connections/{id}/discover", h.discover, d.RequireAuth, perm)
	r.Post(base+"/connections/{id}/run", h.run, d.RequireAuth, perm)
	r.Post(base+"/connections/{id}/webhook-secret", h.rotateSecret, d.RequireAuth, perm)
	r.Get(base+"/connections/{id}/deliveries", h.deliveries, d.RequireAuth, perm)
	r.Get(base+"/connections/{id}/log", h.logOf, d.RequireAuth, perm)
	r.Post(base+"/connections/{id}/sync-ticket/{ticketId}", h.syncTicket, d.RequireAuth, perm)

	// Public HMAC-signed webhook endpoint (no session, no CSRF; raw wire bytes).
	r.Post(base+"/webhook/{id}", h.webhook)
}

func (h *handlers) svc(w http.ResponseWriter, r *http.Request) (*core.Service, bool) {
	if h.d.TicketSync == nil {
		kit.Fail(w, r, http.StatusServiceUnavailable, kit.T(r, "api_errors.ticket_sync_not_available_server", nil))
		return nil, false
	}
	return h.d.TicketSync, true
}

func (h *handlers) connectors(w http.ResponseWriter, r *http.Request) {
	kit.OK(w, r, map[string]any{"connectors": core.ConnectorKinds()})
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	all, err := s.List(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := make([]core.View, 0, len(all))
	for _, c := range all {
		out = append(out, s.ViewOf(c))
	}
	kit.OK(w, r, map[string]any{"connections": out})
}

func (h *handlers) input(w http.ResponseWriter, r *http.Request) (core.Input, bool) {
	var in core.Input
	raw := middleware.BodyValue(r).Raw()
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.ticket_sync_invalid_body", nil))
		return in, false
	}
	return in, true
}

func label(c *core.Connection) string { return c.Kind + " " + c.ID + " (" + c.Name + ")" }

func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	in, ok := h.input(w, r)
	if !ok {
		return
	}
	by := ""
	if u := kit.User(r); u != nil {
		by = u.Username
	}
	c, secret, err := s.Create(r.Context(), in, by)
	if h.refused(w, r, err) {
		return
	}
	details := label(c)
	if verify, ok := c.Settings["tls_verify"].(bool); ok && !verify {
		details += ": certificate verification off"
	}
	_ = h.d.LogAction(r, "ticket_sync_created", details)
	v := s.ViewOf(c)
	if secret != "" {
		v.WebhookSecret = secret // shown once
	}
	kit.OK(w, r, v)
}

func (h *handlers) connection(w http.ResponseWriter, r *http.Request) (*core.Service, *core.Connection, bool) {
	s, ok := h.svc(w, r)
	if !ok {
		return nil, nil, false
	}
	c, err := s.Get(r.Context(), r.PathValue("id"))
	if h.refused(w, r, err) {
		return nil, nil, false
	}
	return s, c, true
}

func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	if s, c, ok := h.connection(w, r); ok {
		kit.OK(w, r, s.ViewOf(c))
	}
}

func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	in, ok := h.input(w, r)
	if !ok {
		return
	}
	after, changes, err := s.Update(r.Context(), c.ID, in)
	if h.refused(w, r, err) {
		return
	}
	if len(changes) > 0 {
		action := "ticket_sync_changed"
		if len(changes) == 1 && changes[0] == "enabled" {
			action = "ticket_sync_disabled"
			if after.Enabled {
				action = "ticket_sync_enabled"
			}
		}
		_ = h.d.LogAction(r, action, label(after)+": "+strings.Join(changes, ", "))
	}
	kit.OK(w, r, s.ViewOf(after))
}

func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	if _, err := s.Delete(r.Context(), c.ID); h.refused(w, r, err) {
		return
	}
	_ = h.d.LogAction(r, "ticket_sync_deleted", label(c))
	kit.OK(w, r, map[string]any{"deleted": c.ID})
}

func (h *handlers) test(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	res, err := s.Test(r.Context(), c.ID)
	if h.refused(w, r, err) {
		return
	}
	outcome := "ok"
	if !res.OK {
		outcome = "failed"
	}
	_ = h.d.LogAction(r, "ticket_sync_tested", label(c)+": "+outcome)
	kit.OK(w, r, res)
}

func (h *handlers) discover(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	disc, err := s.Discover(r.Context(), c.ID)
	if err != nil {
		var retryErr *core.ErrRetryable
		var permErr *core.ErrPermanent
		switch {
		case errors.As(err, &permErr):
			kit.Fail(w, r, http.StatusBadGateway, permErr.Message)
			return
		case errors.As(err, &retryErr):
			kit.Fail(w, r, http.StatusBadGateway, retryErr.Message)
			return
		default:
			h.refused(w, r, err)
			return
		}
	}
	kit.OK(w, r, disc)
}

func (h *handlers) run(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	res, err := s.SyncNow(r.Context(), c.ID)
	if errors.Is(err, core.ErrBusy) {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.ticket_sync_busy", nil), "busy")
		return
	}
	_ = h.d.LogAction(r, "ticket_sync_run", label(c))
	if err != nil {
		kit.OK(w, r, map[string]any{"ok": false, "error": err.Error(), "result": res})
		return
	}
	kit.OK(w, r, map[string]any{"ok": true, "result": res})
}

func (h *handlers) rotateSecret(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	secret, err := s.RotateWebhookSecret(r.Context(), c.ID)
	if h.refused(w, r, err) {
		return
	}
	_ = h.d.LogAction(r, "ticket_sync_secret_rotated", label(c))
	kit.OK(w, r, map[string]any{"webhook_secret": secret})
}

func (h *handlers) deliveries(w http.ResponseWriter, r *http.Request) {
	_, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	if h.d.Integrations == nil {
		kit.OK(w, r, map[string]any{"deliveries": []any{}})
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ds, err := h.d.Integrations.Deliveries(r.Context(), c.ID, limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"deliveries": ds})
}

func (h *handlers) logOf(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, err := s.Log(r.Context(), c.ID, limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"entries": rows})
}

func (h *handlers) syncTicket(w http.ResponseWriter, r *http.Request) {
	s, c, ok := h.connection(w, r)
	if !ok {
		return
	}
	tid, err := strconv.ParseInt(r.PathValue("ticketId"), 10, 64)
	if err != nil || tid <= 0 {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.ticket_sync_invalid_body", nil))
		return
	}
	readable, err := tickets.MayRead(h.d, r, tid)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !readable {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.ticket_not_found", nil))
		return
	}
	link, err := s.SyncTicket(r.Context(), c.ID, tid)
	outcome := ""
	if err != nil {
		outcome = ", failed"
	}
	_ = h.d.LogAction(r, "ticket_sync_run", label(c)+": ticket #"+strconv.FormatInt(tid, 10)+outcome)
	if err != nil {
		var retryErr *core.ErrRetryable
		var permErr *core.ErrPermanent
		switch {
		case errors.As(err, &permErr):
			kit.Fail(w, r, http.StatusBadGateway, permErr.Message)
			return
		case errors.As(err, &retryErr):
			kit.Fail(w, r, http.StatusBadGateway, retryErr.Message)
			return
		default:
			h.refused(w, r, err)
			return
		}
	}
	kit.OK(w, r, link)
}

func (h *handlers) webhook(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			kit.Fail(w, r, http.StatusRequestEntityTooLarge, kit.T(r, "api_errors.input_too_large", kit.Vars("size", "2 MB")))
			return
		}
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_request_body", nil))
		return
	}
	res, err := s.HandleWebhook(r.Context(), r.PathValue("id"), core.WebhookRequest{
		Headers: r.Header,
		RawBody: body,
	})
	if errors.Is(err, core.ErrWebhookUnauthorized) {
		kit.Fail(w, r, http.StatusUnauthorized, "unauthorized")
		return
	}
	if bad, ok := core.IsInvalid(err); ok {
		kit.Fail(w, r, http.StatusBadRequest, bad.Message)
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	kit.OK(w, r, res)
}

func (h *handlers) refused(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	if bad, ok := core.IsInvalid(err); ok {
		kit.FailCode(w, r, http.StatusBadRequest, bad.Message, "invalid_"+bad.Field)
		return true
	}
	if errors.Is(err, core.ErrNotFound) {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.ticket_sync_not_found", nil))
		return true
	}
	if errors.Is(err, integrations.ErrNoKey) {
		kit.Fail(w, r, http.StatusServiceUnavailable, kit.T(r, "api_errors.server_cannot_store_secrets_key_file", nil))
		return true
	}
	h.fail(w, r, err)
	return true
}

func (h *handlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	h.log.Error("Ticket sync error:", err)
	kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "errors.server_error", nil))
}
