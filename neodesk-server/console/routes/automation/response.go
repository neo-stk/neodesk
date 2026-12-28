package automation

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	wazuhroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/wazuh"
)

// The fence of automatic isolation and the log of automatic responses
// (api/response_auto.go): GET /api/automation/response shows both, PUT
// /api/automation/response/fence switches automatic isolation on or off
// and sets its caps. The log is the server's table device_response_auto.
//
// Both are the whole server's: the fence and its caps hold for every
// device, the log names every device's automatic actions, the address
// bans of the server's own Wazuh rule and the proposals to revoke API
// tokens. Only an account of the whole server reads or changes them
// (routes/wazuh Reach.ServerWide); an organization's admin, also one
// with server.config, gets 403.

// The caps' bounds as the API server applies them.
const (
	fencePerOrgHourDefault           = 10
	fencePerSourceHourDefault        = 5
	fenceActionsPerOrgHourDefault    = 60
	fenceActionsPerSourceHourDefault = 20
	fenceOrgsPerInstallation         = 5
	fencePerHourMax                  = 1000
	banMinutesDefault                = 60
	banMinutesMax                    = 7 * 24 * 60
)

type fenceView struct {
	AutoIsolate               bool `json:"auto_isolate"`
	PerHourCount              int  `json:"per_hour_count"`
	PerOrgHourCount           int  `json:"per_org_hour_count"`
	PerSourceHourCount        int  `json:"per_source_hour_count"`
	ActionsPerHourCount       int  `json:"actions_per_hour_count"`
	ActionsPerOrgHourCount    int  `json:"actions_per_org_hour_count"`
	ActionsPerSourceHourCount int  `json:"actions_per_source_hour_count"`
	// The rule on the server itself: ban an address after many failed
	// sign-ins (Wazuh correlation rule 117900), for ban_minutes
	BanFailedSignins bool `json:"ban_failed_signins"`
	BanMinutes       int  `json:"ban_minutes"`
	// BanFileMode says whether a connection delivers this installation's
	// events in file mode, the only one the ban acts on (W95)
	BanFileMode bool `json:"ban_file_mode"`
}

func viewOf(f alerts.ResponseFence) fenceView {
	v := fenceView{AutoIsolate: f.AutoIsolate, BanFailedSignins: f.BanFailedSignins, BanMinutes: f.BanMinutes}
	if v.BanMinutes < 1 {
		v.BanMinutes = banMinutesDefault
	}
	v.PerHourCount, v.PerOrgHourCount, v.PerSourceHourCount = fenceCaps(f.PerHour, f.PerOrgHour, f.PerSourceHour,
		fencePerOrgHourDefault, fencePerSourceHourDefault)
	v.ActionsPerHourCount, v.ActionsPerOrgHourCount, v.ActionsPerSourceHourCount = fenceCaps(f.ActionsPerHour, f.ActionsPerOrgHour,
		f.ActionsPerSourceHour, fenceActionsPerOrgHourDefault, fenceActionsPerSourceHourDefault)
	return v
}

// fenceCaps gives the caps of the installation, an organization and a rule
// or workflow their defaults and bounds as the API server does
// (api.FenceCaps).
func fenceCaps(all, org, own, orgDefault, ownDefault int) (int, int, int) {
	if org < 1 {
		org, all = max(all, 0), 0
	}
	if org < 1 {
		org = orgDefault
	}
	if all < 1 {
		all = min(org, fencePerHourMax) * fenceOrgsPerInstallation
	}
	all = min(all, fencePerHourMax)
	org = min(org, all)
	if own < 1 {
		own = ownDefault
	}
	return all, org, min(own, org)
}

type autoEntry struct {
	ID         int64  `json:"id"`
	CreatedAt  string `json:"created_at"`
	DeviceID   string `json:"device_id"`
	Action     string `json:"action"`
	Source     string `json:"source"`
	SourceName string `json:"source_name"`
	Account    string `json:"account"`
	Alert      string `json:"alert"`
	Outcome    string `json:"outcome"`
	Reason     string `json:"reason"`
	ActionID   string `json:"action_id"`
	Until      any    `json:"until"`
}

