package mail

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	netmail "net/mail"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/renamed"
)

// The three functions in this file are the handlers of the SMTP settings
// routes (GET, PUT and POST .../smtp/test, mounted by the automation and
// the settings group; the GET also answers the commercialization group's
// smtp-status). A route calls one with what it has of the request and
// sends the Answer: kit.JSON(w, r, a.Status, a.Body). The guards (sign-in,
// the permission server.config) stay with the route.

// Answer is what a settings handler tells its route to do.
type Answer struct {
	// Status is the HTTP status.
	Status int
	// Body marshals to the JSON the Node console sent, member for member.
	Body any
	// Audit is the audit log entry to write, nil for none. The route
	// writes it for the signed-in account and the client's address and
	// ignores a failure.
	Audit *AuditEntry
	// LogError is the line the Node console printed with console.error
	// under "[Settings]" for a 500, without that prefix; "" when there is
	// nothing to log.
	LogError string
}

// AuditEntry is an entry for the audit log.
type AuditEntry struct {
	Action  string
	Details string
}

type errorBody struct {
	Error string `json:"error"`
}

// Refusal is the reason of a refused request (status 400), "" for any
// other answer.
func (a Answer) Refusal() string {
	if body, ok := a.Body.(errorBody); ok && a.Status == http.StatusBadRequest {
		return body.Error
	}
	return ""
}

func serverError(what string, err error) Answer {
	return Answer{
		Status:   http.StatusInternalServerError,
		Body:     errorBody{Error: "Internal server error"},
		LogError: what + " " + jsbind.Message(err),
	}
}

// GetSMTPSettings answers the configuration in use for the settings page:
// {"configured":false}, or the configuration with "********" in place of a
// password (see Config.MarshalJSON). The password itself is never in the
// answer. Settings that could not be read are a 500, not "not configured".
func (s *Service) GetSMTPSettings(ctx context.Context) Answer {
	cfg, _, err := s.loadSMTP(ctx)
	if err != nil {
		return serverError("Get SMTP settings error:", err)
	}
	if cfg == nil {
		return Answer{Status: http.StatusOK, Body: json.RawMessage(`{"configured":false}`)}
	}
	return Answer{Status: http.StatusOK, Body: cfg}
}

// storedConfig is the stored row as the save handler reads it: whatever
// JSON value it holds, undefined when the row is missing, empty or no
// JSON.
func (s *Service) storedConfig(ctx context.Context) (jsjson.Value, error) {
	text, ok, err := getSetting(ctx, s.opts.DB, settingKey)
	if err != nil {
		return jsjson.Value{}, err
	}
	if !ok || text == "" {
		return jsjson.Value{}, nil
	}
	doc, err := parseJSON(text)
	if err != nil {
		return jsjson.Value{}, nil
	}
	return doc, nil
}

func bodyValue(body middleware.JSONObject, name string) jsjson.Value {
	raw := body.Raw(name)
	if raw == nil {
		return jsjson.Value{}
	}
	v, err := parseJSON(string(raw))
	if err != nil {
		return jsjson.Value{}
	}
	return v
}

