package channels

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/i18n"
	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

const langDir = "../../static/files/lang"

// texts are the console's real language files.
func texts(t *testing.T) *i18n.Bundle {
	t.Helper()
	b := i18n.New(langDir, "en")
	b.Load()
	if !b.Has("de") || !b.Has("en") {
		t.Fatal("the language files did not load from " + langDir)
	}
	return b
}

func options(t *testing.T) Options {
	b := texts(t)
	return Options{
		Texts: func() *i18n.Bundle { return b },
		Guard: func() *integrations.Guard { return &integrations.Guard{AllowLoopback: true} },
		Local: time.UTC,
	}
}

func preset(t *testing.T, o Options, kind string) integrations.Preset {
	t.Helper()
	for _, p := range Presets(o) {
		if p.Kind() == kind {
			return p
		}
	}
	t.Fatalf("no preset for %s", kind)
	return nil
}

// alert is the event the golden files show: an alert whose message tries
// the markup of every service.
func alert() integrations.Payload {
	return integrations.Payload{
		Version: integrations.PayloadVersion, DeliveryID: "dlv_1",
		Server: integrations.ServerRef{Name: "Fernhill Desk", URL: "https://desk.example"},
		Event: integrations.Event{
			ID: "evt_1", Type: integrations.AlertRaised, OccurredAt: httpx.TimeOf(time.Date(2026, 12, 3, 0, 12, 0, 0, time.UTC)),
			Device: &integrations.Device{ID: "123456789", Name: "PC-7"}, Subject: "CPU above 90 %",
			Link: "https://desk.example/devices?open=123456789",
			Data: map[string]any{
				"rule_id": "4", "rule_name": "CPU above 90 %", "severity": "critical",
				"message": "CPU is at 97 % <!channel> *now* [link](https://evil.example) @everyone",
			},
		},
	}
}

// samples are a valid channel of each kind.
func samples() map[string]*integrations.Target {
	return map[string]*integrations.Target{
		KindSlack:    {ID: "t1", Kind: KindSlack, Name: "Ops", Settings: map[string]any{}},
		KindTeams:    {ID: "t2", Kind: KindTeams, Name: "Ops", Settings: map[string]any{}},
		KindDiscord:  {ID: "t3", Kind: KindDiscord, Name: "Ops", Settings: map[string]any{}},
		KindNtfy:     {ID: "t4", Kind: KindNtfy, Name: "Ops", Settings: map[string]any{"server": "https://ntfy.example.com", "topic": "neodesk-ops", "priority": 4}},
		KindGotify:   {ID: "t5", Kind: KindGotify, Name: "Ops", Settings: map[string]any{"server": "https://gotify.example.com/push", "priority": 8}},
		KindPushover: {ID: "t6", Kind: KindPushover, Name: "Ops", Settings: map[string]any{"priority": 1}},
	}
}

func sampleSecrets() map[string]map[string]string {
	return map[string]map[string]string{
		KindSlack:    {"webhook_url": "https://hooks.slack.example/services/T0/B0/slacksecret"},
		KindTeams:    {"webhook_url": "https://prod.westeurope.logic.example/workflows/abc/triggers/manual/paths/invoke?sig=teamssecret"},
		KindDiscord:  {"webhook_url": "https://discord.example/api/webhooks/1/discordsecret"},
		KindNtfy:     {"token": "tk_ntfysecret"},
		KindGotify:   {"token": "AGotifyAppToken"},
		KindPushover: {"user_key": "uQiRzpo4DXghDmr9QzzfQu27cmVRsG", "app_token": "azGDORePK8gMaC0QOYAMyEEuzJnyUi"},
	}
}

// TestRequestOfEachKind pins the request each preset makes for one alert:
// where it goes, the headers that carry a token, and the body. Run with
// UPDATE_GOLDEN=1 to write the files after a deliberate change.
func TestRequestOfEachKind(t *testing.T) {
	o := options(t)
	for _, kind := range Kinds {
		t.Run(kind, func(t *testing.T) {
			tg := samples()[kind]
			tg.Settings["language"], tg.Settings["time_zone"] = "en", "Europe/Berlin"
			opened := integrations.Opened{Secrets: sampleSecrets()[kind]}
			req, err := preset(t, o, kind).Request(context.Background(), tg, opened, alert(), nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(req.Body)
			var body any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("the body is no JSON: %v\n%s", err, raw)
			}
			headers := map[string]string{}
			for _, h := range []string{"Content-Type", "Authorization", "X-Gotify-Key"} {
				if v := req.Header.Get(h); v != "" {
					headers[h] = v
				}
			}
			got, _ := json.MarshalIndent(map[string]any{
				"method": req.Method, "url": req.URL.String(), "headers": headers, "body": body,
			}, "", "  ")
			got = append(got, '\n')
			path := filepath.Join("testdata", "golden", kind+".json")
			if os.Getenv("UPDATE_GOLDEN") != "" {
				_ = os.MkdirAll(filepath.Dir(path), 0o755)
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")), got) {
				t.Errorf("%s request changed:\n%s\nwant:\n%s", kind, got, want)
			}
		})
	}
}

