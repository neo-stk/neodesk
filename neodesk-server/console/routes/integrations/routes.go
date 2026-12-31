// Package integrations holds the routes of the outgoing integrations'
// core (package console/integrations): the webhooks, notification
// channels and syslog targets ("targets"), their delivery log, the test button and
// redelivery. Every route needs server.config, the permission of the
// other server settings, and every change writes an audit entry. Secrets
// are answered masked; a secret sent back masked keeps the stored value.
//
//	GET    /api/integrations/events                     the event types
//	GET    /api/integrations/targets?kind=webhook       the targets (all kinds without kind)
//	POST   /api/integrations/targets                    {kind, name, url, events, scope_type, scope_id, headers, secret, settings, secrets, enabled}
//	GET    /api/integrations/targets/{id}
//	PATCH  /api/integrations/targets/{id}               the fields to change
//	DELETE /api/integrations/targets/{id}
//	POST   /api/integrations/targets/{id}/test          sends webhook.test once; answers the delivery
//	POST   /api/integrations/targets/{id}/secret        a new signing secret, shown once
//	GET    /api/integrations/targets/{id}/deliveries?limit=50
//	GET    /api/integrations/deliveries/{id}            one delivery with its event
//	POST   /api/integrations/deliveries/{id}/redeliver  queues it again
//
// The notification channels as recipients (package channels):
//
//	GET    /api/integrations/channels                   the channels by name, without settings or secrets, for
//	                                                    the pickers of the alert rule form and the workflow
//	                                                    steps (server.config or org.manage_devices)
//	GET    /api/integrations/rule-channels              the channels of every alert rule: {rules: {id: [channel ids]}}
//	GET    /api/integrations/rule-channels/{ruleId}     the channels of one rule
//	PUT    /api/integrations/rule-channels/{ruleId}     {channels: [channel ids]} replaces them
package integrations

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/channelreach"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations/channels"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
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
	h := &handlers{d: d, log: d.Log.Child("INTEGRATIONS")}
	r := d.Router
	perm := d.RequirePermission(Permission)
	r.Get("/api/integrations/events", h.events, d.RequireAuth, perm)
	r.Get("/api/integrations/targets", h.list, d.RequireAuth, perm)
	r.Post("/api/integrations/targets", h.create, d.RequireAuth, perm)
	r.Get("/api/integrations/targets/{id}", h.get, d.RequireAuth, perm)
	r.Patch("/api/integrations/targets/{id}", h.update, d.RequireAuth, perm)
	r.Delete("/api/integrations/targets/{id}", h.remove, d.RequireAuth, perm)
	r.Post("/api/integrations/targets/{id}/test", h.test, d.RequireAuth, perm)
	r.Post("/api/integrations/targets/{id}/secret", h.rotate, d.RequireAuth, perm)
	r.Get("/api/integrations/targets/{id}/deliveries", h.deliveries, d.RequireAuth, perm)
	r.Get("/api/integrations/deliveries/{id}", h.delivery, d.RequireAuth, perm)
	r.Post("/api/integrations/deliveries/{id}/redeliver", h.redeliver, d.RequireAuth, perm)
	// people who build workflows pick channels too
	r.Get("/api/integrations/channels", h.channelNames, d.RequireAuth, d.RequireAnyPermission(Permission, "org.manage_devices"))
	r.Get("/api/integrations/rule-channels", h.allRuleChannels, d.RequireAuth, perm)
	r.Get("/api/integrations/rule-channels/{ruleId}", h.ruleChannels, d.RequireAuth, perm)
	r.Put("/api/integrations/rule-channels/{ruleId}", h.setRuleChannels, d.RequireAuth, perm)
}

func (h *handlers) svc(w http.ResponseWriter, r *http.Request) (*core.Service, bool) {
	if h.d.Integrations == nil {
		kit.Fail(w, r, http.StatusServiceUnavailable, kit.T(r, "api_errors.integrations_not_available_server", nil))
		return nil, false
	}
	return h.d.Integrations, true
}

func (h *handlers) events(w http.ResponseWriter, r *http.Request) {
	kit.OK(w, r, map[string]any{"events": core.Types, "payload_version": core.PayloadVersion})
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	var kinds []string
	for _, k := range strings.Split(r.URL.Query().Get("kind"), ",") {
		if k = strings.TrimSpace(k); k != "" {
			kinds = append(kinds, k)
		}
	}
	ts, err := s.Targets(r.Context(), kinds...)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := make([]core.View, 0, len(ts))
	for _, t := range ts {
		out = append(out, s.ViewOf(t))
	}
	kit.OK(w, r, map[string]any{"targets": out})
}