// PutSMTPSettings saves the configuration a request sends and answers
// {"success":true} with the audit entry "smtp_config_updated".
//
// body is req.body. A member the body leaves out keeps the value stored
// so far, so a save changes only what it names; null and "" are values
// and clear a member. Each member has to have its type, and the first one
// that has not is answered with 400 {"error":"..."}: "SMTP host is
// required" for a host that is missing (with none stored), blank or
// another empty value, else "Invalid <member>"; then a save without a
// sender is answered "SMTP sender is required" and one of more than 998
// characters "SMTP sender is too long", a save that would keep the stored
// password for another host, port or user is answered "SMTP password is
// required when the host, port or user changes", and one that would keep
// it while it turns the certificate check off "SMTP password is required
// when tls_verify is turned off". What is stored:
//
//	host         text, without the white space around it
//	port         a whole number from 1 to 65535, or text of its digits,
//	             stored as the number; 587 when null or missing with
//	             none stored
//	secure       true or false; false when missing with none stored
//	user         text; "" when null or missing with none stored
//	pass         text, "" for none; when missing, null or "********",
//	             the password stored so far when host, port and user
//	             are the stored ones and the certificate check stays on
//	             or was off, else ""
//	from         one address, alone or with a name ("NeoDesk
//	             <neodesk@example.org>"), of at most 998 characters;
//	             else "Invalid from"
//	alert_email  plain addresses separated by commas (PlainAddressList),
//	             without the white space around them; "" when null or
//	             missing with none stored
//	tls_verify   true or false when the request or the stored row has
//	             the member, left out when neither has
//
// A failing database answers 500 {"error":"Internal server error"}.
func (s *Service) PutSMTPSettings(ctx context.Context, body middleware.JSONObject) Answer {
	const failed = "SMTP update error:"
	if refused := renamed.Refusal(renamed.SMTPSettings, body.Has); refused != "" {
		return Answer{Status: http.StatusBadRequest, Body: errorBody{Error: refused}}
	}
	existing, err := s.storedConfig(ctx)
	if err != nil {
		return serverError(failed, err)
	}
	config, refused := nextConfig(body, existing, s.opts.TLSVerify)
	if refused != "" {
		return Answer{Status: http.StatusBadRequest, Body: errorBody{Error: refused}}
	}
	if err := store.SetSetting(ctx, s.opts.DB, settingKey, stringify(config)); err != nil {
		return serverError(failed, err)
	}
	s.ResetTransporter()
	return Answer{
		Status: http.StatusOK,
		Body:   json.RawMessage(`{"success":true}`),
		Audit: &AuditEntry{
			Action:  "smtp_config_updated",
			Details: "SMTP: " + jsjson.WellFormed(config.Get("host").Str()) + ":" + jsbind.NumberString(config.Get("port").Float()),
		},
	}
}

// nextConfig is the configuration to store for a request, given what is
// stored so far (any JSON value, or undefined) and whether the console
// checks the certificate of settings that do not say (Options.TLSVerify),
// or the reason the request is refused.
func nextConfig(body middleware.JSONObject, existing jsjson.Value, defaultVerify bool) (config jsjson.Value, refused string) {
	// sent is a member of the body, or the stored one when the body leaves
	// it out (#667); the password has its own rule below. A body that
	// names none of the members (a list, a form without them) takes
	// nothing from the stored row and is refused as before.
	stored := jsjson.Value{}
	for _, name := range smtpMembers {
		if body.Raw(name) != nil {
			stored = existing
			break
		}
	}
	sent := func(name string) jsjson.Value {
		if v := bodyValue(body, name); v.Kind() != jsjson.Undefined {
			return v
		}
		return stored.Get(name)
	}
	host := sent("host")
	switch {
	case host.Kind() == jsjson.String && jsbind.Trim(host.Str()) != "":
	case host.Kind() == jsjson.String || !host.Truthy():
		return jsjson.Value{}, "SMTP host is required"
	default:
		return jsjson.Value{}, "Invalid host"
	}
	port, ok := savedPort(sent("port"))
	if !ok {
		return jsjson.Value{}, "Invalid port"
	}
	secure := sent("secure")
	if secure.Kind() != jsjson.Undefined && secure.Kind() != jsjson.Bool {
		return jsjson.Value{}, "Invalid secure"
	}
	// The members that are text, "" when missing or null
	texts := map[string]string{}
	for _, name := range []string{"user", "pass", "from", "alert_email"} {
		v := sent(name)
		if name == "pass" {
			v = bodyValue(body, name)
		}
		switch v.Kind() {
		case jsjson.Undefined, jsjson.Null:
		case jsjson.String:
			texts[name] = v.Str()
		default:
			return jsjson.Value{}, "Invalid " + name
		}
	}
	alertEmail := jsbind.Trim(texts["alert_email"])
	if !PlainAddressList(alertEmail) {
		return jsjson.Value{}, "Invalid alert_email"
	}
	tlsVerify := sent(tlsVerifyMember)
	if tlsVerify.Kind() != jsjson.Undefined && tlsVerify.Kind() != jsjson.Bool {
		return jsjson.Value{}, "Invalid tls_verify"
	}
	if jsbind.Trim(texts["from"]) == "" {
		return jsjson.Value{}, "SMTP sender is required"
	}
	if utf8.RuneCountInString(texts["from"]) > maxFromLength {
		return jsjson.Value{}, "SMTP sender is too long"
	}
	// A sender that is no address was saved, and mails then went out
	// without a From line (BUGS L406)
	if _, err := netmail.ParseAddress(jsbind.Trim(texts["from"])); err != nil {
		return jsjson.Value{}, "Invalid from"
	}
	// The password stays what it was for the mask or no password member at
	// all, but only for the server and the account it was given for, with
	// the server's certificate checked as before: it is never sent to
	// another host, port or user, or to a server whose certificate is no
	// longer checked. An empty password removes it.
	pass := jsjson.OfText(texts["pass"])
	if given := bodyValue(body, "pass"); given.Kind() != jsjson.String || given.Str() == MaskedPass {
		pass = jsjson.OfText("")
		if kept := existing.Get("pass"); kept.Truthy() {
			if !sameAccount(existing, jsbind.Trim(host.Str()), port, texts["user"]) {
				return jsjson.Value{}, RefusalPasswordRequired
			}
			if verifies(existing.Get(tlsVerifyMember), defaultVerify) && !verifies(tlsVerify, defaultVerify) {
				return jsjson.Value{}, RefusalPasswordRequiredUnverified
			}
			pass = kept
		}
	}
	config = jsjson.Value{}.With("host", jsjson.OfText(jsbind.Trim(host.Str()))).With("port", jsjson.OfNumber(port)).
		With("secure", jsjson.OfBool(secure.Truthy())).With("user", jsjson.OfText(texts["user"])).With("pass", pass).
		With("from", jsjson.OfText(texts["from"])).With("alert_email", jsjson.OfText(alertEmail))
	if tlsVerify.Kind() == jsjson.Bool {
		config = config.With(tlsVerifyMember, tlsVerify)
	}
	return config, ""
}