// TestValidatorOfEachKind: a channel is refused, with the field named,
// when what its service needs is missing or malformed, and stored tidied
// when it is fine.
func TestValidatorOfEachKind(t *testing.T) {
	o := options(t)
	type change func(tg *integrations.Target, secrets map[string]string)
	cases := []struct {
		name, kind, field string
		change            change
	}{
		{"slack without an address", KindSlack, "secrets.webhook_url", func(_ *integrations.Target, s map[string]string) { delete(s, "webhook_url") }},
		{"slack with something that is no address", KindSlack, "secrets.webhook_url", func(_ *integrations.Target, s map[string]string) { s["webhook_url"] = "hooks.slack.com/x" }},
		{"slack to the metadata address", KindSlack, "secrets.webhook_url", func(_ *integrations.Target, s map[string]string) { s["webhook_url"] = "http://169.254.169.254/latest" }},
		{"teams without an address", KindTeams, "secrets.webhook_url", func(_ *integrations.Target, s map[string]string) { s["webhook_url"] = " " }},
		{"teams with a file address", KindTeams, "secrets.webhook_url", func(_ *integrations.Target, s map[string]string) { s["webhook_url"] = "file:///etc/passwd" }},
		{"discord without an address", KindDiscord, "secrets.webhook_url", func(_ *integrations.Target, s map[string]string) { delete(s, "webhook_url") }},
		{"ntfy without a topic", KindNtfy, "settings.topic", func(tg *integrations.Target, _ map[string]string) { delete(tg.Settings, "topic") }},
		{"ntfy with a topic that is a path", KindNtfy, "settings.topic", func(tg *integrations.Target, _ map[string]string) { tg.Settings["topic"] = "ops/../admin" }},
		{"ntfy with priority 6", KindNtfy, "settings.priority", func(tg *integrations.Target, _ map[string]string) { tg.Settings["priority"] = 6.0 }},
		{"ntfy with a server that carries a query", KindNtfy, "settings.server", func(tg *integrations.Target, _ map[string]string) {
			tg.Settings["server"] = "https://ntfy.example.com/?auth=x"
		}},
		{"ntfy with a token of two words", KindNtfy, "secrets.token", func(_ *integrations.Target, s map[string]string) { s["token"] = "tk a" }},
		{"gotify without a server", KindGotify, "settings.server", func(tg *integrations.Target, _ map[string]string) { delete(tg.Settings, "server") }},
		{"gotify without a token", KindGotify, "secrets.token", func(_ *integrations.Target, s map[string]string) { delete(s, "token") }},
		{"gotify with priority 11", KindGotify, "settings.priority", func(tg *integrations.Target, _ map[string]string) { tg.Settings["priority"] = "11" }},
		{"pushover without a user key", KindPushover, "secrets.user_key", func(_ *integrations.Target, s map[string]string) { delete(s, "user_key") }},
		{"pushover with a short token", KindPushover, "secrets.app_token", func(_ *integrations.Target, s map[string]string) { s["app_token"] = "short" }},
		{"pushover with the emergency priority", KindPushover, "settings.priority", func(tg *integrations.Target, _ map[string]string) { tg.Settings["priority"] = 2 }},
		{"a language the console lacks", KindSlack, "settings.language", func(tg *integrations.Target, _ map[string]string) { tg.Settings["language"] = "xx" }},
		{"a time zone that doesn't exist", KindDiscord, "settings.time_zone", func(tg *integrations.Target, _ map[string]string) { tg.Settings["time_zone"] = "Mars/Olympus" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tg, secrets := samples()[c.kind], sampleSecrets()[c.kind]
			c.change(tg, secrets)
			err := preset(t, o, c.kind).(integrations.Validator).Validate(tg, integrations.Opened{Secrets: secrets})
			bad, ok := integrations.IsInvalid(err)
			if !ok {
				t.Fatalf("accepted, or the wrong kind of error: %v", err)
			}
			if bad.Field != c.field {
				t.Errorf("field %q, want %q (%s)", bad.Field, c.field, bad.Message)
			}
			for _, v := range secrets {
				if v != "" && len(v) > 6 && strings.Contains(bad.Message, v) {
					t.Errorf("the message names a secret: %s", bad.Message)
				}
			}
		})
	}
	for _, kind := range Kinds {
		t.Run(kind+" as it should be", func(t *testing.T) {
			tg := samples()[kind]
			tg.Settings["language"], tg.Settings["time_zone"], tg.Settings["stray"] = "de", "Europe/Berlin", "x"
			if err := preset(t, o, kind).(integrations.Validator).Validate(tg, integrations.Opened{Secrets: sampleSecrets()[kind]}); err != nil {
				t.Fatal(err)
			}
			if _, kept := tg.Settings["stray"]; kept {
				t.Error("a setting no channel has was stored")
			}
			if tg.Settings["language"] != "de" || tg.Settings["time_zone"] != "Europe/Berlin" {
				t.Errorf("language and time zone not kept: %v", tg.Settings)
			}
		})
	}
	// the tidied forms
	tg := samples()[KindNtfy]
	tg.Settings = map[string]any{"server": " https://ntfy.example.com/ ", "topic": " ops ", "priority": "5"}
	if err := preset(t, o, KindNtfy).(integrations.Validator).Validate(tg, integrations.Opened{}); err != nil {
		t.Fatal(err)
	}
	if tg.Settings["server"] != "https://ntfy.example.com" || tg.Settings["topic"] != "ops" || tg.Settings["priority"] != 5 {
		t.Errorf("ntfy settings not tidied: %#v", tg.Settings)
	}
}

