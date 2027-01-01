package mail

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

var configSeeds = []string{
	fullConfig, `{}`, ``, `null`, `[]`, `"text"`, `5`, `{"host":""}`, `{"host":"a","port":"2525","secure":"false","user":5,"pass":[1],"from":{"a":1},"tls_verify":null}`,
	`{"host":5}`, `{"host":["127.0.0.1"],"port":70000}`, `{"host":{"toString":1}}`, `{"host":"a","port":{"toString":1}}`, `{"host":"a","port":25.5}`,
	`{"host":"a","port":1e400}`, `{"host":"a","port":-0}`, `{"host":"\ud800","user":"\udc00\ud83d","pass":"😀"}`, `{"host":"a","host":"b"}`,
	`{"2":1,"host":"a","1":2}`, "{\"host\":\"a\xff\"}", `{"host":"a","x":"\u0000\u001f "}`, ` {"host" : "a" } `, `{"host":"a",}`, `{"host":"a"}x`,
	`{"host":"a","from":["x@example.org",null,0,{"toString":1}]}`, `{"host":"a","user":"u","pass":{"toString":1}}`, strings.Repeat("[", 6000),
	`{"host":"a","alert_email":["  ops@example.org "]}`, `{"__proto__":{"host":"x"},"host":"y"}`, `{"host":"a","port":1E2,"x":[1.0,-0.0,1e-7,123456789012345678901234567890]}`,
}

// FuzzStoredConfig reads any text as the stored SMTP configuration, the
// way a hand-edited or damaged settings row would arrive.
func FuzzStoredConfig(f *testing.F) {
	for _, seed := range configSeeds {
		f.Add(seed)
	}
	service := New(Options{TLSVerify: true})
	f.Fuzz(func(t *testing.T, text string) {
		doc, err := parseJSON(text)
		// The grammar is JSON's: what encoding/json calls valid, and
		// nothing else. (Its own limit on nesting is far above anything
		// this short.)
		if len(text) < 4000 && (err == nil) != json.Valid([]byte(text)) {
			t.Fatalf("parseJSON(%q): %v, encoding/json says valid=%v", text, err, json.Valid([]byte(text)))
		}
		if err != nil {
			if configFromText(text) != nil {
				t.Fatalf("a configuration from %q, which is no JSON", text)
			}
			return
		}
		// What is written back is JSON, and writing it again changes nothing
		out := stringify(doc)
		if !json.Valid([]byte(out)) || !utf8.ValidString(out) {
			t.Fatalf("parseJSON(%q) writes %q", text, out)
		}
		again, err := parseJSON(out)
		if err != nil || stringify(again) != out {
			t.Fatalf("%q does not read back as itself: %v", out, err)
		}
		// The console's other reading of stored JSON agrees. It has no way
		// to keep half a surrogate pair, so those texts are left out.
		if !strings.Contains(out, `\ud`) && utf8.ValidString(text) && out != "null" {
			var other store.JSONParsed
			if err := other.Scan(text); err == nil {
				if theirs, err := other.MarshalJSON(); err == nil && string(theirs) != out {
					t.Fatalf("%q: %q here, %q in package store", text, out, theirs)
				}
			}
		}

		cfg := configFromText(text)
		if cfg == nil {
			if doc.Get("host").Truthy() {
				t.Fatalf("no configuration from %q, which has a host", text)
			}
			return
		}
		// The answer for the settings page never has the password
		masked, err := cfg.MarshalJSON()
		if err != nil || !json.Valid(masked) {
			t.Fatalf("%q answers %q %v", text, masked, err)
		}
		shown, err := parseJSON(string(masked))
		if err != nil || !shown.Get("configured").Truthy() {
			t.Fatalf("%q answers %q", text, masked)
		}
		if pass := shown.Get("pass"); pass.Kind() != jsjson.String || (pass.Str() != "" && pass.Str() != MaskedPass) || (pass.Str() == MaskedPass) != cfg.get("pass").Truthy() {
			t.Fatalf("%q answers the password %q", text, stringify(pass))
		}
		if shown.Get("secure").Kind() != jsjson.Bool || (shown.Get("tls_verify").Kind() != jsjson.Bool && shown.Get("tls_verify").Kind() != jsjson.Undefined) {
			t.Fatalf("%q answers %q", text, masked)
		}

		// What the transport would be given
		tr := service.newTransporter(cfg)
		if want := cfg.get("secure").Truthy(); tr.settings.Secure != want {
			t.Fatalf("%q: secure %v", text, tr.settings.Secure)
		}
		// A stored flag decides, anything else leaves the default (on here)
		wantVerify := true
		if v := cfg.get("tls_verify"); v.Kind() == jsjson.Bool {
			wantVerify = v.Truthy()
		}
		if tr.settings.TLSVerify != wantVerify {
			t.Fatalf("%q: certificate check %v, want %v", text, tr.settings.TLSVerify, wantVerify)
		}
		if tr.refusal != nil {
			if tr.refusal.Error() == "" {
				t.Fatalf("%q is refused without a reason", text)
			}
			return
		}
		st := tr.settings
		if st.Host == "" || st.Port < 1 || st.Port > 65535 || !utf8.ValidString(st.Host) || !utf8.ValidString(st.User) || !utf8.ValidString(st.Pass) {
			t.Fatalf("%q: settings %+v", text, st)
		}
		// Credentials go out only when the configuration has both
		if user, pass := cfg.get("user"), cfg.get("pass"); user.Truthy() && pass.Truthy() {
			userText, _ := user.Text()
			passText, _ := pass.Text()
			if st.User != jsjson.WellFormed(userText) || st.Pass != jsjson.WellFormed(passText) {
				t.Fatalf("%q: credentials %q %q", text, st.User, st.Pass)
			}
		} else if st.User != "" || st.Pass != "" {
			t.Fatalf("%q: credentials %q %q without both being set", text, st.User, st.Pass)
		}
		if cfg.get("host").Kind() != jsjson.String {
			t.Fatalf("%q: a host that is no text went through", text)
		}
	})
}

