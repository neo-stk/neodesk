package settings

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	"github.com/neodeskapp/neodesk/neodesk-server/console/saml"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ssrfguard"
)

// Settings, Single sign-on, SAML (console/saml), and the switch that
// turns password sign-in off once single sign-on works (A286).

func (g *general) samlService() *saml.Service { return saml.New(g.d.Store, g.d.KV, nil) }

// samlBase is the console's address for SAML, as the sign-in uses it
// (routes/auth samlBase), and where it comes from: "oidc_panel_url" (the
// Console address in Single sign-on), the variable of the server's
// configuration (PANEL_PUBLIC_URL, PUBLIC_URL, PANEL_PUBLIC_HOST) or
// "request" for the address of the request.
func (g *general) samlBase(r *http.Request) (base, from string) {
	if g.d.Authn != nil {
		if v, _ := g.d.Authn.ServerConfig(r.Context(), "oidc.panel_url"); strings.TrimSpace(v) != "" {
			return strings.TrimRight(strings.TrimSpace(v), "/"), "oidc_panel_url"
		}
	}
	if public, from := g.publicBase(); public != "" {
		return public, from
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	if i := strings.IndexByte(host, ','); i >= 0 {
		host = host[:i]
	}
	scheme := "http"
	if kit.Secure(r) {
		scheme = "https"
	}
	return scheme + "://" + strings.TrimSpace(host), "request"
}

// publicBase is the console's address in the server's configuration (the
// mail service's GetPanelBaseURL) and the variable it comes from; "" when
// none is set.
func (g *general) publicBase() (base, from string) {
	if g.d.Mail == nil {
		return "", ""
	}
	base = strings.TrimRight(g.d.Mail.GetPanelBaseURL(), "/")
	switch {
	case base == "":
		return "", ""
	case g.getenv("PANEL_PUBLIC_URL") != "":
		return base, "PANEL_PUBLIC_URL"
	case g.getenv("PUBLIC_URL") != "":
		return base, "PUBLIC_URL"
	default:
		return base, "PANEL_PUBLIC_HOST"
	}
}

type samlSettings struct {
	saml.Config
	// IdP is what the imported metadata names; nil without metadata.
	IdP *saml.IdP `json:"idp"`
	// Console are the addresses to give the identity provider.
	Console saml.Addresses `json:"console"`
	// HTTPS: the console's address is HTTPS, which SAML needs.
	HTTPS bool `json:"https"`
	// ConsoleURL is the console's address the addresses are made of and
	// ConsoleFrom where it comes from (samlBase).
	ConsoleURL  string `json:"console_url"`
	ConsoleFrom string `json:"console_from"`
	// PublicURL is the console's address in the server's configuration
	// and PublicFrom its variable, "" when none is set. The panel warns
	// when the Console address of Single sign-on, which comes first,
	// differs from it.
	PublicURL  string `json:"public_url"`
	PublicFrom string `json:"public_from"`
}

// getSAML answers GET /api/settings/saml.
func (g *general) getSAML(w http.ResponseWriter, r *http.Request) {
	c, err := g.samlService().Load(r.Context())
	if err != nil {
		g.serverError(w, r, "SAML settings error", err)
		return
	}
	base, from := g.samlBase(r)
	public, publicFrom := g.publicBase()
	out := samlSettings{Config: c, Console: saml.AddressesAt(base), HTTPS: strings.HasPrefix(base, "https://"),
		ConsoleURL: base, ConsoleFrom: from, PublicURL: public, PublicFrom: publicFrom}
	if c.MetadataXML != "" {
		if _, info, err := saml.ParseMetadata([]byte(c.MetadataXML)); err == nil {
			out.IdP = &info
		}
	}
	kit.OK(w, r, out)
}

// samlFields are what PUT /api/settings/saml takes.
var samlFields = []string{"enabled", "display_name", "button_icon", "metadata_url", "metadata_xml", "attr_username", "attr_email",
	"attr_name", "attr_groups", "default_role", "group_role_map", "allow_signup"}

// saveSAML answers PUT /api/settings/saml with any of samlFields:
// metadata_xml is a metadata file's text, metadata_url a URL the console
// fetches it from now (both checked as identity provider metadata). SAML
// can be turned on only with metadata and a set console address, which the
// provider's answers are checked against. A server that has SAML on
// without one keeps it, with the address of the request. A value of the
// wrong type, an unknown role or metadata that does not pass is refused
// with 400.
func (g *general) saveSAML(w http.ResponseWriter, r *http.Request) {
	body := jsreq.Body(r)
	if refuseNothingToSave(w, r, body, samlFields...) {
		return
	}
	ctx := r.Context()
	svc := g.samlService()
	c, err := svc.Load(ctx)
	if err != nil {
		g.serverError(w, r, "SAML settings error", err)
		return
	}
	wasOn := c.Enabled
	bad := func(key string) {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, key, nil), "invalid_value")
	}
	text := func(name string, dst *string, limit int) bool {
		v := jsreq.Prop(body, name)
		if v == nil {
			return true
		}
		s, ok := v.(string)
		if !ok || len(s) > limit {
			bad("settings.saml_invalid_value")
			return false
		}
		*dst = strings.TrimSpace(s)
		return true
	}
	flag := func(name string, dst *bool) bool {
		v := jsreq.Prop(body, name)
		if v == nil {
			return true
		}
		b, ok := v.(bool)
		if !ok {
			bad("settings.saml_invalid_value")
			return false
		}
		*dst = b
		return true
	}
	var metaURL, metaXML string
	metaURLGiven, metaXMLGiven := jsreq.Prop(body, "metadata_url") != nil, jsreq.Prop(body, "metadata_xml") != nil
	if !text("display_name", &c.DisplayName, 100) || !text("attr_username", &c.AttrUsername, 300) ||
		!text("attr_email", &c.AttrEmail, 300) || !text("attr_name", &c.AttrName, 300) ||
		!text("attr_groups", &c.AttrGroups, 300) || !text("default_role", &c.DefaultRole, 40) ||
		!text("group_role_map", &c.GroupRoleMap, 10000) || !text("metadata_url", &metaURL, 2000) ||
		!text("metadata_xml", &metaXML, saml.MaxMetadataBytes) || !flag("enabled", &c.Enabled) ||
		!flag("allow_signup", &c.AllowSignup) {
		return
	}
	if v := jsreq.Prop(body, "button_icon"); v != nil {
		s, ok := v.(string)
		if !ok {
			bad("settings.saml_invalid_value")
			return
		}
		icon, err := auth.NormalizeButtonIcon(s)
		if err != nil {
			kit.JSON(w, r, http.StatusBadRequest, settingRefusal(r, err))
			return
		}
		c.ButtonIcon = icon
	}
	if c.DefaultRole != "" && (!auth.ValidRole(c.DefaultRole) || c.DefaultRole == auth.RolePro) {
		bad("settings.saml_invalid_role")
		return
	}
	switch {
	case metaXMLGiven && metaXML != "":
		if _, _, err := saml.ParseMetadata([]byte(metaXML)); err != nil {
			kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "settings.saml_metadata_invalid", kit.Vars("reason", err.Error())), "metadata_invalid")
			return
		}
		c.MetadataXML, c.MetadataURL = metaXML, ""
	case metaURLGiven && metaURL != "":
		raw, err := g.fetchMetadata(ctx, metaURL)
		if err == nil {
			_, _, err = saml.ParseMetadata(raw)
		}
		if err != nil {
			kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "settings.saml_metadata_invalid", kit.Vars("reason", err.Error())), "metadata_invalid")
			return
		}
		c.MetadataXML, c.MetadataURL = string(raw), metaURL
	case metaXMLGiven || metaURLGiven:
		// Both empty: the metadata goes, and SAML with it
		c.MetadataXML, c.MetadataURL, c.Enabled = "", "", false
	}
	if c.Enabled && c.MetadataXML == "" {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "settings.saml_needs_metadata", nil), "metadata_required")
		return
	}
	if _, from := g.samlBase(r); c.Enabled && !wasOn && from == "request" {
		text := kit.T(r, "settings.saml_needs_address", kit.Vars("setting", kit.T(r, "settings.oidc_panel_url", nil)))
		kit.FailCode(w, r, http.StatusBadRequest, text, "address_required")
		return
	}
	if err := svc.Save(ctx, c); err != nil {
		g.serverError(w, r, "SAML settings error", err)
		return
	}
	if err := g.d.LogAction(r, "saml_settings_changed", fmt.Sprintf("SAML: enabled %t, identity provider %s", c.Enabled, idpName(c))); err != nil {
		g.serverError(w, r, "SAML settings error", err)
		return
	}
	kit.OK(w, r, nil)
}

