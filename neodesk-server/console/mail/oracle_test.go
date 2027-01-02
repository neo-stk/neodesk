package mail

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	netmail "net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The recordings in testdata (testdata/README.md) hold the Node console's
// emailService and smtpSettingsHandlers on the real database adapter,
// with nodemailer replaced by a stub, and the real nodemailer asked what
// it would do with each set of options.

type oracleProbe struct {
	Crash   string `json:"crash"`
	Error   string `json:"error"`
	Connect *struct {
		TLS                bool   `json:"tls"`
		Host               string `json:"host"`
		Port               string `json:"port"`
		Threw              string `json:"threw"`
		RejectUnauthorized string `json:"rejectUnauthorized"`
	} `json:"connect"`
	Derived struct {
		Host   string `json:"host"`
		Port   string `json:"port"`
		Secure bool   `json:"secure"`
		Threw  string `json:"threw"`
	} `json:"derived"`
	Auth *struct {
		User string `json:"user"`
		Pass string `json:"pass"`
	} `json:"auth"`
}

type oracleTransport struct {
	Options string      `json:"options"`
	Probe   oracleProbe `json:"probe"`
}

type oracleText struct {
	Text   *string `json:"text"`
	Throws *string `json:"throws"`
}

type oracleStep struct {
	Op string `json:"op"`

	// state, env
	Stored *string           `json:"stored"`
	Env    map[string]string `json:"env"`
	Cfg    struct {
		SMTPTLSVerify bool   `json:"smtpTlsVerify"`
		Host          string `json:"host"`
		Port          int    `json:"port"`
		HTTPRedirect  bool   `json:"httpRedirect"`
	} `json:"cfg"`

	// what the mail server does
	Verify    *string `json:"verify"`
	SendError *string `json:"sendError"`

	// inputs
	Mail    map[string]string `json:"mail"`
	Alert   map[string]string `json:"alert"`
	Rule    map[string]string `json:"rule"`
	Help    map[string]string `json:"help"`
	To      string            `json:"to"`
	Folder  string            `json:"folder"`
	Request *string           `json:"request"`
	Args    []string          `json:"args"`

	// what Node answered
	Config      string          `json:"config"`
	AlertEmail  oracleText      `json:"alertEmail"`
	Status      int             `json:"status"`
	Body        string          `json:"body"`
	Ret         json.RawMessage `json:"ret"`
	Throws      *string         `json:"throws"`
	URL         string          `json:"url"`
	StoredAfter *string         `json:"storedAfter"`
	Audit       [][]string      `json:"audit"`
	Logs        [][2]string     `json:"logs"`
	Created     []oracleTransport
	Used        *oracleTransport `json:"used"`
	Verified    int              `json:"verified"`
	Sent        []struct {
		From     string     `json:"from"`
		FromText oracleText `json:"fromText"`
		To       string     `json:"to"`
		Subject  string     `json:"subject"`
		Text     string     `json:"text"`
		HTML     string     `json:"html"`
	} `json:"sent"`
	Rows   [][]string `json:"rows"`
	SentAt []string   `json:"sentAt"`
}

func readGzip(t testing.TB, name string, into any) {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(unzipped)
	if err != nil {
		t.Fatal(err)
	}
	// The recording names the certificate check tlsVerify, its name before
	// 4.0.0 (docs/api-renames-4.0.0.md)
	raw = []byte(namesNow.Replace(string(raw)))
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// namesNow puts the recording's old member name, also inside the JSON
// texts it holds, and the errors that named it under the name now.
var namesNow = strings.NewReplacer(`"tlsVerify"`, `"tls_verify"`, `\"tlsVerify\"`, `\"tls_verify\"`,
	"Invalid tlsVerify", "Invalid tls_verify", "when tlsVerify is turned off", "when tls_verify is turned off")

// bodyOf is req.body for a JSON request with the given text.
func bodyOf(raw string) middleware.JSONObject {
	var body middleware.JSONObject
	steps := middleware.Bodies(middleware.BodyOptions{})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body = middleware.Body(r)
	}))
	req := httptest.NewRequest("POST", "/", strings.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	steps.ServeHTTP(httptest.NewRecorder(), req)
	return body
}

// bindValue is a step's input value: JSON text, or one of the words JSON
// lacks.
func bindValue(t testing.TB, text string) jsbind.Value {
	t.Helper()
	switch text {
	case "", "undefined":
		return jsbind.Undefined
	case "NaN":
		return jsbind.Number(math.NaN())
	}
	body := bodyOf(`{"v":` + text + `}`)
	if !body.Has("v") {
		t.Fatalf("input %q is no JSON", text)
	}
	return jsbind.Of(body.Get("v"))
}

