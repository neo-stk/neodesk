package settings

import (
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/advancedconfig"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
)

// Device scope, availability history, enrollment and the sessions of
// RustDesk clients.

type scopeData struct {
	Mode string `json:"mode"`
	// TicketsWithoutDevice is access.TicketsAll or access.TicketsOwn
	TicketsWithoutDevice string `json:"tickets_without_device"`
}

// getDeviceScope answers GET /api/settings/device-scope: whether devices
// nobody was given are hidden from accounts that are not administrators
// ("restricted") or not ("open"), as the access rules apply it: the saved
// setting, else DEVICE_SCOPE_DEFAULT. Without a saved setting the page
// said "open" while DEVICE_SCOPE_DEFAULT=restricted hid the devices. With
// it goes who reads the tickets that name no device.
func (g *general) getDeviceScope(w http.ResponseWriter, r *http.Request) {
	restricted, _, err := g.d.Access.DeviceScopeDefault(r.Context())
	if err != nil {
		g.serverError(w, r, "Get device scope setting error", err)
		return
	}
	tickets, err := g.d.Access.TicketsWithoutDevice(r.Context())
	if err != nil {
		g.serverError(w, r, "Get device scope setting error", err)
		return
	}
	kit.OK(w, r, scopeData{Mode: scopeMode(restricted), TicketsWithoutDevice: tickets})
}

// scopeMode is the device scope as the routes name it.
func scopeMode(restricted bool) string {
	if restricted {
		return "restricted"
	}
	return "open"
}

// setDeviceScope answers POST /api/settings/device-scope with {mode,
// tickets_without_device}, one of them or both: the mode in any letter case,
// "open" when it is empty; "all" or "own" for the tickets. A body without
// either is refused.
func (g *general) setDeviceScope(w http.ResponseWriter, r *http.Request) {
	body := jsreq.Body(r)
	if refuseNothingToSave(w, r, body, "mode", "tickets_without_device") {
		return
	}
	obj, _ := body.(*goapi.Object)
	type change struct{ key, value, details string }
	var changes []change
	if obj.Has("mode") {
		mode := jsbind.ToLower(jsreq.StringOr(jsreq.Prop(body, "mode"), "open"))
		if mode != "open" && mode != "restricted" {
			kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "settings.device_scope_invalid", nil))
			return
		}
		changes = append(changes, change{"device_scope_default", mode, "Device scope default: " + mode})
	}
	if obj.Has("tickets_without_device") {
		rule := jsreq.StringOr(jsreq.Prop(body, "tickets_without_device"), "")
		if rule != access.TicketsAll && rule != access.TicketsOwn {
			kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "settings.device_scope_invalid", nil))
			return
		}
		changes = append(changes, change{access.TicketsWithoutDeviceSetting, rule, "Tickets without a device: " + rule})
	}
	for _, c := range changes {
		if err := setSetting(r.Context(), g.d.Store, c.key, c.value); err != nil {
			g.serverError(w, r, "Set device scope setting error", err)
			return
		}
		g.d.Access.InvalidateDeviceScopeDefault()
		if err := g.d.LogAction(r, "device_scope_default_updated", c.details); err != nil {
			g.serverError(w, r, "Set device scope setting error", err)
			return
		}
	}
	g.getDeviceScope(w, r)
}

const (
	availabilityEnabledKey   = "availability_history_enabled"
	availabilityRetentionKey = "availability_history_retention_days"
	defaultRetentionDays     = 30
	maxRetentionDays         = 3650
)

type availabilityData struct {
	Enabled       bool    `json:"enabled"`
	RetentionDays float64 `json:"retention_days"`
}

// configValue is "res.value ?? res.data?.value" for the answer of
// GetConfig when it did not fail, else fallback.
func configValue(res *goapi.Object, fallback any) any {
	if res == nil || res.Get("success") == false {
		return fallback
	}
	if v := res.Get("value"); v != nil {
		return v
	}
	return goapi.Dig(res, "data", "value")
}

// parseTruthy reads a switch the way the availability history did: 1,
// true, y, yes and on, in any case and with space around.
func parseTruthy(v any) bool {
	s := ""
	if v != nil {
		s = jsreq.String(v)
	}
	switch jsbind.ToLower(jsbind.Trim(s)) {
	case "1", "true", "y", "yes", "on":
		return true
	}
	return false
}

