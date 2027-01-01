// Package mailintake holds the routes of the mail intake (package
// console/mailintake): the mailboxes the server reads to open tickets
// from mails, the connection test, a poll on request and the log of the
// mails read and sent. Every route needs server.config, like the other
// integrations, and every change writes an audit entry. The password is
// answered masked; the mask sent back keeps the stored one.
//
//	GET    /api/integrations/mail-intake/mailboxes
//	POST   /api/integrations/mail-intake/mailboxes             {name, address, host, port, security, tls_verify, username, password, folder, enabled, confirm, priority, category}
//	GET    /api/integrations/mail-intake/mailboxes/{id}
//	PATCH  /api/integrations/mail-intake/mailboxes/{id}        the fields to change
//	DELETE /api/integrations/mail-intake/mailboxes/{id}
//	POST   /api/integrations/mail-intake/mailboxes/{id}/test   connects, signs in and opens the folder
//	POST   /api/integrations/mail-intake/mailboxes/{id}/run    reads the new mails now
//	GET    /api/integrations/mail-intake/mailboxes/{id}/log?limit=100
package mailintake

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/mailintake"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

// Permission is what every route needs.
const Permission = "server.config"

type handlers struct {
	d   *kit.Deps
	log *kit.Logger
}

// Register adds the routes.
func Register(d *kit.Deps) {
	h := &handlers{d: d, log: d.Log.Child("MAILINTAKE")}
	r := d.Router
	perm := d.RequirePermission(Permission)
	const base = "/api/integrations/mail-intake/mailboxes"
	r.Get(base, h.list, d.RequireAuth, perm)
	r.Post(base, h.create, d.RequireAuth, perm)
	r.Get(base+"/{id}", h.get, d.RequireAuth, perm)
	r.Patch(base+"/{id}", h.update, d.RequireAuth, perm)
	r.Delete(base+"/{id}", h.remove, d.RequireAuth, perm)
	r.Post(base+"/{id}/test", h.test, d.RequireAuth, perm)
	r.Post(base+"/{id}/run", h.run, d.RequireAuth, perm)
	r.Get(base+"/{id}/log", h.logOf, d.RequireAuth, perm)
}

func (h *handlers) svc(w http.ResponseWriter, r *http.Request) (*core.Service, bool) {
	if h.d.MailIntake == nil {
		kit.Fail(w, r, http.StatusServiceUnavailable, kit.T(r, "api_errors.mail_intake_not_available_server", nil))
		return nil, false
	}
	return h.d.MailIntake, true
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	all, err := s.Mailboxes(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := make([]core.View, 0, len(all))
	for _, m := range all {
		out = append(out, core.ViewOf(m))
	}
	kit.OK(w, r, map[string]any{"mailboxes": out})
}

func (h *handlers) input(w http.ResponseWriter, r *http.Request) (core.Input, bool) {
	var in core.Input
	raw := middleware.BodyValue(r).Raw()
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.body_not_valid_mailbox", nil))
		return in, false
	}
	return in, true
}

// label names a mailbox in the audit log: never its password.
func label(m *core.Mailbox) string { return m.ID + " (" + m.Name + ", " + m.Address + ")" }

func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	in, ok := h.input(w, r)
	if !ok {
		return
	}
	by := kit.UserName(r)
	m, err := s.Create(r.Context(), in, by)
	if h.refused(w, r, err) {
		return
	}
	_ = h.d.LogAction(r, "mail_intake_created", label(m))
	kit.OK(w, r, core.ViewOf(m))
}

func (h *handlers) mailbox(w http.ResponseWriter, r *http.Request) (*core.Service, *core.Mailbox, bool) {
	s, ok := h.svc(w, r)
	if !ok {
		return nil, nil, false
	}
	m, err := s.Mailbox(r.Context(), r.PathValue("id"))
	if h.refused(w, r, err) {
		return nil, nil, false
	}
	return s, m, true
}

func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	if _, m, ok := h.mailbox(w, r); ok {
		kit.OK(w, r, core.ViewOf(m))
	}
}

func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	s, m, ok := h.mailbox(w, r)
	if !ok {
		return
	}
	in, ok := h.input(w, r)
	if !ok {
		return
	}
	after, changes, err := s.Update(r.Context(), m.ID, in)
	if h.refused(w, r, err) {
		return
	}
	if len(changes) > 0 {
		action := "mail_intake_changed"
		if len(changes) == 1 && changes[0] == "enabled" {
			action = "mail_intake_disabled"
			if after.Enabled {
				action = "mail_intake_enabled"
			}
		}
		_ = h.d.LogAction(r, action, label(after)+": "+strings.Join(changes, ", "))
	}
	kit.OK(w, r, core.ViewOf(after))
}

func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	s, m, ok := h.mailbox(w, r)
	if !ok {
		return
	}
	if _, err := s.Delete(r.Context(), m.ID); h.refused(w, r, err) {
		return
	}
	_ = h.d.LogAction(r, "mail_intake_deleted", label(m))
	kit.OK(w, r, map[string]any{"deleted": m.ID})
}

func (h *handlers) test(w http.ResponseWriter, r *http.Request) {
	s, m, ok := h.mailbox(w, r)
	if !ok {
		return
	}
	checked, err := s.Test(r.Context(), m.ID)
	if h.refused(w, r, err) {
		return
	}
	outcome := "ok"
	if !checked.OK {
		outcome = "failed"
	}
	_ = h.d.LogAction(r, "mail_intake_tested", label(m)+": "+outcome)
	kit.OK(w, r, checked)
}

func (h *handlers) run(w http.ResponseWriter, r *http.Request) {
	s, m, ok := h.mailbox(w, r)
	if !ok {
		return
	}
	res, err := s.Poll(r.Context(), m.ID)
	if errors.Is(err, core.ErrBusy) {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.mailbox_being_read_right_now", nil), "busy")
		return
	}
	_ = h.d.LogAction(r, "mail_intake_run", label(m))
	if err != nil {
		// what the mail server said, as the test shows it
		msg := ""
		if after, _ := s.Mailbox(r.Context(), m.ID); after != nil {
			msg = after.LastError
		}
		kit.OK(w, r, map[string]any{"ok": false, "error": msg, "result": res})
		return
	}
	kit.OK(w, r, map[string]any{"ok": true, "result": res})
}

func (h *handlers) logOf(w http.ResponseWriter, r *http.Request) {
	s, m, ok := h.mailbox(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, err := s.Log(r.Context(), m.ID, limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"messages": rows})
}

// refused answers 400 for settings that aren't valid, 404 for a mailbox
// that is not there, and reports whether it answered at all.
func (h *handlers) refused(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	if bad, ok := core.IsInvalid(err); ok {
		kit.FailCode(w, r, http.StatusBadRequest, bad.Message, "invalid_"+bad.Field)
		return true
	}
	if errors.Is(err, core.ErrNotFound) {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.mailbox_not_found", nil))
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
	kit.ServerError(w, r, h.log, "Mail intake error:", err)
}