func idpName(c saml.Config) string {
	if c.MetadataXML == "" {
		return "none"
	}
	if _, info, err := saml.ParseMetadata([]byte(c.MetadataXML)); err == nil {
		return info.EntityID
	}
	return "unreadable"
}

// fetchMetadata fetches metadata from a URL an administrator gave:
// http or https, never this machine or a cloud metadata address
// (ssrfguard; private networks are allowed, where identity providers
// often are), at most saml.MaxMetadataBytes, in ten seconds. The
// connection goes to the address that was checked. Redirects are
// followed, up to five (authentik's metadata address answers 302 to its
// download address, #668), each target checked again; one from https to
// http is refused.
func (g *general) fetchMetadata(ctx context.Context, raw string) ([]byte, error) {
	return metadataFetcher{guard: &ssrfguard.Guard{}}.fetch(ctx, raw)
}

// maxMetadataRedirects is how many redirects a metadata fetch follows.
const maxMetadataRedirects = 5

// metadataFetcher fetches identity provider metadata through guard; dial
// opens the connections (a net.Dialer when nil).
type metadataFetcher struct {
	guard *ssrfguard.Guard
	dial  func(ctx context.Context, network, addr string) (net.Conn, error)
}

func (f metadataFetcher) fetch(ctx context.Context, raw string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	target := raw
	for hop := 0; ; hop++ {
		u, host, err := f.guard.CheckHTTPURL(ctx, target, ssrfguard.Options{AllowPrivate: true})
		if err != nil {
			if hop > 0 {
				return nil, fmt.Errorf("the redirect to %s: %w", target, err)
			}
			return nil, err
		}
		if len(host.Addresses) == 0 {
			return nil, errors.New("the host has no address")
		}
		res, err := f.get(ctx, u.Href, host.Addresses[0])
		if err != nil {
			return nil, err
		}
		switch res.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			location := res.Header.Get("Location")
			res.Body.Close()
			if location == "" {
				return nil, fmt.Errorf("%s answered %d without an address to go to", u.Href, res.StatusCode)
			}
			if hop == maxMetadataRedirects {
				return nil, fmt.Errorf("%s redirects more than %d times", raw, maxMetadataRedirects)
			}
			from, err := url.Parse(u.Href)
			if err != nil {
				return nil, err
			}
			next, err := from.Parse(location)
			if err != nil {
				return nil, fmt.Errorf("%s redirects to an address that can't be read: %w", u.Href, err)
			}
			if from.Scheme == "https" && next.Scheme != "https" {
				return nil, fmt.Errorf("%s redirects from https to %s", u.Href, next.String())
			}
			target = next.String()
			continue
		case http.StatusOK:
		default:
			res.Body.Close()
			return nil, fmt.Errorf("%s answered %d", u.Href, res.StatusCode)
		}
		defer res.Body.Close()
		return io.ReadAll(io.LimitReader(res.Body, saml.MaxMetadataBytes+1))
	}
}