type responseAnswer struct {
	Success bool        `json:"success"`
	Fence   fenceView   `json:"fence"`
	Entries []autoEntry `json:"entries"`
}

// responseLog answers GET /api/automation/response?source=&outcome=&limit=.
func (h *handlers) responseLog(w http.ResponseWriter, r *http.Request) {
	if !h.serverWide(w, r) {
		return
	}
	q := r.URL.Query()
	limit := 100
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 500 {
			fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.response_log_limit", kit.Vars("max", 500)))
			return
		}
		limit = n
	}
	fence, err := alerts.ReadResponseFence(r.Context(), h.db)
	if err != nil {
		h.serverError(w, r, "Fence error", err)
		return
	}
	where, args := "", []any{}
	if v := q.Get("source"); v != "" {
		where, args = where+" AND source = ?", append(args, v)
	}
	if v := q.Get("outcome"); v != "" {
		switch v {
		case "issued", "dry_run", "refused", "skipped", "capped", "lifted", "proposed":
		default:
			fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.response_log_outcome", kit.Vars("outcomes",
				"issued, dry_run, refused, skipped, capped, lifted, proposed")))
			return
		}
		where, args = where+" AND outcome = ?", append(args, v)
	}
	args = append(args, limit)
	// Read before the list: its open rows keep their connection
	out := responseAnswer{Success: true, Fence: h.fenceViewOf(r, fence), Entries: []autoEntry{}}
	rows, err := h.db.Query(r.Context(), `SELECT id, created_at, device_id, kind, source, source_name, account, alert, outcome, reason,
		action_id, until FROM device_response_auto WHERE 1 = 1`+where+` ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		h.serverError(w, r, "Automatic responses error", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var e autoEntry
		var created, until string
		if err := rows.Scan(&e.ID, &created, &e.DeviceID, &e.Action, &e.Source, &e.SourceName, &e.Account, &e.Alert, &e.Outcome,
			&e.Reason, &e.ActionID, &until); err != nil {
			h.serverError(w, r, "Automatic responses error", err)
			return
		}
		e.CreatedAt = utcTime(created)
		if until != "" {
			e.Until = utcTime(until)
		}
		out.Entries = append(out.Entries, e)
	}
	if err := rows.Err(); err != nil {
		h.serverError(w, r, "Automatic responses error", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, out)
}

// utcTime writes a stored RFC 3339 time as the console's API writes times.
func utcTime(s string) string {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	return s
}

// setFence answers PUT /api/automation/response/fence. Switching
// automatic isolation on, or changing any cap, needs device.isolate as
// well, whether the fence is on or off; switching it off needs only
// server.config. Switching it on needs confirm, and the caps the caller
// saw (the stored ones) are the ones that hold.
func (h *handlers) setFence(w http.ResponseWriter, r *http.Request) {
	if !h.serverWide(w, r) {
		return
	}
	var body struct {
		AutoIsolate               *bool `json:"auto_isolate"`
		PerHourCount              *int  `json:"per_hour_count"`
		PerOrgHourCount           *int  `json:"per_org_hour_count"`
		PerSourceHourCount        *int  `json:"per_source_hour_count"`
		ActionsPerHourCount       *int  `json:"actions_per_hour_count"`
		ActionsPerOrgHourCount    *int  `json:"actions_per_org_hour_count"`
		ActionsPerSourceHourCount *int  `json:"actions_per_source_hour_count"`
		BanFailedSignins          *bool `json:"ban_failed_signins"`
		BanMinutes                *int  `json:"ban_minutes"`
		// Confirm says the caller read what switching it on means
		Confirm bool `json:"confirm"`
	}
	invalid := kit.T(r, "api_errors.response_fence_body", nil)
	in := kit.Body(r)
	known := map[string]bool{"auto_isolate": true, "per_hour_count": true, "per_source_hour_count": true,
		"per_org_hour_count": true, "actions_per_hour_count": true, "actions_per_org_hour_count": true, "actions_per_source_hour_count": true, "confirm": true, "ban_failed_signins": true, "ban_minutes": true}
	raw := map[string]json.RawMessage{}
	for _, key := range in.Keys() {
		if !known[key] {
			fail(w, r, http.StatusBadRequest, invalid)
			return
		}
		raw[key] = in.Raw(key)
	}
	joined, _ := json.Marshal(raw)
	if err := json.Unmarshal(joined, &body); err != nil {
		fail(w, r, http.StatusBadRequest, invalid)
		return
	}
	stored, err := alerts.ReadResponseFence(r.Context(), h.db)
	if err != nil {
		h.serverError(w, r, "Fence error", err)
		return
	}
	f := stored
	before := viewOf(f)
	// A change of a cap starts from the ones in force
	if body.PerHourCount != nil || body.PerOrgHourCount != nil || body.PerSourceHourCount != nil {
		f.PerHour, f.PerOrgHour, f.PerSourceHour = before.PerHourCount, before.PerOrgHourCount, before.PerSourceHourCount
	}
	if body.ActionsPerHourCount != nil || body.ActionsPerOrgHourCount != nil || body.ActionsPerSourceHourCount != nil {
		f.ActionsPerHour, f.ActionsPerOrgHour, f.ActionsPerSourceHour = before.ActionsPerHourCount, before.ActionsPerOrgHourCount, before.ActionsPerSourceHourCount
	}
	if body.AutoIsolate != nil {
		f.AutoIsolate = *body.AutoIsolate
	}
	for _, c := range []struct {
		in   *int
		dst  *int
		name string
	}{
		{body.PerHourCount, &f.PerHour, "per_hour_count"}, {body.PerOrgHourCount, &f.PerOrgHour, "per_org_hour_count"},
		{body.PerSourceHourCount, &f.PerSourceHour, "per_source_hour_count"},
		{body.ActionsPerHourCount, &f.ActionsPerHour, "actions_per_hour_count"},
		{body.ActionsPerOrgHourCount, &f.ActionsPerOrgHour, "actions_per_org_hour_count"},
		{body.ActionsPerSourceHourCount, &f.ActionsPerSourceHour, "actions_per_source_hour_count"},
	} {
		if c.in == nil {
			continue
		}
		if *c.in < 1 || *c.in > fencePerHourMax {
			fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.response_cap_invalid", kit.Vars("member", c.name, "max", fencePerHourMax)))
			return
		}
		*c.dst = *c.in
	}
	// The installation's cap alone lowers an organization's above it
	if body.PerHourCount != nil && body.PerOrgHourCount == nil {
		f.PerOrgHour = min(f.PerOrgHour, f.PerHour)
	}
	if body.ActionsPerHourCount != nil && body.ActionsPerOrgHourCount == nil {
		f.ActionsPerOrgHour = min(f.ActionsPerOrgHour, f.ActionsPerHour)
	}
	if body.BanFailedSignins != nil {
		f.BanFailedSignins = *body.BanFailedSignins
	}
	if body.BanMinutes != nil {
		if *body.BanMinutes < 5 || *body.BanMinutes > banMinutesMax {
			fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.response_ban_minutes_invalid", kit.Vars("max", banMinutesMax)))
			return
		}
		f.BanMinutes = *body.BanMinutes
	}
	after := viewOf(f)
	// A cap over the one above it is refused, not cut down; 0 is one that
	// is not set
	for _, c := range []struct {
		own, all      int
		name, allName string
	}{
		{f.PerOrgHour, f.PerHour, "per_org_hour_count", "per_hour_count"},
		{f.PerSourceHour, f.PerOrgHour, "per_source_hour_count", "per_org_hour_count"},
		{f.ActionsPerOrgHour, f.ActionsPerHour, "actions_per_org_hour_count", "actions_per_hour_count"},
		{f.ActionsPerSourceHour, f.ActionsPerOrgHour, "actions_per_source_hour_count", "actions_per_org_hour_count"},
	} {
		if c.all > 0 && c.own > c.all {
			fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.response_cap_over", kit.Vars("member", c.name, "all", c.allName)))
			return
		}
	}
	capsChange := after.PerHourCount != before.PerHourCount || after.PerOrgHourCount != before.PerOrgHourCount ||
		after.ActionsPerOrgHourCount != before.ActionsPerOrgHourCount || after.PerSourceHourCount != before.PerSourceHourCount ||
		after.ActionsPerHourCount != before.ActionsPerHourCount || after.ActionsPerSourceHourCount != before.ActionsPerSourceHourCount
	switchesOn := after.AutoIsolate && !before.AutoIsolate
	// The ban cuts every device and desktop client behind an address off
	// the server, as strong as an isolation
	banOn := after.BanFailedSignins && !before.BanFailedSignins
	banChange := after.BanMinutes != before.BanMinutes
	if (switchesOn || capsChange) && !kit.HasPermission(r, "device.isolate") {
		fail(w, r, http.StatusForbidden, kit.T(r, "api_errors.response_fence_isolate_needed", nil))
		return
	}
	if (banOn || banChange) && !kit.HasPermission(r, "device.isolate") {
		fail(w, r, http.StatusForbidden, kit.T(r, "api_errors.response_ban_isolate_needed", nil))
		return
	}
	if switchesOn && !body.Confirm {
		fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.response_fence_confirm", kit.Vars("per_hour", after.PerHourCount,
			"per_source", after.PerSourceHourCount)))
		return
	}
	if banOn && !body.Confirm {
		fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.response_ban_confirm", kit.Vars("minutes", after.BanMinutes)))
		return
	}
	if err := alerts.ChangeResponseFence(r.Context(), h.db, stored, f); err != nil {
		h.serverError(w, r, "Fence error", err)
		return
	}
	_ = h.d.LogAction(r, "response_fence_changed", "Automatic isolation "+map[bool]string{true: "on", false: "off"}[after.AutoIsolate]+
		", at most "+strconv.Itoa(after.PerHourCount)+" an hour, "+strconv.Itoa(after.PerOrgHourCount)+" per organization, "+strconv.Itoa(after.PerSourceHourCount)+" per rule or workflow; "+
		"other automatic actions at most "+strconv.Itoa(after.ActionsPerHourCount)+" an hour, "+
		strconv.Itoa(after.ActionsPerOrgHourCount)+" per organization, "+strconv.Itoa(after.ActionsPerSourceHourCount)+" per rule or workflow; ban after many failed sign-ins "+
		map[bool]string{true: "on", false: "off"}[after.BanFailedSignins]+", "+strconv.Itoa(after.BanMinutes)+" minutes")
	kit.JSON(w, r, http.StatusOK, struct {
		Success bool      `json:"success"`
		Fence   fenceView `json:"fence"`
	}{true, h.fenceViewOf(r, f)})
}

// fenceViewOf is the fence as the routes answer it, with whether the ban
// can act at all.
func (h *handlers) fenceViewOf(r *http.Request, f alerts.ResponseFence) fenceView {
	v := viewOf(f)
	if w := h.d.Wazuh; w != nil {
		v.BanFileMode = w.BanTransport(r.Context())
	}
	return v
}

// serverWide answers 403 for an account that doesn't act on the whole
// server; false when it answered.
func (h *handlers) serverWide(w http.ResponseWriter, r *http.Request) bool {
	x, err := wazuhroutes.ReachOf(h.d, r)
	if err != nil {
		h.serverError(w, r, "Automatic responses reach", err)
		return false
	}
	if !x.ServerWide() {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "errors.forbidden", nil), "server_wide_only")
		return false
	}
	return true
}