// getAvailabilityHistory answers GET /api/settings/availability-history:
// whether the server records when devices come and go, and for how many
// days (the server keeps both).
func (g *general) getAvailabilityHistory(w http.ResponseWriter, r *http.Request) {
	saved, ok := g.savedConfig(w, r, availabilityEnabledKey, availabilityRetentionKey)
	if !ok {
		return
	}
	days := float64(defaultRetentionDays)
	if parsed, ok := retentionDays(saved[1]); ok {
		days = parsed
	}
	kit.OK(w, r, availabilityData{Enabled: parseTruthy(saved[0]), RetentionDays: days})
}

// retentionDays is the saved number of days of the availability history,
// capped at maxRetentionDays; ok is false when it is none.
func retentionDays(value any) (float64, bool) {
	parsed, ok := jsreq.ParseInt(value, 10)
	if !ok || math.IsInf(parsed, 0) || parsed <= 0 {
		return 0, false
	}
	return math.Min(parsed, maxRetentionDays), true
}

// savedSwitch says a switch of the server's configuration is saved: the
// availability history reads any text that is not empty as on or off.
func savedSwitch(value any) bool {
	return value != nil && jsreq.String(value) != ""
}

// setAvailabilityHistory answers POST /api/settings/availability-history
// with {enabled, retention_days}: without days they are 30; days that are
// not a whole number from 1 to 3650 are refused with 400 (L418: they were
// turned into 30 or 3650 with "Saved"). When the server refuses the days,
// the switch it took is put back as it was, so a failed save changes
// nothing.
func (g *general) setAvailabilityHistory(w http.ResponseWriter, r *http.Request) {
	body := jsreq.Body(r)
	enabled := goapi.Truthy(jsreq.Prop(body, "enabled"))
	days := float64(defaultRetentionDays)
	if given := jsreq.Prop(body, "retention_days"); given != nil {
		n, ok := wholeNumber(given)
		if !ok || n < 1 || n > maxRetentionDays {
			kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "settings.general.retention_error", nil))
			return
		}
		days = n
	}

	daysText := jsreq.String(days)
	if res, ok := g.setConfigs(r, []configPair{{availabilityEnabledKey, strconv.FormatBool(enabled)}, {availabilityRetentionKey, daysText}}); !ok {
		kit.JSON(w, r, http.StatusBadGateway, failure{Error: orText(res.Get("error"), kit.T(r, "errors.server_error", nil))})
		return
	}
	details := "Availability history: enabled=" + strconv.FormatBool(enabled) + ", retention_days=" + daysText
	if err := g.d.LogAction(r, "availability_history_updated", details); err != nil {
		g.serverError(w, r, "Set availability history setting error", err)
		return
	}
	kit.OK(w, r, availabilityData{Enabled: enabled, RetentionDays: days})
}

// wholeNumber reads a number a request gave as a JSON number or as text;
// ok is false for anything else and for a number with a fraction.
func wholeNumber(v any) (float64, bool) {
	var n float64
	switch t := v.(type) {
	case float64:
		n = t
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return 0, false
		}
		n = parsed
	default:
		return 0, false
	}
	if math.IsInf(n, 0) || math.IsNaN(n) || n != math.Trunc(n) {
		return 0, false
	}
	return n, true
}

// savedConfig reads settings from the server's configuration, in order; an
// unset one is the empty text. When one can't be read it answers the
// request with the error and ok is false: a form must not show a default
// as the saved value, since its save would write it.
func (g *general) savedConfig(w http.ResponseWriter, r *http.Request, keys ...string) (values []any, ok bool) {
	for _, key := range keys {
		res := g.d.GoAPI.GetConfig(r.Context(), key)
		if !goapi.Truthy(res.Get("success")) {
			g.log.Error("Reading the setting "+key+" failed:", res.Get("error"))
			kit.JSON(w, r, http.StatusBadGateway, failure{Error: kit.T(r, "errors.server_error", nil)})
			return nil, false
		}
		values = append(values, goapi.Dig(res, "data", "value"))
	}
	return values, true
}

// configPair is a key of the server's configuration with a value.
type configPair struct{ key, value string }