// smtpMembers are the members of the SMTP settings a save takes.
var smtpMembers = []string{"host", "port", "secure", "user", "pass", "from", "alert_email", tlsVerifyMember}

// maxFromLength is the longest sender a save takes, in characters: the
// longest line a mail header may have.
const maxFromLength = 998

// RefusalPasswordRequired refuses a save that keeps the stored password
// while it changes the host, the port or the user.
const RefusalPasswordRequired = "SMTP password is required when the host, port or user changes"

// RefusalPasswordRequiredUnverified refuses a save that keeps the stored
// password while it turns the certificate check off.
const RefusalPasswordRequiredUnverified = "SMTP password is required when tls_verify is turned off"

// verifies is whether settings with this tlsVerify member check the mail
// server's certificate: the flag when it is one, else the console's
// default (Service.tlsVerify).
func verifies(tlsVerify jsjson.Value, defaultVerify bool) bool {
	if tlsVerify.Kind() == jsjson.Bool {
		return tlsVerify.Truthy()
	}
	return defaultVerify
}

// sameAccount reports whether the stored configuration has the host, the
// port and the user of a save. A port the stored row does not have is 587,
// a user it does not have is "".
func sameAccount(existing jsjson.Value, host string, port float64, user string) bool {
	if h := existing.Get("host"); h.Kind() != jsjson.String || h.Str() != host {
		return false
	}
	switch p := existing.Get("port"); {
	case p.Kind() == jsjson.Number:
		if p.Float() != port {
			return false
		}
	case p.Truthy() || port != 587:
		return false
	}
	switch u := existing.Get("user"); {
	case u.Kind() == jsjson.String:
		return u.Str() == user
	default:
		return !u.Truthy() && user == ""
	}
}

// savedPort reads the port of a save: a whole number from 1 to 65535, or
// text of its digits; 587 when the request has none (missing or null).
func savedPort(v jsjson.Value) (float64, bool) {
	n := math.NaN()
	switch v.Kind() {
	case jsjson.Undefined, jsjson.Null:
		return 587, true
	case jsjson.Number:
		n = v.Float()
	case jsjson.String:
		if v.Str() != "" && strings.Trim(v.Str(), "0123456789") == "" {
			n, _ = strconv.ParseFloat(v.Str(), 64)
		}
	}
	return n, n == math.Trunc(n) && n >= 1 && n <= 65535
}

// TestSMTPSettings tests the connection to the mail server of the
// configuration in use and answers the TestResult.
func (s *Service) TestSMTPSettings(ctx context.Context) Answer {
	result, _ := s.TestConnection(ctx)
	return Answer{Status: http.StatusOK, Body: result}
}