// TestMessageSpeaksTheChannelsLanguageAndZone: the same event reads in
// German with Berlin time for one channel and in English with New York
// time for another.
func TestMessageSpeaksTheChannelsLanguageAndZone(t *testing.T) {
	o := options(t)
	de := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": "de", "time_zone": "Europe/Berlin"}}, alert())
	if de.Title != "Alarm: CPU above 90 %" {
		t.Errorf("German title: %q", de.Title)
	}
	if de.When != "03.12.2026, 01:12 CET" {
		t.Errorf("Berlin time: %q", de.When)
	}
	if de.LinkLabel != "In Fernhill Desk öffnen" {
		t.Errorf("German link label: %q", de.LinkLabel)
	}
	if len(de.Facts) != 2 || de.Facts[0] != (Fact{"Gerät", "PC-7 (123456789)"}) || de.Facts[1].Value != "Kritisch" {
		t.Errorf("German facts: %#v", de.Facts)
	}
	en := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": "en", "time_zone": "America/New_York"}}, alert())
	if en.Title != "Alert: CPU above 90 %" || en.When != "2 Dec 2026, 19:12 EST" {
		t.Errorf("English in New York: %q, %q", en.Title, en.When)
	}
	// no language and zone: the console's default language, the server's zone
	def := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{}}, alert())
	if def.Title != en.Title || def.When != "3 Dec 2026, 00:12 UTC" {
		t.Errorf("defaults: %q, %q", def.Title, def.When)
	}
	// a language that was removed from the console after the channel was made
	gone := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": "xx"}}, alert())
	if gone.Title != en.Title {
		t.Errorf("a missing language should fall back to the default: %q", gone.Title)
	}
}

// TestEveryEventHasAMessage: each event an integration can subscribe to,
// the test and the two workflow events read as a sentence in every
// language, with nothing left to fill in.
func TestEveryEventHasAMessage(t *testing.T) {
	o := options(t)
	types := append([]integrations.Type{integrations.WebhookTest}, integrations.Types...)
	files, _ := filepath.Glob(filepath.Join(langDir, "*.json"))
	if len(files) < 26 {
		t.Fatalf("%d language files", len(files))
	}
	for _, ty := range types {
		if _, ok := titles[ty]; !ok {
			t.Errorf("%s has no message of its own", ty)
		}
		for _, f := range files {
			lang := strings.TrimSuffix(filepath.Base(f), ".json")
			p := alert()
			p.Event.Type = ty
			p.Event.Data["id"], p.Event.Data["old_id"], p.Event.Data["new_id"] = "12", "111", "222"
			m := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": lang}}, p)
			if m.Title == "" || strings.ContainsAny(m.Title, "{}") || strings.Contains(m.Title, "channels.msg") {
				t.Errorf("%s in %s: title %q", ty, lang, m.Title)
			}
			if strings.Contains(m.Title, string(ty)) {
				t.Errorf("%s in %s falls back to the event's name: %q", ty, lang, m.Title)
			}
			for _, f := range m.Facts {
				if f.Label == "" || strings.Contains(f.Label, ".") {
					t.Errorf("%s in %s: fact label %q", ty, lang, f.Label)
				}
			}
		}
	}
}

