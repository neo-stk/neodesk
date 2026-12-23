package console

import (
	"fmt"
	"net/http"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/accessibility"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	devicefieldroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// bootstrapAnswer is the answer of GET /api/console/bootstrap, with the
// keys in the order the web app has always received them.
type bootstrapAnswer struct {
	Success       bool                      `json:"success"`
	User          bootstrapUser             `json:"user"`
	Permissions   []string                  `json:"permissions"`
	Access        *access.BootstrapAccess   `json:"access"`
	IsSuperAdmin  bool                      `json:"is_super_admin"`
	EmergencyMode bool                      `json:"emergency_mode"`
	Nav           []access.BootstrapNavArea `json:"nav"`
	Lang          bootstrapLang             `json:"lang"`
	Branding      *branding.Object          `json:"branding"`
	Palettes      any                       `json:"palettes"`
	SessionPolicy session.Policy            `json:"session_policy"`
	CSRFToken     string                    `json:"csrf_token"`
	AppVersion    string                    `json:"app_version"`
	// ServerTimeZone is the server's time zone (SERVER_TIMEZONE), the
	// zone of the times the server schedules: "UTC", "Europe/Berlin".
	ServerTimeZone string `json:"server_time_zone"`
	// FormatsLocales are the Formats locales the account preferences
	// offer, as humanize/locales.json lists them, so the console and the
	// server's text offer the same ones.
	FormatsLocales []string `json:"formats_locales"`
	// Impersonation is there only while an admin views the console as the
	// user: the web app shows the banner, and every write is refused.
	Impersonation *bootstrapImpersonation `json:"impersonation,omitempty"`
}

// bootstrapImpersonation is what the web app knows of an impersonation.
// The admin's session stays on the server.
type bootstrapImpersonation struct {
	AdminUsername string     `json:"admin_username"`
	Reason        string     `json:"reason"`
	StartedAt     httpx.Time `json:"started_at"`
	ExpiresAt     httpx.Time `json:"expires_at"`
	CanExtend     bool       `json:"can_extend"`
	ServerNow     httpx.Time `json:"server_now"`
	// AdminDisplayName is the admin's display name: first and last name,
	// else the username.
	AdminDisplayName string `json:"admin_display_name"`
}

type bootstrapUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Role     string `json:"role"`
	// PreferredLanguage is null when the account has none.
	PreferredLanguage *string `json:"preferred_language"`
	// AvatarVersion is null without a picture: the app shows initials.
	AvatarVersion store.NullString `json:"avatar_version"`
	// Accessibility is the account's own accessibility settings, null
	// when it never saved any: the browser's copy stays then.
	Accessibility *accessibility.Settings `json:"accessibility"`
	// DisplayName is first and last name, else the username: the name
	// the account menu shows.
	DisplayName string `json:"display_name"`
	// RoleLabel is a custom role's name in the console, left out for a
	// built-in role: accounts that may not list the roles show it.
	RoleLabel string `json:"role_label,omitempty"`
	// TimeZone, Formats and Clock are how the account reads dates, times
	// and numbers (account profile): an IANA name or "" for the browser's
	// zone, "auto" or a Formats locale, "auto", "12h" or "24h".
	TimeZone string `json:"time_zone"`
	Formats  string `json:"formats"`
	Clock    string `json:"clock"`
}

type bootstrapLang struct {
	Code       string `json:"code"`
	Dir        string `json:"dir"`
	StringsURL string `json:"strings_url"`
	// Available is every language, sorted by its own name.
	Available []*i18n.Object `json:"available"`
}

