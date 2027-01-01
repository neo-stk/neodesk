package settings

import (
	"errors"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/allowfrom"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

// consoleAllowFromData is Settings, Sign-in, "Allowed networks": the
// addresses and ranges that may sign in to the console (package
// allowfrom).
type consoleAllowFromData struct {
	// AllowFrom is the list in force: CONSOLE_ALLOW_FROM's entries when
	// it is set, else the saved ones. Empty: everyone may sign in.
	AllowFrom []string `json:"allow_from"`
	// Source is "env" (CONSOLE_ALLOW_FROM decides, the field is read
	// only), "setting" or "none".
	Source string `json:"source"`
	// EnvValue is CONSOLE_ALLOW_FROM as set, null when it is not.
	EnvValue *string `json:"env_value"`
	// EnvError says why CONSOLE_ALLOW_FROM can't be read, so only this
	// machine may sign in; left out otherwise.
	EnvError string `json:"env_error,omitempty"`
	// Saved is the list saved here, which counts once CONSOLE_ALLOW_FROM
	// is gone.
	Saved []string `json:"saved"`
	// YourAddress is the address the console sees this request come from,
	// the one a save must keep inside the list.
	YourAddress string `json:"your_address"`
}

// getConsoleAllowFrom answers GET /api/settings/console-allow-from.
func (g *general) getConsoleAllowFrom(w http.ResponseWriter, r *http.Request) {
	rule, err := g.d.Network.Rule(r.Context())
	if err != nil {
		g.serverError(w, r, "Read console network restriction error", err)
		return
	}
	saved, _, err := g.d.Network.Saved(r.Context())
	if err != nil {
		g.serverError(w, r, "Read console network restriction error", err)
		return
	}
	data := consoleAllowFromData{
		AllowFrom: append([]string{}, rule.Entries...), Source: rule.Source, EnvError: rule.EnvError,
		Saved: append([]string{}, saved...), YourAddress: kit.ClientIP(r),
	}
	if rule.EnvValue != "" {
		data.EnvValue = &rule.EnvValue
	}
	kit.OK(w, r, data)
}

// setConsoleAllowFrom answers PUT /api/settings/console-allow-from with
// {allow_from}: the list as text (entries separated by commas or new
// lines) or as a list of entries; empty lets everyone sign in. It applies
// at once: sessions from outside the new list end at their next request.
//
// Refused: while CONSOLE_ALLOW_FROM sets the list (409, set_in_environment),
// an entry that is not an address or range (400, invalid_entry), and a list
// that leaves out the address of the request that saves it (400,
// would_lock_out). The audit entry has the old and the new list.
func (g *general) setConsoleAllowFrom(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body := kit.Body(r)
	if !body.Has("allow_from") {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.no_settings_save", nil))
		return
	}
	text, ok := allowFromText(body.Get("allow_from"))
	if !ok {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "settings.signin.allow_from_not_text", nil), "invalid_entry")
		return
	}
	rule, err := g.d.Network.Rule(ctx)
	if err != nil {
		g.serverError(w, r, "Save console network restriction error", err)
		return
	}
	if rule.Source == allowfrom.SourceEnv || rule.EnvValue != "" {
		kit.FailCode(w, r, http.StatusConflict,
			kit.T(r, "settings.signin.allow_from_env_locked", kit.Vars("name", allowfrom.EnvVar)), "set_in_environment")
		return
	}
	ip := kit.ClientIP(r)
	inside, err := allowfrom.ListAllows(text, ip)
	var entryErr *allowfrom.EntryError
	switch {
	case errors.As(err, &entryErr):
		kit.FailCode(w, r, http.StatusBadRequest,
			kit.T(r, "settings.signin.allow_from_invalid", kit.Vars("entry", entryErr.Entry)), "invalid_entry")
		return
	case errors.Is(err, allowfrom.ErrTooMany):
		kit.FailCode(w, r, http.StatusBadRequest,
			kit.T(r, "settings.signin.allow_from_too_many", kit.Vars("max", allowfrom.MaxEntries)), "invalid_entry")
		return
	case err != nil:
		g.serverError(w, r, "Save console network restriction error", err)
		return
	case !inside:
		kit.FailCode(w, r, http.StatusBadRequest,
			kit.T(r, "settings.signin.allow_from_lockout", kit.Vars("address", ip)), "would_lock_out")
		return
	}
	old, _, err := g.d.Network.Saved(ctx)
	if err != nil {
		g.serverError(w, r, "Save console network restriction error", err)
		return
	}
	if err := g.d.Network.Save(ctx, text); err != nil {
		g.serverError(w, r, "Save console network restriction error", err)
		return
	}
	details := "Console network restriction: " + describeList(old) + " -> " + describeList(allowfrom.Entries(text))
	if err := g.d.LogAction(r, "console_allow_from_changed", details); err != nil {
		g.serverError(w, r, "Save console network restriction error", err)
		return
	}
	kit.OK(w, r, nil)
}

// allowFromText is the body's allow_from as the text of a list: a text,
// a list of texts, or null for none.
func allowFromText(v middleware.Value) (string, bool) {
	if text, ok := v.Str(); ok {
		return text, true
	}
	if v.Kind() == middleware.KindNull {
		return "", true
	}
	items, ok := v.Array()
	if !ok {
		return "", false
	}
	texts := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.Str()
		if !ok {
			return "", false
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, "\n"), true
}

// describeList is a list for the audit log: its entries, or "everyone".
func describeList(entries []string) string {
	if len(entries) == 0 {
		return "everyone"
	}
	return strings.Join(entries, ", ")
}