// get sends one GET to href over a connection to address, the checked
// address of its host, without following a redirect.
func (f metadataFetcher) get(ctx context.Context, href, address string) (*http.Response, error) {
	dial := f.dial
	if dial == nil {
		dialer := &net.Dialer{Timeout: 5 * time.Second}
		dial = dialer.DialContext
	}
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				_, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				return dial(ctx, network, net.JoinHostPort(address, port))
			},
			TLSHandshakeTimeout: 5 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, href, nil)
	if err != nil {
		return nil, err
	}
	return client.Do(req)
}

// getSAMLTest answers GET /api/settings/saml/test: the caller's last
// test sign-in (GET /api/auth/saml/test starts one), null for none.
func (g *general) getSAMLTest(w http.ResponseWriter, r *http.Request) {
	res, err := g.samlService().LastTest(r.Context(), kit.UserID(r))
	if err != nil {
		g.serverError(w, r, "SAML test error", err)
		return
	}
	kit.OK(w, r, res)
}

// passwordSignIn is the answer of GET /api/settings/password-signin.
type passwordSignIn struct {
	// Off: nobody signs in with a password (A286).
	Off bool `json:"off"`
	// MayTurnOff says the caller may turn it off now; Why says why not:
	// "role" (only a super admin), "no_sso" (neither SAML nor OIDC is on),
	// "no_test" (no single sign-on worked in the caller's session yet).
	MayTurnOff bool   `json:"may_turn_off"`
	Why        string `json:"why,omitempty"`
}