// setConfigs writes values into the server's configuration in order, as
// one save: the values there before are read first, and when the server
// refuses one, those it took are put back, newest first. ok is false with
// the refusal as res.
func (g *general) setConfigs(r *http.Request, pairs []configPair) (res *goapi.Object, ok bool) {
	ctx := r.Context()
	before := make([]any, len(pairs))
	for i, p := range pairs {
		before[i] = configValue(g.d.GoAPI.GetConfig(ctx, p.key), nil)
	}
	for i, p := range pairs {
		res = g.d.GoAPI.SetConfig(ctx, p.key, p.value)
		if goapi.Truthy(res.Get("success")) {
			continue
		}
		for j := i - 1; j >= 0; j-- {
			if before[j] == nil {
				g.log.Warn("Could not put back " + pairs[j].key + ": its value before the save is not known")
				continue
			}
			if back := g.d.GoAPI.SetConfig(ctx, pairs[j].key, jsreq.String(before[j])); !goapi.Truthy(back.Get("success")) {
				g.log.Warn("Could not put back "+pairs[j].key+":", back.Get("error"))
			}
		}
		return res, false
	}
	return res, true
}

const (
	enrollmentRichKey      = "enrollment_rich_approve"
	enrollmentTagPickerKey = "enrollment_tag_picker"
)

// parseBoolSetting reads a stored switch: unset or empty is on, else on
// for 1, true and yes in any case.
func parseBoolSetting(value string, set bool) bool {
	if !set || value == "" {
		return true
	}
	switch jsbind.ToLower(value) {
	case "1", "true", "yes":
		return true
	}
	return false
}

type enrollmentData struct {
	Mode            any  `json:"mode"`
	RequireApproval bool `json:"require_approval"`
	RichApprove     bool `json:"rich_approve"`
	TagPicker       bool `json:"tag_picker"`
}

type enrollmentWithPending struct {
	enrollmentData
	PendingCount any `json:"pending_count"`
}

// enrollmentToggles reads the two switches of the approval dialog.
func (g *general) enrollmentToggles(r *http.Request) (rich, tags bool, err error) {
	value, set, err := getSetting(r.Context(), g.d.Store, enrollmentRichKey)
	if err != nil {
		return false, false, err
	}
	rich = parseBoolSetting(value, set)
	value, set, err = getSetting(r.Context(), g.d.Store, enrollmentTagPickerKey)
	if err != nil {
		return false, false, err
	}
	return rich, parseBoolSetting(value, set), nil
}

// modeOf is "result.success && result.data?.mode ? result.data.mode :
// fallback" for the answer of GetEnrollmentMode.
func modeOf(result *goapi.Object, fallback any) any {
	if goapi.Truthy(result.Get("success")) {
		if mode := goapi.Dig(result, "data", "mode"); goapi.Truthy(mode) {
			return mode
		}
	}
	return fallback
}

// savedMode reads the server's enrollment mode; an answer without one is
// the default. When it can't be read it answers the request with the error and
// ok is false, as savedConfig does.
func (g *general) savedMode(w http.ResponseWriter, r *http.Request) (mode any, ok bool) {
	res := g.d.GoAPI.GetEnrollmentMode(r.Context())
	// A failed call has a status, also when its body says no error
	if !goapi.Truthy(res.Get("success")) || res.Has("status") {
		g.log.Error("Reading the enrollment mode failed:", res.Get("error"))
		kit.JSON(w, r, http.StatusBadGateway, failure{Error: kit.T(r, "errors.server_error", nil)})
		return nil, false
	}
	return modeOf(res, defaultEnrollmentMode), true
}

// getEnrollment answers GET /api/settings/enrollment: the server's
// enrollment mode, the two switches of the approval dialog and the number
// of devices that wait.
func (g *general) getEnrollment(w http.ResponseWriter, r *http.Request) {
	mode, ok := g.savedMode(w, r)
	if !ok {
		return
	}
	rich, tags, err := g.enrollmentToggles(r)
	if err != nil {
		g.serverError(w, r, "Get enrollment settings error", err)
		return
	}
	var pendingCount any = float64(0)
	if pending := g.d.GoAPI.GetEnrollmentPending(r.Context()); goapi.Truthy(pending.Get("success")) {
		pendingCount = orAny(pending.Get("count"), float64(0))
	}
	kit.OK(w, r, enrollmentWithPending{
		enrollmentData: enrollmentData{Mode: mode, RequireApproval: mode == "managed", RichApprove: rich, TagPicker: tags},
		PendingCount:   pendingCount,
	})
}

// orAny is "value || fallback".
func orAny(value, fallback any) any {
	if goapi.Truthy(value) {
		return value
	}
	return fallback
}