// dumpValue writes a value as the recordings wrote it: JSON plus the words
// undefined, NaN, -0 and Infinity.
func dumpValue(v jsjson.Value) string {
	switch v.Kind() {
	case jsjson.Undefined:
		return "undefined"
	case jsjson.Number:
		switch {
		case math.IsNaN(v.Float()):
			return "NaN"
		case v.Float() == 0 && math.Signbit(v.Float()):
			return "-0"
		}
		return jsbind.NumberString(v.Float())
	case jsjson.Array:
		parts := make([]string, len(v.Items()))
		for i, item := range v.Items() {
			parts[i] = dumpValue(item)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case jsjson.Object:
		var parts []string
		for _, key := range v.Keys() {
			parts = append(parts, string(jsjson.AppendQuoted(nil, key))+":"+dumpValue(v.Get(key)))
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	return stringify(v)
}

// dumped reads a dump of the oracle back. ok is false for the dumps that
// are no JSON (undefined, NaN and -0 inside a list or an object).
func dumped(text string) (jsjson.Value, bool) {
	switch text {
	case "undefined":
		return jsjson.Value{}, true
	case "NaN":
		return jsjson.OfNumber(math.NaN()), true
	case "-0":
		return jsjson.OfNumber(math.Copysign(0, -1)), true
	case "Infinity":
		return jsjson.OfNumber(math.Inf(1)), true
	case "-Infinity":
		return jsjson.OfNumber(math.Inf(-1)), true
	}
	v, err := parseJSON(text)
	return v, err == nil
}

type sendCall struct {
	settings Settings
	mail     Outgoing
}

type fakeTransport struct {
	sendErr, verifyErr error
	sends              []sendCall
	verifies           []Settings
}

func (f *fakeTransport) Send(_ context.Context, settings Settings, mail Outgoing) error {
	f.sends = append(f.sends, sendCall{settings, mail})
	return f.sendErr
}

func (f *fakeTransport) Verify(_ context.Context, settings Settings) error {
	f.verifies = append(f.verifies, settings)
	return f.verifyErr
}

type logLines struct{ lines [][2]string }

func (l *logLines) add(level string, args []any) {
	parts := make([]string, len(args))
	for i, arg := range args {
		parts[i], _ = arg.(string)
	}
	l.lines = append(l.lines, [2]string{level, strings.Join(parts, " ")})
}
func (l *logLines) Info(args ...any)  { l.add("info", args) }
func (l *logLines) Warn(args ...any)  { l.add("warn", args) }
func (l *logLines) Error(args ...any) { l.add("error", args) }

// replay holds what a recording's steps work on.
type replay struct {
	t         *testing.T
	db        *store.DB
	env       map[string]string
	service   *Service
	transport *fakeTransport
	log       *logLines
	counts    map[string]int
	// refusedSave is set after a save the Go console refused and Node
	// stored, until the next state
	refusedSave bool
	// build is the mail of an alert or help request step for one
	// recipient, nil for the other steps
	build func(addr string) brandmail.Mail
}

func (r *replay) setState(step oracleStep) {
	ctx := context.Background()
	if step.Stored == nil {
		if _, err := r.db.Exec(ctx, "DELETE FROM settings WHERE key = ?", settingKey); err != nil {
			r.t.Fatal(err)
		}
	} else if err := store.SetSetting(ctx, r.db, settingKey, *step.Stored); err != nil {
		r.t.Fatal(err)
	}
	r.setEnv(step.Env)
	r.transport = &fakeTransport{}
	r.log = &logLines{}
	r.service = New(Options{
		DB:        r.db,
		Transport: r.transport,
		Getenv:    func(name string) string { return r.env[name] },
		TLSVerify: step.Cfg.SMTPTLSVerify,
		Port:      step.Cfg.Port,
		Logger:    r.log,
	})
}

// setEnv gives the console a step's environment. SMTP_SECURE takes every
// on value, where Node took only "true" (BUGS L84): the replay gives the
// on values Node read as off as "false", and
// TestSMTPSecureFromTheEnvironmentIsASwitch checks the new reading.
func (r *replay) setEnv(env map[string]string) {
	r.env = env
	if smtpSecureOnValues[env["SMTP_SECURE"]] {
		r.env = maps.Clone(env)
		r.env["SMTP_SECURE"] = "false"
		r.counts["L84: an SMTP_SECURE on value Node read as off"]++
	}
}

var tlsOption = regexp.MustCompile(`"tls":\{"rejectUnauthorized":(true|false)\}\}$`)

// refusal is the error nodemailer failed with before it had a connection,
// or "" when it connected.
func (p oracleProbe) refusal() (string, bool) {
	switch {
	case p.Crash != "":
		return p.Crash, true
	case p.Connect == nil || p.Connect.Threw != "":
		return p.Error, true
	}
	return "", false
}

// storedTLSVerifyIsNoFlag reports whether the configuration in use has a
// tlsVerify that is neither true nor false. Node read such a value by its
// truth; the Go console takes the default for it (BUGS EM1), and leaves it
// out of the settings answer.
func (r *replay) storedTLSVerifyIsNoFlag() bool {
	cfg := r.service.LoadSMTPConfig(context.Background())
	if cfg == nil {
		return false
	}
	v := cfg.get(tlsVerifyMember)
	if v.Kind() == jsjson.Undefined || v.Kind() == jsjson.Bool {
		return false
	}
	r.counts["EM1: a stored tlsVerify that is no flag"]++
	return true
}

// invalidConfig reports whether the configuration in use has a host that
// is no text or a port that is set and no number, or text of a number,
// that is whole and from 1 to 65535 (BUGS EM4).
func (r *replay) invalidConfig() bool {
	cfg := r.service.LoadSMTPConfig(context.Background())
	if cfg == nil {
		return false
	}
	port := cfg.get("port")
	n, err := port.Num()
	goodPort := (port.Kind() == jsjson.Number || port.Kind() == jsjson.String) && err == nil && n == math.Trunc(n) && n >= 1 && n <= 65535
	return cfg.get("host").Kind() != jsjson.String || port.Truthy() && !goodPort
}

// refusedForCause reports whether a save's request has the fault its
// refusal names (BUGS EM5): read with encoding/json, a member of another
// type than the save takes.
func refusedForCause(request, message string) bool {
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(request), &members); err != nil {
		return message == "SMTP host is required"
	}
	text := func(name string) (string, bool) {
		var s string
		err := json.Unmarshal(members[name], &s)
		return s, err == nil && len(members[name]) > 0 && members[name][0] == '"'
	}
	missing := func(name string) bool {
		raw, ok := members[name]
		return !ok || string(raw) == "null"
	}
	number := func(name string) (float64, bool) {
		raw := string(members[name])
		if raw == "" || !strings.ContainsAny(raw[:1], "-0123456789") {
			return 0, false
		}
		n, err := strconv.ParseFloat(raw, 64)
		return n, err == nil
	}
	switch message {
	case "SMTP host is required":
		host, isText := text("host")
		n, isNumber := number("host")
		raw := string(members["host"])
		return missing("host") || isText && jsbind.Trim(host) == "" || isNumber && n == 0 || raw == "false"
	case "Invalid host":
		_, isText := text("host")
		n, isNumber := number("host")
		raw := string(members["host"])
		return !missing("host") && !isText && !(isNumber && n == 0) && raw != "false"
	case "Invalid port":
		if missing("port") {
			return false
		}
		n, isNumber := number("port")
		if digits, isText := text("port"); isText {
			isNumber = digits != "" && strings.Trim(digits, "0123456789") == ""
			n, _ = strconv.ParseFloat(digits, 64)
		}
		return !isNumber || n != math.Trunc(n) || n < 1 || n > 65535
	case "Invalid secure", "Invalid tls_verify":
		raw, ok := members[strings.TrimPrefix(message, "Invalid ")]
		return ok && string(raw) != "true" && string(raw) != "false"
	case "Invalid user", "Invalid pass", "Invalid from":
		name := strings.TrimPrefix(message, "Invalid ")
		value, isText := text(name)
		if name == "from" && isText {
			// BUGS L406: a sender that is no address
			_, err := netmail.ParseAddress(jsbind.Trim(value))
			return jsbind.Trim(value) != "" && err != nil
		}
		return !missing(name) && !isText
	case "Invalid alert_email":
		emails, isText := text("alert_email")
		return !missing("alert_email") && (!isText || !PlainAddressList(jsbind.Trim(emails)))
	case "SMTP sender is required":
		// BUGS EM9
		from, isText := text("from")
		return missing("from") || isText && jsbind.Trim(from) == ""
	case "SMTP sender is too long":
		// BUGS RV36
		from, isText := text("from")
		return isText && utf8.RuneCountInString(from) > maxFromLength
	}
	return false
}

// keptForAnotherAccount reports whether Node stored the password of the
// row before a save with another host, port or user (BUGS RV33).
func keptForAnotherAccount(before, after string) bool {
	old, err := parseJSON(before)
	if err != nil {
		return false
	}
	saved, err := parseJSON(after)
	if err != nil {
		return false
	}
	pass := old.Get("pass")
	return pass.Truthy() && stringify(saved.Get("pass")) == stringify(pass) &&
		(stringify(saved.Get("host")) != stringify(old.Get("host")) || stringify(saved.Get("port")) != stringify(old.Get("port")) || stringify(saved.Get("user")) != stringify(old.Get("user")))
}

// leavesOutStored reports whether a save names some of the SMTP members
// but leaves out one the stored row has, other than the password (#667).
func leavesOutStored(request, before string) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal([]byte(request), &members) != nil {
		return false
	}
	old, err := parseJSON(before)
	if err != nil {
		return false
	}
	named, left := false, false
	for _, name := range smtpMembers {
		_, sent := members[name]
		named = named || sent
		if !sent && name != "pass" && old.Get(name).Kind() != jsjson.Undefined {
			left = true
		}
	}
	return named && left
}

// keptLeftOut reports whether the row the Go console stored has, for
// each member a save left out, the value of the row before (#667).
func keptLeftOut(request, before, after string) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal([]byte(request), &members) != nil {
		return false
	}
	old, err1 := parseJSON(before)
	saved, err2 := parseJSON(after)
	if err1 != nil || err2 != nil {
		return false
	}
	for _, name := range smtpMembers {
		if _, sent := members[name]; sent || name == "pass" {
			continue
		}
		was, is := old.Get(name), saved.Get(name)
		switch {
		case was.Kind() == jsjson.Undefined:
		case name == "port":
			if p, _ := savedPort(was); is.Float() != p {
				return false
			}
		case was.Kind() == jsjson.String:
			if is.Kind() != jsjson.String || is.Str() != jsbind.Trim(was.Str()) && is.Str() != was.Str() {
				return false
			}
		case was.Kind() == jsjson.Null:
		default:
			if stringify(is) != stringify(was) {
				return false
			}
		}
	}
	return true
}