func (h *handlers) input(w http.ResponseWriter, r *http.Request) (core.Input, bool) {
	var in core.Input
	raw := middleware.BodyValue(r).Raw()
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_integration", kit.Vars("error", err.Error())))
		return in, false
	}
	return in, true
}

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
	t, secret, err := s.Create(r.Context(), in, by)
	if h.refused(w, r, err) {
		return
	}
	_ = h.d.LogAction(r, "integration_created", t.Kind+" "+t.ID+" ("+t.Name+")")
	v := s.ViewOf(t)
	if secret != "" {
		v.Secret = secret // the only time it is shown
	}
	kit.OK(w, r, v)
}

func (h *handlers) target(w http.ResponseWriter, r *http.Request) (*core.Service, *core.Target, bool) {
	s, ok := h.svc(w, r)
	if !ok {
		return nil, nil, false
	}
	t, err := s.Target(r.Context(), r.PathValue("id"))
	if errors.Is(err, core.ErrNotFound) {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.integration_not_found", nil))
		return nil, nil, false
	}
	if err != nil {
		h.fail(w, r, err)
		return nil, nil, false
	}
	return s, t, true
}

func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	s, t, ok := h.target(w, r)
	if !ok {
		return
	}
	kit.OK(w, r, s.ViewOf(t))
}

func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	s, t, ok := h.target(w, r)
	if !ok {
		return
	}
	in, ok := h.input(w, r)
	if !ok {
		return
	}
	after, changes, err := s.Update(r.Context(), t.ID, in)
	if h.refused(w, r, err) {
		return
	}
	if len(changes) > 0 {
		action := "integration_changed"
		switch {
		case len(changes) == 1 && changes[0] == "switched on":
			action = "integration_enabled"
		case len(changes) == 1 && changes[0] == "switched off":
			action = "integration_disabled"
		}
		_ = h.d.LogAction(r, action, after.Kind+" "+after.ID+" ("+after.Name+"): "+strings.Join(changes, ", "))
	}
	kit.OK(w, r, s.ViewOf(after))
}

func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	s, t, ok := h.target(w, r)
	if !ok {
		return
	}
	if _, err := s.Delete(r.Context(), t.ID); err != nil {
		h.fail(w, r, err)
		return
	}
	_ = h.d.LogAction(r, "integration_deleted", t.Kind+" "+t.ID+" ("+t.Name+")")
	kit.OK(w, r, map[string]any{"deleted": t.ID})
}

func (h *handlers) test(w http.ResponseWriter, r *http.Request) {
	s, t, ok := h.target(w, r)
	if !ok {
		return
	}
	by := ""
	if u := kit.User(r); u != nil {
		by = u.Username
	}
	d, err := s.Test(r.Context(), t.ID, by)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	outcome := d.Status
	if d.LastStatus != 0 { // syslog targets have no HTTP status
		outcome += " " + strconv.Itoa(d.LastStatus)
	}
	_ = h.d.LogAction(r, "integration_tested", t.Kind+" "+t.ID+" ("+t.Name+"): "+outcome)
	kit.OK(w, r, d)
}

func (h *handlers) rotate(w http.ResponseWriter, r *http.Request) {
	s, t, ok := h.target(w, r)
	if !ok {
		return
	}
	if t.Kind != core.KindWebhook {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.only_webhooks_have_signing_secret", nil))
		return
	}
	secret, err := s.RotateSecret(r.Context(), t.ID)
	if h.refused(w, r, err) {
		return
	}
	_ = h.d.LogAction(r, "integration_secret_rotated", t.Kind+" "+t.ID+" ("+t.Name+")")
	kit.OK(w, r, map[string]any{"secret": secret})
}

func (h *handlers) deliveries(w http.ResponseWriter, r *http.Request) {
	s, t, ok := h.target(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ds, err := s.Deliveries(r.Context(), t.ID, limit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"deliveries": ds})
}

func (h *handlers) delivery(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	d, ev, err := s.Delivery(r.Context(), r.PathValue("id"))
	if errors.Is(err, core.ErrNotFound) {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.delivery_not_found", nil))
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"delivery": d, "event": ev})
}