// setEnrollment answers PUT /api/settings/enrollment with {mode,
// require_approval, rich_approve, tag_picker}, each optional:
// require_approval true means "managed", false means "open" unless another
// mode than "managed" is given. A save without a mode reads the mode first,
// for its answer: when it can't be read, nothing is saved. A switch that is
// no boolean is refused.
func (g *general) setEnrollment(w http.ResponseWriter, r *http.Request) {
	body, _ := jsreq.Body(r).(*goapi.Object)
	for _, field := range []string{"require_approval", "rich_approve", "tag_picker"} {
		if _, ok := switchOr(w, r, body, field, false); !ok {
			return
		}
	}
	mode, hasMode := body.Get("mode"), body.Has("mode")
	switch approval := body.Get("require_approval"); {
	case approval == true:
		mode, hasMode = "managed", true
	case approval == false && (!goapi.Truthy(mode) || mode == "managed"):
		mode, hasMode = "open", true
	}
	if hasMode {
		if mode != "open" && mode != "managed" && mode != "locked" {
			kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_enrollment_mode", nil))
			return
		}
		if result := g.d.GoAPI.SetEnrollmentMode(r.Context(), mode); !goapi.Truthy(result.Get("success")) || result.Has("status") {
			kit.JSON(w, r, http.StatusInternalServerError, failure{Error: orText(result.Get("error"), "Failed to set enrollment mode")})
			return
		}
	}
	current := mode
	if !hasMode {
		var ok bool
		if current, ok = g.savedMode(w, r); !ok {
			return
		}
	}
	for _, toggle := range []struct{ field, key string }{{"rich_approve", enrollmentRichKey}, {"tag_picker", enrollmentTagPickerKey}} {
		if !body.Has(toggle.field) {
			continue
		}
		if err := setSetting(r.Context(), g.d.Store, toggle.key, strconv.FormatBool(body.Get(toggle.field) == true)); err != nil {
			g.serverError(w, r, "Set enrollment settings error", err)
			return
		}
	}
	shown := "unchanged"
	if goapi.Truthy(mode) {
		shown = jsreq.String(mode)
	}
	if err := g.d.LogAction(r, "enrollment_settings_changed", "Enrollment settings updated (mode="+shown+")"); err != nil {
		g.serverError(w, r, "Set enrollment settings error", err)
		return
	}
	if hasMode {
		current = modeOf(g.d.GoAPI.GetEnrollmentMode(r.Context()), mode)
	}
	rich, tags, err := g.enrollmentToggles(r)
	if err != nil {
		g.serverError(w, r, "Set enrollment settings error", err)
		return
	}
	kit.OK(w, r, enrollmentData{Mode: current, RequireApproval: current == "managed", RichApprove: rich, TagPicker: tags})
}

// clampSessionDays is clampClientSessionDays: whole days from 1 to 365,
// fallback for anything that is no number or below 1.
func clampSessionDays(value any, fallback float64) float64 {
	if n, ok := sessionDays(value); ok {
		return n
	}
	return fallback
}

// sessionDays is a saved number of days, capped at 365; ok is false when
// the value is none, so the default applies.
func sessionDays(value any) (float64, bool) {
	n, ok := jsreq.ParseInt(value, 10)
	if !ok || math.IsInf(n, 0) || n < 1 {
		return 0, false
	}
	return math.Min(n, 365), true
}

// The defaults of the client session settings and of the two-factor rule.
const (
	defaultSessionExpiryDays = 7 // authn.DefaultTokenExpiryDays
	defaultSessionSliding    = true
	defaultSessionMaxDays    = 30
	defaultTwoFactorRequired = false
)

// checkSessionDays refuses client session days a save would otherwise
// replace: each given one must be a whole number from 1 to 365.
func checkSessionDays(body any) (field, code string) {
	for _, name := range []string{"expiry_days", "max_days"} {
		if !hasField(body, name) {
			continue
		}
		n, ok := jsreq.Prop(body, name).(float64)
		if !ok || n != math.Trunc(n) || n < 1 || n > 365 {
			return name, "days_range"
		}
	}
	return "", ""
}

func hasField(body any, name string) bool {
	o, ok := body.(*goapi.Object)
	return ok && o.Has(name)
}

// parseSessionBool is parseClientSessionBool.
func parseSessionBool(value any, fallback bool) bool {
	if on, ok := sessionBool(value); ok {
		return on
	}
	return fallback
}

// sessionBool is a saved switch; ok is false when the value is none or no
// switch, so the default applies.
func sessionBool(value any) (on, ok bool) {
	if value == nil || value == "" {
		return false, false
	}
	switch jsbind.ToLower(jsreq.String(value)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	}
	return false, false
}

type clientSessionsData struct {
	ExpiryDays float64 `json:"expiry_days"`
	Sliding    bool    `json:"sliding"`
	MaxDays    float64 `json:"max_days"`
}