// clearedForEmpty reports whether a save sent an empty password, Node
// stored the password of the row before, and the Go console stored the
// same row with no password (BUGS RV40).
func clearedForEmpty(request, before, stored, nodeStored string) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal([]byte(request), &members) != nil || string(members["pass"]) != `""` {
		return false
	}
	old, err := parseJSON(before)
	if err != nil || !old.Get("pass").Truthy() {
		return false
	}
	got, err := parseJSON(stored)
	if err != nil || stringify(got.Get("pass")) != `""` {
		return false
	}
	return stringify(got.With("pass", old.Get("pass"))) == nodeStored
}

// tlsVerifyMemberRx is the member a settings answer ends with when the
// stored configuration has a tlsVerify.
var tlsVerifyMemberRx = regexp.MustCompile(`,"tls_verify":(true|false)\}$`)

// wantSettings is what the recording says nodemailer connected with.
func (r *replay) wantSettings(used oracleTransport) (Settings, bool) {
	var want Settings
	host, ok := dumped(used.Probe.Derived.Host)
	if !ok || host.Kind() != jsjson.String {
		r.t.Fatalf("nodemailer connected with the host %s", used.Probe.Derived.Host)
	}
	want.Host = jsjson.WellFormed(host.Str())
	port, err := strconv.Atoi(used.Probe.Derived.Port)
	if err != nil {
		r.t.Fatalf("nodemailer connected with the port %s", used.Probe.Derived.Port)
	}
	if used.Probe.Connect.Port != used.Probe.Derived.Port {
		r.t.Fatalf("port %s at the socket, %s in the connection", used.Probe.Connect.Port, used.Probe.Derived.Port)
	}
	want.Port = port
	want.Secure = used.Probe.Derived.Secure
	if used.Probe.Connect.TLS != want.Secure {
		r.t.Fatalf("secure %v but TLS %v", want.Secure, used.Probe.Connect.TLS)
	}
	m := tlsOption.FindStringSubmatch(used.Options)
	if m == nil {
		r.t.Fatalf("no tls option in %s", used.Options)
	}
	want.TLSVerify = m[1] == "true"
	if want.Secure && used.Probe.Connect.RejectUnauthorized != m[1] {
		r.t.Fatalf("rejectUnauthorized %s at the socket, %s in the options", used.Probe.Connect.RejectUnauthorized, m[1])
	}
	if r.storedTLSVerifyIsNoFlag() {
		want.TLSVerify = r.service.opts.TLSVerify
	}
	if auth := used.Probe.Auth; auth != nil {
		user, okUser := dumped(auth.User)
		pass, okPass := dumped(auth.Pass)
		if !okUser || !okPass {
			r.t.Fatalf("credentials %s %s", auth.User, auth.Pass)
		}
		userText, errUser := user.Text()
		passText, errPass := pass.Text()
		if errUser != nil || errPass != nil {
			// nodemailer would have failed at the AUTH command, which no
			// recording reaches. The service refuses up front.
			r.counts["credentials that are no text"]++
			return want, false
		}
		want.User, want.Pass = jsjson.WellFormed(userText), jsjson.WellFormed(passText)
	}
	return want, true
}

