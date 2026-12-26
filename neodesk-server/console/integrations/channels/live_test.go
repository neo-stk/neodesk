package channels

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
)

// The live tests send to real servers and read the message back. They run
// only when their address is given:
//
//	NEODESK_TEST_NTFY_URL    a ntfy server that takes anonymous posts
//	                         (docker run -p 8091:80 binwiederhier/ntfy serve)
//	NEODESK_TEST_GOTIFY_URL  a Gotify server with the first account
//	                         admin/admin (docker run -p 8092:80 gotify/server)
//
// Slack, Teams, Discord and Pushover have no server one can run; their
// requests are pinned by the golden files.

func live(t *testing.T, env string) string {
	t.Helper()
	address := strings.TrimRight(os.Getenv(env), "/")
	if address == "" {
		t.Skip(env + " is not set")
	}
	return address
}

// send makes the preset's request for the alert and sends it.
func send(t *testing.T, kind string, tg *integrations.Target, secrets map[string]string) {
	t.Helper()
	o := options(t)
	if err := preset(t, o, kind).(integrations.Validator).Validate(tg, integrations.Opened{Secrets: secrets}); err != nil {
		t.Fatalf("the channel is refused: %v", err)
	}
	req, err := preset(t, o, kind).Request(context.Background(), tg, integrations.Opened{Secrets: secrets}, alert(), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode < 200 || res.StatusCode > 299 {
		t.Fatalf("%s answered %d: %s", kind, res.StatusCode, body)
	}
}

func getJSON(t *testing.T, req *http.Request, into any) string {
	t.Helper()
	res, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: %d %s", req.Method, req.URL.Path, res.StatusCode, body)
	}
	if into != nil {
		if err := json.Unmarshal(body, into); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
	}
	return string(body)
}

func TestLiveNtfy(t *testing.T) {
	server := live(t, "NEODESK_TEST_NTFY_URL")
	topic := "neodesk-test-" + time.Now().Format("150405")
	tg := &integrations.Target{Kind: KindNtfy, Name: "Ops", Settings: map[string]any{"server": server, "topic": topic, "priority": 4, "language": "de", "time_zone": "Europe/Berlin"}}
	send(t, KindNtfy, tg, nil)

	req, _ := http.NewRequest(http.MethodGet, server+"/"+topic+"/json?poll=1", nil)
	var got struct {
		Event    string
		Topic    string
		Title    string
		Message  string
		Priority int
		Tags     []string
		Click    string
		Actions  []struct{ Action, Label, URL string }
	}
	raw := getJSON(t, req, &got)
	if got.Event != "message" || got.Topic != topic || got.Title != "Alarm: CPU above 90 %" || got.Priority != 4 {
		t.Errorf("stored as %s", raw)
	}
	if !strings.Contains(got.Message, "CPU is at 97 %") || !strings.Contains(got.Message, "Gerät: PC-7 (123456789)") || !strings.Contains(got.Message, "Fernhill Desk, 03.12.2026, 01:12 CET") {
		t.Errorf("message: %q", got.Message)
	}
	if got.Click != "https://desk.example/devices?open=123456789" || len(got.Actions) != 1 || got.Actions[0].Action != "view" || got.Actions[0].Label != "In Fernhill Desk öffnen" {
		t.Errorf("click and actions: %s", raw)
	}
	if len(got.Tags) != 1 || got.Tags[0] != "rotating_light" {
		t.Errorf("tags: %v", got.Tags)
	}
}

func TestLiveGotify(t *testing.T) {
	server := live(t, "NEODESK_TEST_GOTIFY_URL")
	as := func(method, path, body string) *http.Request {
		req, _ := http.NewRequest(method, server+path, strings.NewReader(body))
		req.SetBasicAuth("admin", "admin")
		req.Header.Set("Content-Type", "application/json")
		return req
	}
	var app struct {
		ID    int
		Token string
	}
	getJSON(t, as(http.MethodPost, "/application", `{"name":"NeoDesk test"}`), &app)
	if app.Token == "" {
		t.Fatal("no application token")
	}
	tg := &integrations.Target{Kind: KindGotify, Name: "Ops", Settings: map[string]any{"server": server + "/", "priority": 8, "language": "en"}}
	send(t, KindGotify, tg, map[string]string{"token": app.Token})

	var list struct {
		Messages []struct {
			Title    string
			Message  string
			Priority int
			Extras   map[string]map[string]any
		}
	}
	raw := getJSON(t, as(http.MethodGet, "/application/"+strconv.Itoa(app.ID)+"/message", ""), &list)
	if len(list.Messages) != 1 {
		t.Fatalf("messages: %s", raw)
	}
	m := list.Messages[0]
	if m.Title != "Alert: CPU above 90 %" || m.Priority != 8 || !strings.Contains(m.Message, "CPU is at 97 %") || !strings.Contains(m.Message, "Device: PC-7 (123456789)") {
		t.Errorf("stored as %s", raw)
	}
	click, _ := m.Extras["client::notification"]["click"].(map[string]any)
	if click["url"] != "https://desk.example/devices?open=123456789" || m.Extras["client::display"]["contentType"] != "text/plain" {
		t.Errorf("extras: %s", raw)
	}
	// a wrong token is refused by the server, not accepted silently
	req, err := preset(t, options(t), KindGotify).Request(context.Background(), tg, integrations.Opened{Secrets: map[string]string{"token": "wrong"}}, alert(), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("a wrong token answered %d", res.StatusCode)
	}
}