// TestSessionMessageNamesTheAddress: a session's message says from which
// computer and address, and by whom.
func TestSessionMessageNamesTheAddress(t *testing.T) {
	p := alert()
	p.Event.Type = integrations.SessionStarted
	p.Event.Data = map[string]any{"from_id": "222222222", "from_name": "OPS-PC", "from_ip": "198.51.100.7", "username": "alice"}
	m := Options{Local: time.UTC}.Compose(&integrations.Target{Name: "Ops"}, p)
	got := map[string]string{}
	for _, f := range m.Facts {
		got[f.Label] = f.Value
	}
	if got["From"] != "OPS-PC (222222222)" || got["IP address"] != "198.51.100.7" || got["By"] != "alice" {
		t.Errorf("facts %#v", m.Facts)
	}
}

// TestLanguageFilesHoldEveryText: the English texts built into the
// package are a net; every language file has each key itself.
func TestLanguageFilesHoldEveryText(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(langDir, "*.json"))
	keys := make([]string, 0, len(english))
	for k := range english {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var root map[string]any
		if err := json.Unmarshal(raw, &root); err != nil {
			t.Fatal(err)
		}
		for _, k := range keys {
			var at any = root
			for _, part := range strings.Split(k, ".") {
				m, _ := at.(map[string]any)
				at = m[part]
			}
			text, _ := at.(string)
			if text == "" {
				t.Errorf("%s lacks %s", filepath.Base(f), k)
				continue
			}
			if filepath.Base(f) == "en.json" && text != english[k] {
				t.Errorf("en.json %s is %q, the package says %q", k, text, english[k])
			}
		}
	}
}

// TestWithoutLanguageFilesTheMessageIsEnglish: a console that has no
// language files (a test, a broken install) still writes messages.
func TestWithoutLanguageFilesTheMessageIsEnglish(t *testing.T) {
	m := Options{Local: time.UTC}.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": "de"}}, alert())
	if m.Title != "Alert: CPU above 90 %" || m.Facts[0].Label != "Device" || m.LinkLabel != "Open in Fernhill Desk" {
		t.Errorf("%#v", m)
	}
}