func (h *handlers) redeliver(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	d, err := s.Redeliver(r.Context(), r.PathValue("id"))
	if errors.Is(err, core.ErrNotFound) {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.delivery_not_found", nil))
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	_ = h.d.LogAction(r, "integration_redelivered", "delivery "+d.ID+" of "+string(d.EventType)+" to "+d.TargetID)
	kit.OK(w, r, d)
}

// maxPicked is how many picked channels one request asks about.
const maxPicked = 200

// reach is which channels the request's account may send to.
func (h *handlers) reach(r *http.Request) channels.Reach {
	return channelreach.Of(r.Context(), h.d.Store, h.d.Access, kit.User(r), kit.RoleTrusted(r))
}

func (h *handlers) channelNames(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	names, err := channels.Names(r.Context(), s, h.reach(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := map[string]any{"channels": names}
	if picked := r.URL.Query().Get("picked"); picked != "" {
		outside, err := channels.Outside(r.Context(), s, strings.SplitN(picked, ",", maxPicked), h.reach(r))
		if err != nil {
			h.fail(w, r, err)
			return
		}
		out["outside"] = append([]string{}, outside...)
	}
	kit.OK(w, r, out)
}

func (h *handlers) allRuleChannels(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	all, err := channels.AllRuleChannels(r.Context(), s.DB())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"rules": all})
}

// alertRule is the id and name of the rule the address names; false when
// it answered 404, or 500 when the database failed.
func (h *handlers) alertRule(w http.ResponseWriter, r *http.Request, s *core.Service) (id, name string, ok bool) {
	n, err := strconv.ParseInt(r.PathValue("ruleId"), 10, 32)
	if err != nil || n <= 0 {
		err = sql.ErrNoRows
	} else {
		err = s.DB().QueryRow(r.Context(), `SELECT name FROM alert_rules WHERE id = ?`, n).Scan(&name)
	}
	if errors.Is(err, sql.ErrNoRows) {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.rule_not_found", nil))
		return "", "", false
	}
	if err != nil {
		h.fail(w, r, err)
		return "", "", false
	}
	return strconv.FormatInt(n, 10), name, true
}

func (h *handlers) ruleChannels(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	id, _, ok := h.alertRule(w, r, s)
	if !ok {
		return
	}
	ids, err := channels.RuleChannels(r.Context(), s.DB(), id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"rule_id": id, "channels": ids})
}

func (h *handlers) setRuleChannels(w http.ResponseWriter, r *http.Request) {
	s, ok := h.svc(w, r)
	if !ok {
		return
	}
	id, name, ok := h.alertRule(w, r, s)
	if !ok {
		return
	}
	var in struct {
		Channels *[]string `json:"channels"`
	}
	raw := middleware.BodyValue(r).Raw()
	if err := json.Unmarshal(raw, &in); err != nil || in.Channels == nil {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.send_channels_list_their_ids_channels", nil), "invalid_channels")
		return
	}
	// What is checked is what is saved: SetRuleChannels trims the ids too
	want := make([]string, 0, len(*in.Channels))
	for _, c := range *in.Channels {
		want = append(want, strings.TrimSpace(c))
	}
	before, _ := channels.RuleChannels(r.Context(), s.DB(), id)
	// A channel the rule has already may stay
	picked := slices.DeleteFunc(slices.Clone(want), func(c string) bool { return slices.Contains(before, c) })
	outside, err := channels.Outside(r.Context(), s, picked, h.reach(r))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if len(outside) > 0 {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.channel_out_of_reach", nil), "channel_out_of_reach")
		return
	}
	ids, err := channels.SetRuleChannels(r.Context(), s, id, want)
	if h.refused(w, r, err) {
		return
	}
	if strings.Join(before, ",") != strings.Join(ids, ",") {
		_ = h.d.LogAction(r, "alert_rule_channels_changed", "Rule #"+id+" ("+name+"): "+strconv.Itoa(len(ids))+" channels")
	}
	kit.OK(w, r, map[string]any{"rule_id": id, "channels": ids})
}

// refused answers 400 for settings that aren't valid and reports whether
// it answered at all.
func (h *handlers) refused(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	if bad, ok := core.IsInvalid(err); ok {
		kit.FailCode(w, r, http.StatusBadRequest, bad.Message, "invalid_"+bad.Field)
		return true
	}
	if errors.Is(err, core.ErrNotFound) {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.integration_not_found", nil))
		return true
	}
	if errors.Is(err, core.ErrNoKey) {
		kit.Fail(w, r, http.StatusServiceUnavailable, kit.T(r, "api_errors.server_cannot_store_secrets_key_file", nil))
		return true
	}
	h.fail(w, r, err)
	return true
}

func (h *handlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	h.log.Error("Integrations error:", err)
	kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "errors.server_error", nil))
}