// nodeLogs are the lines Node printed for a step, without the "[Email] "
// prefix, and the line it printed under "[Settings]".
func nodeLogs(t *testing.T, step oracleStep) (email [][2]string, settings string) {
	for _, line := range step.Logs {
		switch {
		case strings.HasPrefix(line[1], "[Email] "):
			email = append(email, [2]string{line[0], strings.TrimPrefix(line[1], "[Email] ")})
		case strings.HasPrefix(line[1], "[Settings] ") && line[0] == "error":
			settings = strings.TrimPrefix(line[1], "[Settings] ")
		default:
			t.Fatalf("unexpected log line %q", line)
		}
	}
	return email, settings
}

func sameLogs(a, b [][2]string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func optional(dump string) (*string, bool) {
	if dump == "undefined" {
		return nil, true
	}
	var s string
	if err := json.Unmarshal([]byte(dump), &s); err != nil {
		return nil, false
	}
	return &s, true
}

func samePointer(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// toOf reads the recipients of a step's input.
func toOf(t testing.TB, text string) (to []string, list bool) {
	t.Helper()
	if text == "" || text == "undefined" {
		return nil, false
	}
	if strings.HasPrefix(text, "[") {
		if err := json.Unmarshal([]byte(text), &to); err != nil {
			t.Fatalf("recipients %s: %v", text, err)
		}
		return to, true
	}
	var one string
	if err := json.Unmarshal([]byte(text), &one); err != nil {
		t.Fatalf("recipients %s: %v", text, err)
	}
	return []string{one}, false
}

// checkSend compares a step that sends a mail: the answer, the log, and
// what the transport was given.
func (r *replay) checkSend(i int, step oracleStep, got bool, err error) {
	t := r.t
	wantLogs, _ := nodeLogs(t, step)
	if err == nil && (step.Used != nil || step.Throws != nil) && r.invalidConfig() {
		// BUGS EM4: Node failed with the name lookup's exception, its
		// socket's error or the TypeError of its log line; the Go console
		// connects nothing and logs the configuration as invalid
		r.counts["EM4: a stored configuration that is invalid"]++
		last := [2]string{}
		if len(r.log.lines) > 0 {
			last = r.log.lines[len(r.log.lines)-1]
		}
		if got || len(r.transport.sends) != 0 || last != [2]string{"error", "Send failed: Invalid SMTP configuration"} {
			t.Fatalf("step %d %s: got %v, %d sends, logs %q", i, step.Op, got, len(r.transport.sends), r.log.lines)
		}
		return
	}
	if step.Throws != nil {
		if err == nil || err.Error() != *step.Throws {
			t.Fatalf("step %d %s: error %v, Node threw %q", i, step.Op, err, *step.Throws)
		}
		if len(r.transport.sends) != 0 || !sameLogs(r.log.lines, wantLogs) {
			t.Fatalf("step %d %s: sent %d, logs %q, Node logged %q", i, step.Op, len(r.transport.sends), r.log.lines, wantLogs)
		}
		return
	}
	if err != nil {
		t.Fatalf("step %d %s: error %v, Node answered %s", i, step.Op, err, step.Ret)
	}
	want := string(step.Ret) == `"true"`

	if step.Used == nil {
		// Node did not get as far as a transporter
		if got != want || len(r.transport.sends) != 0 || !sameLogs(r.log.lines, wantLogs) {
			t.Fatalf("step %d %s: got %v, sent %d, logs %q\nNode: %s, logs %q", i, step.Op, got, len(r.transport.sends), r.log.lines, step.Ret, wantLogs)
		}
		return
	}
	sent := step.Sent[0]
	// The outcome line is the last one; Go's differs where the real
	// nodemailer would not have sent what the stub took.
	failed := func(reason string, message *string) {
		t.Helper()
		r.counts[reason]++
		if got || len(r.transport.sends) != 0 {
			t.Fatalf("step %d %s: got %v with %d sends, want a failure (%s)", i, step.Op, got, len(r.transport.sends), reason)
		}
		last := r.log.lines[len(r.log.lines)-1]
		if !sameLogs(r.log.lines[:len(r.log.lines)-1], wantLogs[:len(wantLogs)-1]) || last[0] != "error" || !strings.HasPrefix(last[1], "Send failed: ") {
			t.Fatalf("step %d %s: logs %q, Node's start with %q", i, step.Op, r.log.lines, wantLogs)
		}
		if message != nil && last[1] != "Send failed: "+*message {
			t.Fatalf("step %d %s: %q, want the failure %q", i, step.Op, last[1], *message)
		}
	}
	if message, refused := step.Used.Probe.refusal(); refused {
		// nodemailer failed this way only on configurations the Go
		// console takes as invalid (EM4)
		t.Fatalf("step %d %s: nodemailer failed before it connected (%s) on a valid configuration", i, step.Op, message)
	}
	wantSettings, ok := r.wantSettings(*step.Used)
	if !ok {
		failed("credentials that are no text", nil)
		return
	}
	from, okFrom := dumped(sent.From)
	if !okFrom {
		t.Fatalf("step %d: sender %s", i, sent.From)
	}
	wantFrom, fromErr := fromText(from)
	if fromErr != nil {
		message := fromErr.Error()
		failed("a sender that is no text", &message)
		return
	}
	if from.Kind() == jsjson.String {
		wantFrom = *sent.FromText.Text
	} else {
		r.counts["a sender that is no text, sent as text"]++
	}
	wantTo, okTo := []string(nil), true
	wantList := false
	switch to, _ := dumped(sent.To); to.Kind() {
	case jsjson.Undefined:
	case jsjson.String:
		wantTo = []string{jsjson.WellFormed(to.Str())}
	case jsjson.Array:
		wantList = true
		wantTo = []string{}
		for _, item := range to.Items() {
			if item.Kind() != jsjson.String {
				okTo = false
			}
			wantTo = append(wantTo, jsjson.WellFormed(item.Str()))
		}
	default:
		okTo = false
	}
	if !okTo {
		// notify_emails that is no text and no list of texts
		r.counts["recipients that are no text"]++
		if len(r.transport.sends) > 1 && r.build == nil {
			t.Fatalf("step %d: %d sends", i, len(r.transport.sends))
		}
		return
	}

	if r.build != nil {
		r.checkNotification(i, step, got, want, wantSettings, wantFrom, wantTo, wantList, wantLogs)
		return
	}
	if got != want || len(r.transport.sends) != 1 || !sameLogs(r.log.lines, wantLogs) {
		t.Fatalf("step %d %s: got %v, sent %d, logs %q\nNode: %s, logs %q", i, step.Op, got, len(r.transport.sends), r.log.lines, step.Ret, wantLogs)
	}
	call := r.transport.sends[0]
	if call.settings != wantSettings {
		t.Fatalf("step %d %s: settings %+v\nnodemailer: %+v (%s)", i, step.Op, call.settings, wantSettings, step.Used.Options)
	}
	subject, _ := optional(sent.Subject)
	text, okText := optional(sent.Text)
	html, okHTML := optional(sent.HTML)
	if !okText || !okHTML {
		t.Fatalf("step %d: bodies %s %s", i, sent.Text, sent.HTML)
	}
	wantSubject := ""
	if subject != nil {
		wantSubject = *subject
	}
	m := call.mail
	if m.From != wantFrom || !sameStrings(m.To, wantTo) || (m.To == nil) != (wantTo == nil) || m.ToList != wantList ||
		m.Subject != wantSubject || !samePointer(m.Text, text) || !samePointer(m.HTML, html) {
		t.Fatalf("step %d %s: message\n got %s\nwant from %q to %q (list %v) subject %q text %s html %s",
			i, step.Op, describe(m), wantFrom, wantTo, wantList, wantSubject, sent.Text, sent.HTML)
	}
}

// checkNotification checks an alert or help request step that Node sent
// as one message: the Go console sends the rework's mail (brandmail) to
// each recipient on its own, with the same connection settings and
// sender, and logs one line per mail.
func (r *replay) checkNotification(i int, step oracleStep, got, want bool, settings Settings, from string, to []string, list bool, wantLogs [][2]string) {
	t := r.t
	ctx := context.Background()
	addrs := splitRecipients(to, list)
	r.counts["mail rework: an alert or help request mail to each recipient, laid out by brandmail"]++
	if len(addrs) == 0 {
		// Node handed the stub a message to nobody (recipients of white
		// space); the Go console sends no mail to nobody
		r.counts["mail rework: no mail when the recipients are only white space"]++
		if got || len(r.transport.sends) != 0 {
			t.Fatalf("step %d %s: got %v, %d sends to no recipient (to %q)", i, step.Op, got, len(r.transport.sends), to)
		}
		return
	}
	// Node's last line is the outcome: one per mail in Go
	logs := append([][2]string{}, wantLogs[:len(wantLogs)-1]...)
	outcome := wantLogs[len(wantLogs)-1]
	if strings.HasPrefix(outcome[1], "Sent message to ") {
		outcome = [2]string{"info", "Sent message to 1 recipient(s)"}
	}
	for range addrs {
		logs = append(logs, outcome)
	}
	if got != want || len(r.transport.sends) != len(addrs) || !sameLogs(r.log.lines, logs) {
		t.Fatalf("step %d %s: got %v, %d sends to %q, logs %q\nNode: %s, logs %q", i, step.Op, got, len(r.transport.sends), addrs, r.log.lines, step.Ret, wantLogs)
	}
	brand := r.service.Branding(ctx)
	for k, addr := range addrs {
		call := r.transport.sends[k]
		m := call.mail
		kind := NotifyAlert
		if step.Op == "help" {
			kind = NotifyHelp
		}
		built := brandmail.Render(r.build(addr), brand, r.service.UnsubscribeURL(ctx, kind, addr))
		if call.settings != settings || m.From != withName(from, FromName(Identity{}, brand)) || !sameStrings(m.To, []string{addr}) || m.ToList ||
			m.Subject != built.Subject || *m.Text != built.Text || *m.HTML != built.HTML {
			t.Fatalf("step %d %s: mail %d\n got %s\nwant to %q subject %q", i, step.Op, k, describe(m), addr, built.Subject)
		}
	}
}

func describe(m Outgoing) string {
	show := func(p *string) string {
		if p == nil {
			return "undefined"
		}
		return strconv.Quote(*p)
	}
	return "from " + strconv.Quote(m.From) + " to " + strings.Join(m.To, "|") + " (list " + strconv.FormatBool(m.ToList) + ") subject " +
		strconv.Quote(m.Subject) + " text " + show(m.Text) + " html " + show(m.HTML)
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func errorOf(message *string) error {
	if message == nil {
		return nil
	}
	return errors.New(*message)
}

func (r *replay) run(i int, step oracleStep) {
	r.build = nil
	t := r.t
	ctx := context.Background()
	if r.service != nil {
		r.transport.sends, r.transport.verifies = nil, nil
		r.transport.sendErr, r.transport.verifyErr = errorOf(step.SendError), errorOf(step.Verify)
		r.log.lines = nil
	}
	r.counts[step.Op]++
	if r.refusedSave && step.Op != "state" {
		// BUGS EM5: Node stored the save the step before refused, so it
		// read another configuration than the Go console
		if step.Op != "load" && step.Op != "get" {
			t.Fatalf("step %d %s after a save Node took and the Go console refused", i, step.Op)
		}
		r.counts["EM5: a read after a refused save"]++
		return
	}
	switch step.Op {
	case "state":
		r.refusedSave = false
		r.setState(step)
	case "env":
		r.setEnv(step.Env)
	case "reset":
		r.service.ResetTransporter()
	case "load":
		cfg := r.service.LoadSMTPConfig(ctx)
		got := "null"
		if cfg != nil {
			got = dumpValue(cfg.doc)
		}
		if got != step.Config {
			t.Fatalf("step %d load: %s\nNode: %s", i, got, step.Config)
		}
		email, err := r.service.GetAlertEmail(ctx)
		switch {
		case step.AlertEmail.Throws != nil:
			if err == nil || err.Error() != *step.AlertEmail.Throws {
				t.Fatalf("step %d alert email: error %v, Node threw %q", i, err, *step.AlertEmail.Throws)
			}
		case err != nil || email != *step.AlertEmail.Text:
			t.Fatalf("step %d alert email: %q %v, Node: %q", i, email, err, *step.AlertEmail.Text)
		}
	case "get":
		if r.storedTLSVerifyIsNoFlag() {
			step.Body = tlsVerifyMemberRx.ReplaceAllString(step.Body, "}")
		}
		r.checkAnswer(i, step, r.service.GetSMTPSettings(ctx))
	case "test":
		answer := r.service.TestSMTPSettings(ctx)
		if r.invalidConfig() {
			// BUGS EM4, as in checkSend
			r.counts["EM4: a stored configuration that is invalid"]++
			if answer.Status != 200 || marshal(t, answer.Body) != `{"success":false,"error":"Invalid SMTP configuration"}` || len(r.transport.verifies) != 0 || len(r.log.lines) != 0 {
				t.Fatalf("step %d test: %d %s, %d connections, logs %q", i, answer.Status, marshal(t, answer.Body), len(r.transport.verifies), r.log.lines)
			}
			return
		}
		wantLogs, wantSettingsLog := nodeLogs(t, step)
		if !sameLogs(r.log.lines, wantLogs) || answer.LogError != wantSettingsLog {
			t.Fatalf("step %d test: logs %q and %q\nNode: %q", i, r.log.lines, answer.LogError, step.Logs)
		}
		wantBody := step.Body
		wantVerifies := step.Verified
		if step.Used != nil {
			if message, refused := step.Used.Probe.refusal(); refused {
				t.Fatalf("step %d test: nodemailer failed before it connected (%s) on a valid configuration", i, message)
			}
			if want, ok := r.wantSettings(*step.Used); !ok {
				wantBody, wantVerifies = marshal(t, failedTest(jsjson.ErrNotPrimitive.Error())), 0
			} else if len(r.transport.verifies) != 1 || r.transport.verifies[0] != want {
				t.Fatalf("step %d test: verified with %+v\nnodemailer: %+v (%s)", i, r.transport.verifies, want, step.Used.Options)
			}
		}
		if answer.Status != step.Status || marshal(t, answer.Body) != wantBody || len(r.transport.verifies) != wantVerifies || answer.Audit != nil {
			t.Fatalf("step %d test: %d %s (%d connections)\nwant %d %s (%d)", i, answer.Status, marshal(t, answer.Body), len(r.transport.verifies), step.Status, wantBody, wantVerifies)
		}
	case "send":
		to, list := toOf(t, step.Mail["to"])
		subject, _ := optional(orUndefined(step.Mail["subject"]))
		text, _ := optional(orUndefined(step.Mail["text"]))
		html, _ := optional(orUndefined(step.Mail["html"]))
		m := RawEmail{To: to, ToList: list, Text: text, HTML: html}
		if subject != nil {
			m.Subject = *subject
		}
		got, err := r.service.SendUnbranded(ctx, m)
		r.checkSend(i, step, got, err)
	case "alert":
		alert := Alert{
			Severity:    bindValue(t, step.Alert["severity"]),
			DeviceID:    bindValue(t, step.Alert["device_id"]),
			Message:     bindValue(t, step.Alert["message"]),
			TriggeredAt: bindValue(t, step.Alert["triggered_at"]),
		}
		rule := AlertRule{
			Name:           bindValue(t, step.Rule["name"]),
			Description:    bindValue(t, step.Rule["description"]),
			ConditionType:  bindValue(t, step.Rule["condition_type"]),
			ConditionOp:    bindValue(t, step.Rule["condition_op"]),
			ConditionValue: bindValue(t, step.Rule["condition_value"]),
			NotifyEmails:   bindValue(t, step.Rule["notify_emails"]),
		}
		r.build = func(addr string) brandmail.Mail {
			f := AlertFacts{Server: r.service.brand().Name(), Base: r.service.GetPanelBaseURL(), Reader: r.service.ReaderOf(ctx, addr).Mail()}
			m, err := alertMail(alert, rule, r.service.wordsIn(r.service.ReaderOf(ctx, addr).Lang), f)
			if err != nil {
				r.t.Fatal(err)
			}
			return m
		}
		got, err := r.service.SendAlertEmail(ctx, alert, rule)
		r.checkSend(i, step, got, err)
	case "help":
		to, list := toOf(t, step.To)
		help := HelpRequest{
			Hostname: bindValue(t, step.Help["hostname"]),
			DeviceID: bindValue(t, step.Help["device_id"]),
			Message:  bindValue(t, step.Help["message"]),
		}
		folder := bindValue(t, step.Folder)
		r.build = func(addr string) brandmail.Mail {
			m, err := helpRequestMail(help, folder, "", r.service.GetPanelBaseURL(), r.service.brand().Name(), r.service.wordsIn(r.service.ReaderOf(ctx, addr).Lang))
			if err != nil {
				r.t.Fatal(err)
			}
			return m
		}
		got, err := r.service.SendHelpRequestEmail(ctx, HelpRequestEmail{To: to, ToList: list, HelpRequest: help, FolderName: bindValue(t, step.Folder)})
		r.checkSend(i, step, got, err)
	case "baseurl":
		want := step.URL
		if r.noPublicURL() {
			// BUGS EM8: Node built the address from the listen address; the
			// Go console has none without a public URL or host
			r.counts["EM8: no address without a public URL"]++
			want = ""
		}
		if got := r.service.GetPanelBaseURL(); got != want {
			t.Fatalf("step %d: base URL %q, want %q, Node: %q (env %v)", i, got, want, step.URL, r.env)
		}
	case "put":
		body := middleware.JSONObject{}
		if step.Request != nil {
			body = bodyOf(*step.Request)
		}
		before, hadRow, err := getSetting(ctx, r.db, settingKey)
		if err != nil {
			t.Fatal(err)
		}
		answer := r.service.PutSMTPSettings(ctx, body)
		if step.Request != nil && hadRow && leavesOutStored(*step.Request, before) {
			// #667: a save keeps the stored value of a member it leaves
			// out, where Node took the default. The replay goes on from the
			// row Node stored.
			if answer.Status == 200 {
				after, _, err := getSetting(ctx, r.db, settingKey)
				if err != nil || !keptLeftOut(*step.Request, before, after) {
					t.Fatalf("step %d put %s over %s: stored %s (%v)", i, *step.Request, before, after, err)
				}
			}
			r.counts["#667: a save keeps what it leaves out"]++
			if step.StoredAfter != nil {
				err = store.SetSetting(ctx, r.db, settingKey, *step.StoredAfter)
			} else {
				_, err = r.db.Exec(ctx, "DELETE FROM settings WHERE key = ?", settingKey)
			}
			if err != nil {
				t.Fatal(err)
			}
			r.service.ResetTransporter()
			return
		}
		if refused := marshal(t, answer.Body); answer.Status == 400 && refused == `{"error":"`+RefusalPasswordRequired+`"}` && step.Status == 200 {
			// BUGS RV33: Node kept the stored password for another host,
			// port or user. The replay goes on from the row Node stored.
			if !hadRow || step.StoredAfter == nil || !keptForAnotherAccount(before, *step.StoredAfter) {
				t.Fatalf("step %d put %s over %s: refused with %s, Node stored %s", i, show(step.Request), before, refused, show(step.StoredAfter))
			}
			if after, _, err := getSetting(ctx, r.db, settingKey); err != nil || after != before || answer.Audit != nil || len(r.log.lines) != 0 {
				t.Fatalf("step %d put %s: a refused save changed the row to %q (%v), audit %+v, logs %q", i, show(step.Request), after, err, answer.Audit, r.log.lines)
			}
			r.counts["RV33: the stored password kept for another account"]++
			if err := store.SetSetting(ctx, r.db, settingKey, *step.StoredAfter); err != nil {
				t.Fatal(err)
			}
			r.service.ResetTransporter()
			return
		}
		if refused := marshal(t, answer.Body); answer.Status == 400 && (step.Status != 400 || step.Body != refused) {
			// BUGS EM5: a member of the wrong type is refused, where Node
			// stored it or failed on it, and EM9: so is a save without a
			// sender
			var reason errorBody
			if err := json.Unmarshal([]byte(refused), &reason); err != nil || step.Request == nil || !refusedForCause(*step.Request, reason.Error) {
				t.Fatalf("step %d put %s: refused with %s", i, show(step.Request), refused)
			}
			from, _ := parseJSON(*step.Request)
			switch {
			case reason.Error == "Invalid from" && from.Get("from").Kind() == jsjson.String:
				r.counts["L406: a sender that is no address"]++
			case reason.Error == "SMTP sender is required":
				r.counts["EM9: a save without a sender"]++
			case reason.Error == "SMTP sender is too long":
				r.counts["RV36: a sender of more than 998 characters"]++
			default:
				r.counts["EM5: a save with a member of the wrong type"]++
			}
			after, hasRow, err := getSetting(ctx, r.db, settingKey)
			if err != nil || hasRow != hadRow || after != before || answer.Audit != nil || answer.LogError != "" || len(r.log.lines) != 0 {
				t.Fatalf("step %d put %s: a refused save changed the row to %q (%v), audit %+v, logs %q %q", i, *step.Request, after, err, answer.Audit, answer.LogError, r.log.lines)
			}
			r.refusedSave = step.StoredAfter != nil && (!hadRow || *step.StoredAfter != before)
			return
		}
		r.checkAnswer(i, step, answer)
		stored, ok, err := getSetting(ctx, r.db, settingKey)
		if err == nil && ok && step.StoredAfter != nil && stored != *step.StoredAfter && step.Request != nil && clearedForEmpty(*step.Request, before, stored, *step.StoredAfter) {
			// BUGS RV40: Node kept the stored password for an empty one. The
			// replay goes on from the row Node stored.
			r.counts["RV40: an empty password removes the stored one"]++
			if err := store.SetSetting(ctx, r.db, settingKey, *step.StoredAfter); err != nil {
				t.Fatal(err)
			}
			r.service.ResetTransporter()
			stored = *step.StoredAfter
		}
		if err != nil || ok != (step.StoredAfter != nil) || (ok && stored != *step.StoredAfter) {
			t.Fatalf("step %d put %s: stored %q %v %v\nNode: %v", i, *step.Request, stored, ok, err, show(step.StoredAfter))
		}
		switch {
		case len(step.Audit) == 0:
			if answer.Audit != nil {
				t.Fatalf("step %d put: audit entry %+v, Node wrote none", i, answer.Audit)
			}
		default:
			action, _ := optional(step.Audit[0][1])
			details, _ := optional(step.Audit[0][2])
			if answer.Audit == nil || action == nil || details == nil || answer.Audit.Action != *action || answer.Audit.Details != *details {
				t.Fatalf("step %d put: audit entry %+v, Node: %q", i, answer.Audit, step.Audit[0])
			}
		}
	case "has":
		got, err := r.service.HasEmailNotificationSent(ctx, step.Args[0], step.Args[1], step.Args[2])
		if err != nil || strconv.FormatBool(got) != string(step.Ret) {
			t.Fatalf("step %d has %q: %v %v, Node: %s", i, step.Args, got, err, step.Ret)
		}
	case "logsent":
		if err := r.service.LogEmailNotificationSent(ctx, step.Args[0], step.Args[1], step.Args[2]); (err != nil) != (step.Throws != nil) {
			t.Fatalf("step %d log %q: %v, Node: %v", i, step.Args, err, show(step.Throws))
		}
	case "logcount":
		rows, err := store.Select(ctx, r.db, "SELECT event_type, event_id, recipient, sent_at FROM email_notification_log ORDER BY id")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		n := 0
		for rows.Next() {
			var eventType, eventID, recipient string
			var sentAt store.Time
			if err := rows.Scan(&eventType, &eventID, &recipient, &sentAt); err != nil {
				t.Fatal(err)
			}
			if n >= len(step.Rows) || eventType != step.Rows[n][0] || eventID != step.Rows[n][1] || recipient != step.Rows[n][2] {
				t.Fatalf("log row %d: %q %q %q, Node: %q", n, eventType, eventID, recipient, step.Rows)
			}
			// Node read SQLite's text of datetime('now') and a PostgreSQL
			// time; the column reads as the API writes times on both
			// (the formats standard).
			form := `^"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z"$`
			if r.db.IsPostgres() {
				if !strings.HasPrefix(step.SentAt[n], `{"$date":`) {
					t.Fatalf("Node read sent_at as %s", step.SentAt[n])
				}
			} else if !regexp.MustCompile(`^"\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}"$`).MatchString(step.SentAt[n]) {
				t.Fatalf("Node read sent_at as %s", step.SentAt[n])
			}
			if got := marshal(t, sentAt); !regexp.MustCompile(form).MatchString(got) {
				t.Fatalf("sent_at reads %s", got)
			}
			n++
		}
		if n != len(step.Rows) {
			t.Fatalf("%d log rows, Node: %d", n, len(step.Rows))
		}
	default:
		t.Fatalf("step %d: unknown op %q", i, step.Op)
	}
}

// noPublicURL reports whether the environment of the replay names no
// public URL. The replay's service has no public host, so its mails have
// no link then (BUGS EM8).
func (r *replay) noPublicURL() bool {
	return r.env["PANEL_PUBLIC_URL"] == "" && r.env["PUBLIC_URL"] == ""
}

func orUndefined(text string) string {
	if text == "" {
		return "undefined"
	}
	return text
}

func show(p *string) string {
	if p == nil {
		return "nothing"
	}
	return strconv.Quote(*p)
}

// smtpSecureOnValues are the recorded SMTP_SECURE values that are on
// values (envvar.Switch) and that Node took for off, as it took only
// "true".
var smtpSecureOnValues = map[string]bool{" true": true, "1": true, "TRUE": true, "True": true, "yes": true}

func marshal(t testing.TB, v any) string {
	t.Helper()
	out, err := httpx.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// checkAnswer compares a handler's answer with what Node sent and logged.
func (r *replay) checkAnswer(i int, step oracleStep, answer Answer) {
	r.t.Helper()
	wantLogs, wantSettingsLog := nodeLogs(r.t, step)
	if answer.Status != step.Status || marshal(r.t, answer.Body) != step.Body || answer.LogError != wantSettingsLog || !sameLogs(r.log.lines, wantLogs) {
		r.t.Fatalf("step %d %s %s: %d %s, log %q %q\nNode: %d %s, logs %q", i, step.Op, show(step.Request), answer.Status, marshal(r.t, answer.Body),
			answer.LogError, r.log.lines, step.Status, step.Body, step.Logs)
	}
}

// TestNodeRecording replays every step Node was recorded with, on the
// database the recording was made on.
func TestNodeRecording(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		var recording struct {
			Dialect string       `json:"dialect"`
			Steps   []oracleStep `json:"steps"`
		}
		readGzip(t, "node_"+db.Dialect().String()+".json.gz", &recording)
		if recording.Dialect != db.Dialect().String() || len(recording.Steps) < 15000 {
			t.Fatalf("recording of %s with %d steps", recording.Dialect, len(recording.Steps))
		}
		r := &replay{t: t, db: db, counts: map[string]int{}}
		for i, step := range recording.Steps {
			r.run(i, step)
		}
		// Every kind of step and every special case has to have been met
		for _, name := range []string{"state", "env", "reset", "load", "get", "test", "send", "alert", "help", "baseurl", "put", "has", "logsent", "logcount",
			"credentials that are no text", "a sender that is no text", "a sender that is no text, sent as text",
			"recipients that are no text", "EM1: a stored tlsVerify that is no flag",
			"EM4: a stored configuration that is invalid",
			"EM5: a save with a member of the wrong type", "EM5: a read after a refused save",
			"EM8: no address without a public URL", "EM9: a save without a sender",
			"mail rework: an alert or help request mail to each recipient, laid out by brandmail",
			"RV33: the stored password kept for another account", "RV40: an empty password removes the stored one",
			"#667: a save keeps what it leaves out"} {
			if r.counts[name] == 0 {
				t.Errorf("the recording has no %q", name)
			}
		}
		t.Logf("%d steps: %v", len(recording.Steps), r.counts)
	})
}
