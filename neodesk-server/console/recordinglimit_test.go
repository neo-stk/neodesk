package console

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// TestRecordingUploadsHaveALimitOfTheirOwn: the uploads of recordings count
// per computer and apart from everything else, on the client API port and on
// the console's. Ten computers behind one address send a piece a second each,
// the most the apps do for a screen, and nobody has to wait.
func TestRecordingUploadsHaveALimitOfTheirOwn(t *testing.T) {
	const address = "203.0.113.9:40000"
	for _, way := range []string{"client API port", "console's port"} {
		t.Run(way, func(t *testing.T) {
			sdb := storetest.Migrated(t)
			apiSrv := api.New(config.DefaultConfig(), storetest.GoServer(t, sdb), peer.NewMap(), nil, "test")
			w := newWorld(t, setup{db: sdb, api: apiSrv.InternalHandler(), listener: apiSrv.ListenerHandler(),
				configure: func(c *consoleconfig.Config) { c.APIEnabled, c.ClientAPIProxy = true, true }})
			apiSrv.SetDeviceChat(w.s.DeviceChatHandler())
			port := http.Handler(w.s)
			if way == "client API port" {
				port = w.s.ClientAPIHandler()
			}
			const computers = 12
			token := func(i int) string { return fmt.Sprintf("device-token-of-computer-%d", i) }
			for i := range computers {
				for _, q := range []string{
					`INSERT INTO peers (id) VALUES (?)`,
					`INSERT INTO device_tokens (peer_id, token_hash, status, max_uses, use_count, created_by) VALUES (?, ?, 'active', 0, 0, 'system')`,
				} {
					args := []any{fmt.Sprintf("9003000%02d", i), authn.HashDeviceToken(token(i))}
					if _, err := sdb.Exec(context.Background(), q, args[:strings.Count(q, "?")]...); err != nil {
						t.Fatal(err)
					}
				}
			}
			send := func(method, path, token string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, nil)
				r.RemoteAddr = address
				r.Header.Set("Content-Type", "application/octet-stream")
				if token != "" {
					r.Header.Set("Authorization", "Bearer "+token)
				}
				rec := httptest.NewRecorder()
				port.ServeHTTP(rec, r)
				return rec
			}
			// uploads sends n and returns how many were let in
			uploads := func(token string, n int) (in int) {
				for range n {
					if send("POST", "/api/record?type=part&file=a.webm&offset=0&length=0", token).Code != http.StatusTooManyRequests {
						in++
					}
				}
				return in
			}

			for i := range 10 {
				if in := uploads(token(i), 60); in != 60 {
					t.Fatalf("computer %d of ten: %d of 60 uploads a minute let in", i+1, in)
				}
			}
			if rec := send("GET", "/api/nd/recording-rule", token(0)); rec.Code == http.StatusTooManyRequests {
				t.Errorf("another call of a computer that uploads: %d %s", rec.Code, rec.Body)
			}

			if in := uploads(token(10), 300); in != 240 {
				t.Errorf("one computer alone: %d of 300 uploads let in, want 240", in)
			}
			if rec := send("POST", "/api/record?type=part", token(10)); rec.Header().Get("Retry-After") == "" {
				t.Errorf("%d without Retry-After", rec.Code)
			}
			if in := uploads(token(11), 60); in != 60 {
				t.Errorf("another computer beside it: %d of 60 uploads let in", in)
			}

			// Without a live token an upload counts as any other request
			for name, bad := range map[string]string{"no token": "", "an unknown token": "no-token-of-this-server"} {
				if in := uploads(bad, 150); in > 100 {
					t.Errorf("%s: %d of 150 uploads let in", name, in)
				}
			}
		})
	}
}

// TestViewerRecordingsHaveALimitOfTheirOwn: the browser viewer's uploads count
// per recording and apart from everything else. Ten supporters and a guest
// behind one address send a piece a second each, and nobody has to wait.
func TestViewerRecordingsHaveALimitOfTheirOwn(t *testing.T) {
	w, _ := roleWorld(t)
	begin := func(start recordings.Start) string {
		start.DeviceID, start.Kind, start.Format, start.Mode = "PC1", "terminal", "cast", recordings.ModeAlways
		rec, err := w.s.deps.Recordings.Begin(context.Background(), start)
		if err != nil {
			t.Fatal(err)
		}
		return rec.ID
	}
	type viewer struct {
		*agent
		recording, token string
		sent             int
	}
	var viewers []*viewer
	for i := range 12 {
		id := int64(9100 + i)
		viewers = append(viewers, &viewer{agent: w.account(id, "operator"), recording: begin(recordings.Start{Source: "browser", UserID: &id})})
	}
	token, hash := recordings.NewUploadToken()
	guest := &viewer{agent: w.agent(), token: token, recording: begin(recordings.Start{Source: "guest", GuestLink: "link-1", UploadTokenHash: hash})}
	// uploads sends n pieces to a recording and counts the answers
	uploads := func(v *viewer, recording string, n int) map[int]int {
		answers := map[int]int{}
		for range n {
			header := []string{"Content-Type", "application/octet-stream", "X-CSRF-Token", v.csrf()}
			if v.token != "" {
				header = append(header, "X-Recording-Token", v.token)
			}
			status := v.do("PUT", fmt.Sprintf("/api/recordings/%s/upload/%d", recording, v.sent), "x", header...).status
			if answers[status]++; status == http.StatusOK {
				v.sent++
			}
		}
		return answers
	}

	for i, v := range append(viewers[:10:10], guest) {
		if got := uploads(v, v.recording, 60); got[http.StatusOK] != 60 {
			t.Fatalf("viewer %d of eleven, 60 pieces: %v", i+1, got)
		}
	}
	if got := uploads(viewers[10], viewers[10].recording, 300); got[http.StatusOK] != 240 || got[http.StatusTooManyRequests] != 60 {
		t.Errorf("one recording alone, 300 pieces: %v, want 240 let in", got)
	}

	// Without the right to the recording a piece counts as any other request
	another := viewers[11].recording
	if got := uploads(viewers[0], another, 60); got[http.StatusForbidden] != 60 {
		t.Errorf("60 pieces for another account's recording: %v", got)
	}
	if got := uploads(&viewer{agent: w.agent(), token: "no-token-of-this-server"}, another, 60); got[http.StatusTooManyRequests] < 20 {
		t.Errorf("60 more with an unknown token: %v, want at most 40 let in", got)
	}
	if got := uploads(viewers[11], another, 60); got[http.StatusOK] != 60 {
		t.Errorf("60 pieces of the account itself after that: %v", got)
	}
}