// bootstrap answers GET /api/console/bootstrap: everything the web app
// needs to render for the signed-in account in one answer. The
// permissions and the navigation only decide what the app shows; every
// request is still checked on its own.
func (h *handlers) bootstrap(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	languages, err := languageList(h.d.I18n.Bundle)
	if err != nil {
		h.d.WebUI.ServerError(w, r, err, http.StatusInternalServerError)
		return
	}
	user := kit.User(r)
	c := kit.Access(r)
	superAdmin := access.IsSuperAdminRole(user.Role)
	nav := access.BuildNav(access.NavInput{
		Can:          c.HasPermission,
		IsSuperAdmin: superAdmin,
		Role:         user.Role,
		OrgFields:    definesOrgFields(h.d, r),
		T:            func(key string) string { return kit.T(r, key, nil) },
		Allows:       access.PageAllowed(c.Policy),
	})
	boot := h.publicBoot(r)
	lang, _ := boot.Get("lang")
	dir, _ := boot.Get("dir")
	stringsURL, _ := boot.Get("strings_url")
	palettes, _ := boot.Get("palettes")

	answer := bootstrapAnswer{
		Success: true,
		User: bootstrapUser{
			ID:            user.ID,
			Username:      user.Username,
			DisplayName:   people.NameOf(ctx, h.d.Store, user.ID, user.Username),
			Role:          user.Role,
			RoleLabel:     customRoleLabel(user.Role),
			AvatarVersion: h.d.Avatars.GetAvatarVersion(ctx, kit.UserID(r)),
		},
		Permissions:    c.GrantedConsolePermissions(),
		Access:         access.AccessFor(c.Policy),
		IsSuperAdmin:   superAdmin,
		EmergencyMode:  sessionFlag(kit.Session(r), "emergencyMode"),
		Nav:            nav.Bootstrap(),
		Lang:           bootstrapLang{Code: lang.(string), Dir: dir.(string), StringsURL: stringsURL.(string), Available: languages},
		Branding:       h.d.Branding.BootstrapBranding(h.appName),
		Palettes:       palettes,
		SessionPolicy:  kit.Session(r).Policy(),
		CSRFToken:      kit.CSRFToken(r),
		AppVersion:     h.appVersion,
		ServerTimeZone: serverzone.Name(),
	}
	if user.PreferredLanguage != "" {
		answer.User.PreferredLanguage = &user.PreferredLanguage
	}
	// The dates and numbers are read by whoever looks at the screen: while
	// an admin views the console as another account, the admin's own
	prefs := people.PrefsOf(ctx, h.d.Store, kit.ActorID(r))
	answer.User.TimeZone, answer.User.Formats, answer.User.Clock = prefs.TimeZone, prefs.Formats, prefs.Clock
	for _, l := range humanize.Locales() {
		answer.FormatsLocales = append(answer.FormatsLocales, l.Tag)
	}
	// The settings only change how the app looks: a failed read leaves the
	// browser's copy and must not keep the account out
	// While an admin views the console as another account the console
	// keeps the admin's own settings (ActorID)
	if a11y, found, err := accessibility.Load(ctx, h.d.Store, kit.ActorID(r)); err != nil {
		h.d.Log.Child("BOOTSTRAP").Warn("Accessibility settings:", err)
	} else if found {
		answer.User.Accessibility = &a11y
	}
	if imp := kit.Impersonation(r); imp != nil {
		answer.Impersonation = &bootstrapImpersonation{AdminUsername: imp.AdminUsername, Reason: imp.Reason,
			AdminDisplayName: people.NameOf(ctx, h.d.Store, imp.AdminID, imp.AdminUsername),
			StartedAt:        httpx.UnixMilliTime(imp.StartedAt), ExpiresAt: httpx.UnixMilliTime(imp.ExpiresAt), CanExtend: !imp.Extended, ServerNow: httpx.TimeOf(time.Now())}
	}
	w.Header().Set("Cache-Control", "no-store")
	kit.JSON(w, r, http.StatusOK, answer)
}

// definesOrgFields reports whether the account defines the device fields of
// an organization as its owner or admin.
func definesOrgFields(d *kit.Deps, r *http.Request) bool {
	v := devicefieldroutes.ViewerOf(d, r)
	return v.Edit && len(v.ManagedOrgs) > 0
}

// sessionFlag is !!req.session[key].
func sessionFlag(s *session.Session, key string) bool {
	var value any
	if !s.Get(key, &value) {
		return false
	}
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v != ""
	}
	return true
}

// languageList is every language as the web app lists them: code, name,
// native name, flag and whether it is written right to left, sorted by
// the native name. It fails where sorting the list failed in JavaScript,
// on a name that is no text.
func languageList(bundle *i18n.Bundle) ([]*i18n.Object, error) {
	entries, err := bundle.AvailableList()
	if err != nil {
		return nil, fmt.Errorf("list the languages: %w", err)
	}
	out := make([]*i18n.Object, 0, len(entries))
	for _, entry := range entries {
		l := i18n.NewObject()
		for _, key := range []string{"code", "name", "native", "flag"} {
			// The bundle gives every language a code, and a name, native
			// name and flag that are not empty
			if v, ok := entry.Get(key); ok {
				l.Set(key, v)
			}
		}
		rtl, _ := entry.Get("rtl")
		l.Set("rtl", rtl == true)
		out = append(out, l)
	}
	return out, nil
}

// customRoleLabel is the label of a custom role, "" for any other role.
func customRoleLabel(role string) string {
	if custom, ok := auth.LookupCustomRole(role); ok {
		return custom.Label
	}
	return ""
}
