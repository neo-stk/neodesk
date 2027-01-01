package meshcentral_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/meshcentral"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

const meshPeer = "Mpeer0001"

// guestWorld is the API server with a mesh agent connected as meshPeer; calls
// are the console's for the account anna, a technician.
type guestWorld struct {
	t        *testing.T
	srv      *api.Server
	database db.Database
	url      string
	// sent is what the server told the agent
	sent <-chan string
}

func newGuestWorld(t *testing.T) *guestWorld {
	t.Helper()
	gw, cfg, database, url, sent := meshcentral.GatewayWithAgent(t, meshPeer, 50*time.Millisecond)
	if err := database.CreateUser(&db.User{Username: "anna", PasswordHash: "x", Role: auth.RoleOperator}); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertPeer(&db.Peer{ID: meshPeer, DeviceType: "mesh_agent"}); err != nil {
		t.Fatal(err)
	}
	srv := api.New(cfg, database, peer.NewMap(), nil, "test")
	srv.SetMeshGateway(gw)
	return &guestWorld{t: t, srv: srv, database: database, url: url, sent: sent}
}

func (w *guestWorld) call(method, path, body string) (int, map[string]any) {
	w.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50000"
	req = req.WithContext(api.WithIdentity(req.Context(), api.Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: "anna"}))
	rec := httptest.NewRecorder()
	w.srv.InternalHandler().ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// Every desktop opened with a guest link counts as one use of it.
func TestAGuestLinkCountsItsMeshDesktops(t *testing.T) {
	w := newGuestWorld(t)
	status, link := w.call(http.MethodPost, "/api/guest/access-links", `{"peer_ids":["`+meshPeer+`"],"max_uses":1}`)
	if status != http.StatusCreated {
		t.Fatalf("link: %d %v", status, link)
	}
	desktop := "/api/mesh/devices/" + meshPeer + "/desktop?guest=" + link["token"].(string)
	if status, answer := w.call(http.MethodPost, desktop, `{}`); status != http.StatusOK {
		t.Fatalf("first desktop: %d %v", status, answer)
	}
	if status, answer := w.call(http.MethodPost, desktop, `{}`); status != http.StatusForbidden {
		t.Errorf("second desktop of a link for one use: %d %v, want 403", status, answer)
	}
}

// The share button's link is a guest link: it is listed, and taking it back
// ends the desktop that runs on it.
func TestAShareLinkIsAGuestLink(t *testing.T) {
	w := newGuestWorld(t)
	status, link := w.call(http.MethodPost, "/api/mesh/devices/"+meshPeer+"/share", `{"ttl_minutes":30,"view_only":true}`)
	if status != http.StatusOK || link["path"] != "/remote/"+meshPeer+"?transport=mesh&guest="+link["token"].(string) {
		t.Fatalf("share link: %d %v", status, link)
	}
	_, list := w.call(http.MethodGet, "/api/guest/access-links", "")
	grants, _ := list["grants"].([]any)
	if len(grants) != 1 || grants[0].(map[string]any)["created_by"] != "anna" || grants[0].(map[string]any)["view_only"] != true {
		t.Fatalf("guest links %v, want anna's one, view only", list)
	}
	desktop := "/api/mesh/devices/" + meshPeer + "/desktop?guest=" + link["token"].(string)
	status, tunnel := w.call(http.MethodPost, desktop, `{}`)
	if status != http.StatusOK {
		t.Fatalf("desktop: %d %v", status, tunnel)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	viewer, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(w.url, "http")+tunnel["browser_url"].(string), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.CloseNow()
	ended := make(chan error, 1)
	go func() {
		_, _, err := viewer.Read(ctx)
		ended <- err
	}()
	select {
	case err := <-ended:
		t.Fatalf("the desktop ended while its link is good: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if status, answer := w.call(http.MethodDelete, "/api/guest/access-links/"+grants[0].(map[string]any)["id"].(string), ""); status != http.StatusOK {
		t.Fatalf("take back: %d %v", status, answer)
	}
	if err := <-ended; websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Errorf("the desktop after its link was taken back: %v, want it closed", err)
	}
	if status, answer := w.call(http.MethodPost, desktop, `{}`); status != http.StatusForbidden {
		t.Errorf("another desktop: %d %v, want 403", status, answer)
	}
}

// The question to the person at the computer names the account the server
// knows, whatever the request says, and no account for a guest link.
func TestTheQuestionNamesWhoOpensTheSession(t *testing.T) {
	w := newGuestWorld(t)
	if status, answer := w.call(http.MethodPost, "/api/mesh/groups", `{"groups":[{"id":"default","name":"Default","ask_desktop":true,"ask_terminal":true}]}`); status != http.StatusOK {
		t.Fatalf("groups: %d %v", status, answer)
	}
	if status, answer := w.call(http.MethodPost, "/api/mesh/devices/"+meshPeer+"/group", `{"group_id":"default"}`); status != http.StatusOK {
		t.Fatalf("group: %d %v", status, answer)
	}
	_, link := w.call(http.MethodPost, "/api/mesh/devices/"+meshPeer+"/share", `{"ttl_minutes":30,"view_only":true}`)
	for _, c := range []struct{ path, who string }{
		{"/desktop?username=boss&realname=boss", "anna"},
		{"/terminal?username=boss", "anna"},
		{"/desktop?guest=" + link["token"].(string), "Somebody with a guest link"},
	} {
		status, answer := w.call(http.MethodPost, "/api/mesh/devices/"+meshPeer+c.path, `{"username":"boss","realname":"boss"}`)
		if status != http.StatusOK || answer["asks_person"] != true {
			t.Fatalf("%s: %d %v", c.path, status, answer)
		}
		var msg struct {
			Username string `json:"username"`
			Realname string `json:"realname"`
			Options  struct {
				Text string `json:"consentMsg"`
			} `json:"soptions"`
		}
		select {
		case raw := <-w.sent:
			if err := json.Unmarshal([]byte(raw), &msg); err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the agent got no tunnel", c.path)
		}
		if msg.Username != c.who || msg.Realname != c.who || !strings.HasPrefix(msg.Options.Text, c.who+" wants to ") {
			t.Errorf("%s asks with %+v, want the name %q", c.path, msg, c.who)
		}
	}
}