// getClientSessions answers GET /api/settings/client-sessions: how long
// the sign-in of a RustDesk client lasts (the server keeps the values).
func (g *general) getClientSessions(w http.ResponseWriter, r *http.Request) {
	saved, ok := g.savedConfig(w, r, "client_session_expiry_days", "client_session_sliding", "client_session_max_days")
	if !ok {
		return
	}
	kit.OK(w, r, clientSessionsData{
		ExpiryDays: clampSessionDays(saved[0], defaultSessionExpiryDays),
		Sliding:    parseSessionBool(saved[1], defaultSessionSliding),
		MaxDays:    clampSessionDays(saved[2], defaultSessionMaxDays),
	})
}

// setClientSessions answers PUT /api/settings/client-sessions with
// {expiry_days, sliding, max_days}. One the body leaves out stays as it is;
// with renewal on, the maximum can't be shorter than the duration. The
// server keeps the values; the expiry is also written into the console's .env when that file exists
// (a .env that cannot be written is only logged), and the next client
// token lasts that long. When the server refuses a value, those it took
// are put back as they were, so a failed save changes nothing. A body with
// none of the values, or with a sliding that is no boolean, is refused.
func (g *general) setClientSessions(w http.ResponseWriter, r *http.Request) {
	body := jsreq.Body(r)
	if refuseNothingToSave(w, r, body, "expiry_days", "sliding", "max_days") {
		return
	}
	refuse := func(field, code string) {
		kit.JSON(w, r, http.StatusBadRequest, fieldFailure{Error: kit.T(r, "settings.signin.check_"+code, nil), Field: field})
	}
	if field, code := checkSessionDays(body); field != "" {
		refuse(field, code)
		return
	}
	sliding, ok := switchOr(w, r, body, "sliding", defaultSessionSliding)
	if !ok {
		return
	}
	expiry, longest := jsreq.Prop(body, "expiry_days"), jsreq.Prop(body, "max_days")
	if !hasField(body, "expiry_days") || !hasField(body, "sliding") || !hasField(body, "max_days") {
		saved, ok := g.savedConfig(w, r, "client_session_expiry_days", "client_session_sliding", "client_session_max_days")
		if !ok {
			return
		}
		if !hasField(body, "expiry_days") {
			expiry = saved[0]
		}
		if !hasField(body, "sliding") {
			sliding = parseSessionBool(saved[1], defaultSessionSliding)
		}
		if !hasField(body, "max_days") {
			longest = saved[2]
		}
	}
	expiryDays := clampSessionDays(expiry, defaultSessionExpiryDays)
	maxDays := clampSessionDays(longest, defaultSessionMaxDays)
	if sliding && maxDays < expiryDays {
		refuse("max_days", "max_below_duration")
		return
	}
	if result, ok := g.setConfigs(r, []configPair{
		{"client_session_expiry_days", jsreq.String(expiryDays)},
		{"client_session_sliding", strconv.FormatBool(sliding)},
		{"client_session_max_days", jsreq.String(maxDays)},
	}); !ok {
		kit.JSON(w, r, http.StatusInternalServerError, failure{Error: orText(result.Get("error"), "Failed to save client session settings")})
		return
	}
	g.writeExpiryToEnv(jsreq.String(expiryDays))
	if g.d.Authn != nil {
		g.d.Authn.SetTokenExpiryDays(jsreq.String(expiryDays))
	}
	details := "RustDesk client sessions: " + jsreq.String(expiryDays) + "d sliding=" + strconv.FormatBool(sliding) + " max=" + jsreq.String(maxDays) + "d"
	if err := g.d.LogAction(r, "client_session_settings_changed", details); err != nil {
		g.serverError(w, r, "Save client session settings error", err)
		return
	}
	kit.OK(w, r, nil)
}

// writeExpiryToEnv puts API_TOKEN_EXPIRY_DAYS into the console's .env
// when the file exists.
func (g *general) writeExpiryToEnv(days string) {
	path := g.d.Config.EnvPath
	if path == "" {
		return
	}
	if _, err := os.Stat(path); err != nil {
		return
	}
	data, err := os.ReadFile(path)
	if err == nil {
		content := serverinfo.UpsertEnvKey(advancedconfig.DecodeUTF8(data), "API_TOKEN_EXPIRY_DAYS", days)
		err = os.WriteFile(path, []byte(content), 0o600)
	}
	if err != nil {
		g.log.Warn("Client sessions: could not update .env:", err)
	}
}