// passwordSignInState works out the answer for the caller.
func (g *general) passwordSignInState(r *http.Request) (passwordSignIn, error) {
	ctx := r.Context()
	var out passwordSignIn
	off, err := g.d.Authn.PasswordSignInOff(ctx)
	if err != nil {
		return out, err
	}
	out.Off = off
	role := ""
	if u := kit.Session(r).User(); u != nil {
		role = u.Role
	}
	samlCfg, err := g.samlService().Load(ctx)
	if err != nil {
		return out, err
	}
	oidcOn, err := g.d.Authn.ServerConfig(ctx, "oidc.enabled")
	if err != nil {
		return out, err
	}
	worked, err := g.samlService().TestWorked(ctx, kit.UserID(r))
	if err != nil {
		return out, err
	}
	var method string
	kit.Session(r).Get("authMethod", &method)
	switch {
	case !auth.IsSuperAdminRole(role):
		out.Why = "role"
	case !(samlCfg.Enabled && samlCfg.MetadataXML != "") && oidcOn != "true":
		out.Why = "no_sso"
	case !worked && method != "saml" && method != "oidc":
		out.Why = "no_test"
	default:
		out.MayTurnOff = true
	}
	return out, nil
}

// getPasswordSignIn answers GET /api/settings/password-signin.
func (g *general) getPasswordSignIn(w http.ResponseWriter, r *http.Request) {
	out, err := g.passwordSignInState(r)
	if err != nil {
		g.serverError(w, r, "Password sign-in setting error", err)
		return
	}
	kit.OK(w, r, out)
}

// setPasswordSignIn answers PUT /api/settings/password-signin with
// {off}: true turns password sign-in off for everyone, which only a super
// admin may do, with SAML or OIDC on and a single sign-on that worked in
// the caller's own session (a SAML test in the last 30 minutes, or a
// session that signed in through the provider). false turns it back on.
// Both write an audit entry and mail the super admins; the state it is in
// already answers 200 and changes nothing.
func (g *general) setPasswordSignIn(w http.ResponseWriter, r *http.Request) {
	body := jsreq.Body(r)
	if refuseNothingToSave(w, r, body, "off") {
		return
	}
	off, ok := jsreq.Prop(body, "off").(bool)
	if !ok {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "settings.saml_invalid_value", nil), "invalid_value")
		return
	}
	state, err := g.passwordSignInState(r)
	if err != nil {
		g.serverError(w, r, "Password sign-in setting error", err)
		return
	}
	if off == state.Off {
		// Nothing changes: no audit entry, no mail
		kit.OK(w, r, nil)
		return
	}
	if off && !state.MayTurnOff {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "settings.saml_password_off_"+state.Why, nil), "password_signin_"+state.Why)
		return
	}
	// Straight into server_config, where every sign-in path reads it
	if _, err := g.d.Store.Exec(r.Context(), `INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
		authn.PasswordSignInOffKey, fmt.Sprint(off)); err != nil {
		g.serverError(w, r, "Password sign-in setting error", err)
		return
	}
	action, details := "password_signin_on", "Password sign-in turned back on"
	if off {
		action, details = "password_signin_off", "Password sign-in turned off for everyone"
	}
	if err := g.d.LogAction(r, action, details); err != nil {
		g.serverError(w, r, "Password sign-in setting error", err)
		return
	}
	if g.passwordNotices != nil {
		g.passwordNotices(r.Context(), off, "console")
	}
	kit.OK(w, r, nil)
}

// passwordSignInNoticeLoop mails the super admins when the server's
// command line turned password sign-in back on (cli.PasswordSignIn leaves
// a note in server_config). Of several instances, the one that deletes
// the note sends the mails.
func (g *general) passwordSignInNoticeLoop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			g.passwordSignInNotice(ctx)
		}
	}
}

func (g *general) passwordSignInNotice(ctx context.Context) {
	// Every 30 seconds on every instance, and the note is almost never
	// there: ask a read connection first and leave the write connection to
	// work (store.DB.Exists).
	if note, err := g.d.Store.Exists(ctx, `SELECT 1 FROM server_config WHERE key = ?`, "password_signin_notice"); err != nil || !note {
		return
	}
	res, err := g.d.Store.Exec(ctx, `DELETE FROM server_config WHERE key = ?`, "password_signin_notice")
	if err != nil {
		return
	}
	if n, _ := res.RowsAffected(); n == 1 && g.passwordNotices != nil {
		g.passwordNotices(ctx, false, "server")
	}
}