var bodySeeds = []string{
	`{"host":"smtp.example.com","port":587,"secure":false,"user":"user","pass":"********","from":"from@example.com","alert_email":"ops@example.com"}`,
	`{}`, `[]`, `{"host":""}`, `{"host":" h ","port":"25abc","secure":"no","pass":"new","tls_verify":0}`, `{"host":["a","b"],"port":[25],"alert_email":[" x "]}`,
	`{"host":{"toString":1}}`, `{"host":"h","port":{"toString":1}}`, `{"host":"h","alert_email":{"toString":1}}`, `{"host":"h","pass":null,"user":{"a":[1,2.50]},"from":0}`,
	`{"host":"h","port":1e400,"pass":"********","pass":"second"}`, `{"host":"h","port":"` + strings.Repeat("9", 400) + `"}`, `{"host":"\ud800 x  ","pass":"\udc00"}`,
	`{"host":5,"port":-0,"secure":[],"tls_verify":null}`, `{"host":"h","pass":["********"]}`, `{"host":"h","pass":" ********"}`,
}

// FuzzSettingsBody reads any request body as the settings to save, over
// any stored row.
func FuzzSettingsBody(f *testing.F) {
	for i, seed := range bodySeeds {
		f.Add(seed, configSeeds[i%len(configSeeds)])
	}
	f.Fuzz(func(t *testing.T, raw, storedText string) {
		body := bodyOf(raw)
		existing, err := parseJSON(storedText)
		if err != nil {
			existing = jsjson.Value{}
		}
		config, refused := nextConfig(body, existing, true)
		if refused != "" {
			if refused == RefusalPasswordRequired || refused == RefusalPasswordRequiredUnverified {
				// BUGS RV33, L57: only to keep a stored password for another
				// account, or with the certificate check turned off
				if sent := bodyValue(body, "pass"); !existing.Get("pass").Truthy() || sent.Kind() == jsjson.String && sent.Str() != MaskedPass {
					t.Fatalf("%s over %s: refused with %q", raw, storedText, refused)
				}
				return
			}
			if refused == "SMTP sender is too long" {
				// BUGS RV36
				if from := bodyValue(body, "from"); from.Kind() != jsjson.String || utf8.RuneCountInString(from.Str()) <= maxFromLength {
					t.Fatalf("%s: refused with %q", raw, refused)
				}
				return
			}
			if refused != "SMTP host is required" && refused != "SMTP sender is required" && !strings.HasPrefix(refused, "Invalid ") {
				t.Fatalf("%s: refused with %q", raw, refused)
			}
			return
		}
		out := stringify(config)
		if !json.Valid([]byte(out)) || !utf8.ValidString(out) {
			t.Fatalf("%s stores %q", raw, out)
		}
		// The members, in the order the console wrote them
		wantKeys := []string{"host", "port", "secure", "user", "pass", "from", "alert_email"}
		if body.Has("tls_verify") || existing.Get("tls_verify").Kind() == jsjson.Bool {
			wantKeys = append(wantKeys, "tls_verify")
		}
		if !sameStrings(config.Keys(), wantKeys) {
			t.Fatalf("%s stores the members %q", raw, config.Keys())
		}
		stored, err := parseJSON(out)
		if err != nil {
			t.Fatalf("%s stores %q: %v", raw, out, err)
		}
		// Every member has its type (BUGS EM5)
		if h := stored.Get("host"); h.Kind() != jsjson.String || h.Str() == "" || h.Str() != jsbind.Trim(h.Str()) {
			t.Fatalf("%s stores the host %s", raw, stringify(h))
		}
		if p := config.Get("port"); p.Kind() != jsjson.Number || p.Float() != math.Trunc(p.Float()) || p.Float() < 1 || p.Float() > 65535 {
			t.Fatalf("%s stores the port %v", raw, p.Float())
		}
		if stored.Get("secure").Kind() != jsjson.Bool || stored.Get("user").Kind() != jsjson.String || stored.Get("from").Kind() != jsjson.String {
			t.Fatalf("%s stores %q", raw, out)
		}
		if a := stored.Get("alert_email"); a.Kind() != jsjson.String || !PlainAddressList(a.Str()) {
			t.Fatalf("%s stores the alert address %s", raw, stringify(a))
		}
		if v := stored.Get("tls_verify"); v.Kind() != jsjson.Undefined && v.Kind() != jsjson.Bool {
			t.Fatalf("%s stores tls_verify %s", raw, stringify(v))
		}
		if !stored.Get("from").Truthy() || utf8.RuneCountInString(stored.Get("from").Str()) > maxFromLength {
			t.Fatalf("%s stores no sender: %q", raw, out)
		}
		// The password: a new one when the request brings one, none for an
		// empty one (BUGS RV40), else the one stored so far, else none. The
		// mask is never taken for a password.
		sent := bodyValue(body, "pass")
		kept := existing.Get("pass")
		got := stringify(config.Get("pass"))
		switch {
		case sent.Kind() == jsjson.String && sent.Str() != MaskedPass:
			if got != stringify(sent) {
				t.Fatalf("%s stores the password %s", raw, got)
			}
		case kept.Truthy():
			// ... and only for the stored host and user (BUGS RV33)
			eu, su := existing.Get("user"), stored.Get("user").Str()
			sameUser := eu.Kind() == jsjson.String && eu.Str() == su || !eu.Truthy() && su == ""
			if got != stringify(kept) || stringify(existing.Get("host")) != stringify(stored.Get("host")) || !sameUser {
				t.Fatalf("%s over %s stores the password %s", raw, storedText, got)
			}
		case got != `""`:
			t.Fatalf("%s over %s stores the password %s", raw, storedText, got)
		}
	})
}