// TestTextFromOutsideIsNotMarkup: what a device or a person wrote can't
// mention a whole Slack channel, ping @everyone in Discord or draw a link
// in Teams.
func TestTextFromOutsideIsNotMarkup(t *testing.T) {
	o := options(t)
	body := func(kind string) string {
		req, err := preset(t, o, kind).Request(context.Background(), samples()[kind], integrations.Opened{Secrets: sampleSecrets()[kind]}, alert(), nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(req.Body)
		return string(raw)
	}
	if s := body(KindSlack); strings.Contains(s, "<!channel>") || !strings.Contains(s, "&lt;!channel&gt;") {
		t.Errorf("Slack markup not escaped: %s", s)
	}
	d := body(KindDiscord)
	var msg struct {
		AllowedMentions struct {
			Parse []string `json:"parse"`
		} `json:"allowed_mentions"`
	}
	_ = json.Unmarshal([]byte(d), &msg)
	if msg.AllowedMentions.Parse == nil || len(msg.AllowedMentions.Parse) != 0 || !strings.Contains(d, `"allowed_mentions":{"parse":[]}`) {
		t.Errorf("Discord may ping: %s", d)
	}
	if strings.Contains(d, "[link](https://evil.example)") {
		t.Errorf("Discord draws the link: %s", d)
	}
	if s := body(KindTeams); strings.Contains(s, "[link](https://evil.example)") || strings.Contains(s, " *now* ") {
		t.Errorf("Teams reads the text as Markdown: %s", s)
	}
}

// TestLongTextsFitTheServices: a message as long as a help request can be
// is cut to what each service accepts.
func TestLongTextsFitTheServices(t *testing.T) {
	o := options(t)
	p := alert()
	p.Event.Data["message"] = strings.Repeat("långt ", 2000)
	p.Event.Subject = strings.Repeat("x", 600)
	for _, kind := range Kinds {
		req, err := preset(t, o, kind).Request(context.Background(), samples()[kind], integrations.Opened{Secrets: sampleSecrets()[kind]}, p, nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(req.Body)
		limit := map[string]int{KindSlack: 16000, KindTeams: 16000, KindDiscord: 12000, KindNtfy: 6000, KindGotify: 16000, KindPushover: 4096}[kind]
		if len(raw) > limit {
			t.Errorf("%s: %d bytes", kind, len(raw))
		}
		if kind == KindNtfy {
			var b struct{ Message string }
			_ = json.Unmarshal(raw, &b)
			if len(b.Message) > 4096 || !utf8.ValidString(b.Message) {
				t.Errorf("ntfy message of %d bytes", len(b.Message))
			}
		}
		if kind == KindPushover {
			var b struct{ Message, Title string }
			_ = json.Unmarshal(raw, &b)
			if n := len([]rune(b.Message)); n > 1024 {
				t.Errorf("Pushover message of %d characters", n)
			}
			if n := len([]rune(b.Title)); n > 250 {
				t.Errorf("Pushover title of %d characters", n)
			}
		}
	}
}

// TestNtfyWithoutServerAndToken publishes to ntfy.sh without a login.
func TestNtfyWithoutServerAndToken(t *testing.T) {
	o := options(t)
	tg := &integrations.Target{Kind: KindNtfy, Name: "Ops", Settings: map[string]any{"topic": "ops"}}
	req, err := preset(t, o, KindNtfy).Request(context.Background(), tg, integrations.Opened{}, alert(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if req.URL.String() != "https://ntfy.sh/" || req.Header.Get("Authorization") != "" {
		t.Errorf("%s, Authorization %q", req.URL, req.Header.Get("Authorization"))
	}
	var b map[string]any
	_ = json.NewDecoder(req.Body).Decode(&b)
	if b["priority"] != 3.0 || b["topic"] != "ops" {
		t.Errorf("%v", b)
	}
}

// hook is a service that takes what a channel posts.
type hook struct {
	srv    *httptest.Server
	mu     sync.Mutex
	status int
	paths  []string
	bodies []string
}

func newHook(t *testing.T, status int) *hook {
	h := &hook{status: status}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.paths = append(h.paths, r.URL.RequestURI())
		h.bodies = append(h.bodies, string(b))
		h.mu.Unlock()
		w.WriteHeader(h.status)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func service(t *testing.T, db *store.DB) *integrations.Service {
	t.Helper()
	if err := integrations.Ensure(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	box, err := integrations.BoxFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	s := integrations.New(integrations.Options{DB: db, Box: box, Guard: &integrations.Guard{AllowLoopback: true},
		BaseURL: func() string { return "https://desk.example" }, ServerName: func() string { return "Fernhill Desk" }})
	o := options(t)
	o.Guard = s.Guard
	Register(o)
	return s
}

// TestChannelDeliversThroughTheCore: a channel made through the service
// gets the events it subscribes to as its service's message, on SQLite and
// PostgreSQL. Its address is sealed, comes back masked and shows up in no
// row of the delivery log, also when the delivery fails.
func TestChannelDeliversThroughTheCore(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := service(t, db)
		h := newHook(t, http.StatusOK)
		address := h.srv.URL + "/services/T0/B0/slacksecret"
		events := []integrations.Type{integrations.HelpRequestOpened}
		tg, shown, err := s.Create(ctx, integrations.Input{
			Kind: KindSlack, Name: new("Ops"), Events: &events,
			Settings: &map[string]any{"language": "de"}, Secrets: &map[string]string{"webhook_url": address},
		}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		if shown != "" {
			t.Errorf("a channel has no signing secret to show: %q", shown)
		}
		if v := s.ViewOf(tg); v.Secrets["webhook_url"] != integrations.Mask {
			t.Errorf("the address is answered as %q", v.Secrets["webhook_url"])
		}
		var row string
		if err := db.QueryRow(ctx, `SELECT secrets_sealed || ' ' || settings || ' ' || url FROM integration_targets WHERE id = ?`, tg.ID).Scan(&row); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(row, "slacksecret") {
			t.Errorf("the address is stored in clear: %s", row)
		}

		s.Emit(ctx, integrations.Event{Type: integrations.HelpRequestOpened, Subject: "Drucker kaputt",
			Link: integrations.HelpRequestsLink(), Data: map[string]any{"id": "9", "message": "Drucker kaputt", "hostname": "PC-7"}})
		s.Emit(ctx, integrations.Event{Type: integrations.DeviceOffline, Device: &integrations.Device{ID: "1"}})
		s.Step(ctx, nil, nil)
		if len(h.bodies) != 1 {
			t.Fatalf("%d requests, want the one event the channel subscribes to", len(h.bodies))
		}
		if h.paths[0] != "/services/T0/B0/slacksecret" {
			t.Errorf("posted to %s", h.paths[0])
		}
		if !strings.Contains(h.bodies[0], "Hilfeanfrage von PC-7") || !strings.Contains(h.bodies[0], "https://desk.example/help-requests") {
			t.Errorf("message: %s", h.bodies[0])
		}

		// the test button, in the channel's language
		if _, err := s.Test(ctx, tg.ID, "admin"); err != nil {
			t.Fatal(err)
		}
		if last := h.bodies[len(h.bodies)-1]; !strings.Contains(last, "Test von Fernhill Desk") || !strings.Contains(last, "Kanal Ops") {
			t.Errorf("test message: %s", last)
		}

		// a failure is logged without the address
		h.mu.Lock()
		h.status = http.StatusForbidden
		h.mu.Unlock()
		s.Emit(ctx, integrations.Event{Type: integrations.HelpRequestOpened, Data: map[string]any{"id": "10"}})
		s.Step(ctx, nil, nil)
		h.srv.Close()
		_, _ = s.Test(ctx, tg.ID, "admin")
		ds, err := s.Deliveries(ctx, tg.ID, 0)
		if err != nil || len(ds) != 4 {
			t.Fatalf("%d deliveries, %v", len(ds), err)
		}
		failed := 0
		for _, d := range ds {
			if d.Status != integrations.StatusSucceeded {
				failed++
			}
			if line, _ := json.Marshal(d); strings.Contains(string(line), "slacksecret") || strings.Contains(string(line), "/services/") {
				t.Errorf("the delivery log names the address: %s", line)
			}
		}
		if failed != 2 {
			t.Errorf("%d failed deliveries, want 2", failed)
		}

		// a change that sends the mask back keeps the address
		if _, _, err := s.Update(ctx, tg.ID, integrations.Input{Name: new("Ops 2"), Secrets: &map[string]string{"webhook_url": integrations.Mask}}); err != nil {
			t.Fatal(err)
		}
		after, _ := s.Target(ctx, tg.ID)
		if o, _ := s.Open(after); o.Secrets["webhook_url"] != address {
			t.Error("the mask did not keep the stored address")
		}
		// and one that empties it is refused: Slack needs it
		_, _, err = s.Update(ctx, tg.ID, integrations.Input{Secrets: &map[string]string{"webhook_url": ""}})
		if bad, ok := integrations.IsInvalid(err); !ok || bad.Field != "secrets.webhook_url" {
			t.Errorf("emptying the address: %v", err)
		}
	})
}

// TestPushoverPostsItsKeysToTheAPI: Pushover has one address for
// everyone; the keys travel in the body.
func TestPushoverPostsItsKeysToTheAPI(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := service(t, db)
		h := newHook(t, http.StatusOK)
		old := PushoverURL
		PushoverURL = h.srv.URL + "/1/messages.json"
		t.Cleanup(func() { PushoverURL = old })
		events := []integrations.Type{integrations.AlertRaised}
		secrets := sampleSecrets()[KindPushover]
		tg, _, err := s.Create(ctx, integrations.Input{Kind: KindPushover, Name: new("Phone"), Events: &events, Secrets: &secrets}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		d, err := s.Test(ctx, tg.ID, "admin")
		if err != nil || d.Status != integrations.StatusSucceeded {
			t.Fatalf("%v %+v", err, d)
		}
		var b map[string]any
		_ = json.Unmarshal([]byte(h.bodies[0]), &b)
		if h.paths[0] != "/1/messages.json" || b["token"] != secrets["app_token"] || b["user"] != secrets["user_key"] || b["priority"] != 0.0 {
			t.Errorf("%s %v", h.paths[0], b)
		}
	})
}

// Without language files each event has its English title.
func TestEveryEventHasATitleWithoutLanguageFiles(t *testing.T) {
	for _, ty := range append([]integrations.Type{integrations.WebhookTest}, integrations.Types...) {
		p := alert()
		p.Event.Type = ty
		if m := (Options{}).Compose(&integrations.Target{Name: "Ops"}, p); strings.TrimSpace(m.Title) == "" {
			t.Errorf("%s has no title", ty)
		}
	}
}
