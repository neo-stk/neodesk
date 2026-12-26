package meshcentral

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

func TestSanitizePathSegment(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"peer-123", "peer-123"},
		{"../etc/passwd", "___etc_passwd"},
		{"kvm/session", "kvm_session"},
		{"", "segment"},
	}
	for _, tc := range tests {
		if got := sanitizePathSegment(tc.in); got != tc.want {
			t.Errorf("sanitizePathSegment(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFmtFilenameSanitizesSegments(t *testing.T) {
	name := fmtFilename("../peer", "../../evil", "kvm/../x", time.Now())
	if strings.Contains(name, "..") {
		t.Fatalf("filename must not contain ..: %q", name)
	}
	if strings.Contains(name, "/") || strings.Contains(name, "\\") {
		t.Fatalf("filename must not contain path separators: %q", name)
	}
	if !strings.HasSuffix(name, ".mcrec") {
		t.Fatalf("expected .mcrec suffix: %q", name)
	}
}

func TestPathWithinDir(t *testing.T) {
	dir := filepath.Join("data", "mesh-recordings")
	inside := filepath.Join(dir, "peer_kvm_20260101-120000_abcd1234.mcrec")
	outside := filepath.Join(dir, "..", "secrets.txt")

	if !pathWithinDir(dir, inside) {
		t.Fatalf("expected %q to be inside %q", inside, dir)
	}
	if pathWithinDir(dir, outside) {
		t.Fatalf("expected %q to be outside %q", outside, dir)
	}
}

func TestOpenRelayRecorderPathConfinement(t *testing.T) {
	dir := t.TempDir()
	rec, path, err := openRelayRecorder(dir, "peer1", "relayid01", "kvm")
	if err != nil {
		t.Fatalf("openRelayRecorder: %v", err)
	}
	rec.Close()

	recordingsDir := filepath.Join(dir, "mesh-recordings")
	if !pathWithinDir(recordingsDir, path) {
		t.Fatalf("recording path escapes directory: %q", path)
	}
}

// A recording's name carries its time in the server's time zone: 11:30
// UTC on 14 March is 00:30 on 15 March in Auckland.
func TestFmtFilenameUsesTheServerZone(t *testing.T) {
	auckland, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(auckland))
	name := fmtFilename("peer", "relay123456", "kvm", time.Date(2026, 3, 14, 11, 30, 5, 0, time.UTC))
	if want := "peer_kvm_20260315-003005_relay123.mcrec"; name != want {
		t.Fatalf("fmtFilename = %q, want %q", name, want)
	}
}

// The recordings list names the whole device ID, also one with "_" in it.
func TestRecordingsListNamesDeviceAndType(t *testing.T) {
	dir := t.TempDir()
	rec, _, err := openRelayRecorder(dir, "Mab_cd12", "relayid01", "kvm")
	if err != nil {
		t.Fatal(err)
	}
	rec.Close()
	list, err := ListMeshRecordings(dir)
	if err != nil || len(list) != 1 {
		t.Fatalf("list %v, %v", list, err)
	}
	if list[0].PeerID != "Mab_cd12" || list[0].SessionType != "kvm" {
		t.Errorf("device %q, type %q, want Mab_cd12 and kvm", list[0].PeerID, list[0].SessionType)
	}
}

// TestABrowserHearsThatItsSessionIsNotRecorded: a session that asked for a
// recording goes on without one when the file can't be made or written. Its
// browser hears it, the agent doesn't, and the audit entry says why.
func TestABrowserHearsThatItsSessionIsNotRecorded(t *testing.T) {
	for _, c := range []struct {
		name     string
		protocol int
		opens    bool // the file can be made, and fails later
	}{
		{"desktop, no file", relayProtocolKVM, false},
		{"desktop, a write fails", relayProtocolKVM, true},
		{"terminal, no file", relayProtocolTerminal, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newRelayWorld(t, time.Minute)
			trail := audit.NewLogger("")
			w.gw.SetAuditLogger(trail)
			dir := t.TempDir()
			w.gw.cfg.DBPath = filepath.Join(dir, "server.db")
			if !c.opens {
				// A file where the recordings folder belongs
				if err := os.WriteFile(filepath.Join(dir, "mesh-recordings"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			id, _, err := w.gw.createRelayTunnel("Mpeer0001", "anna", "/", c.protocol, "test", true, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			kind := "p=" + string(rune('0'+c.protocol)) + "&id=" + id
			dial := func(query string) *websocket.Conn {
				t.Helper()
				conn, _, err := websocket.Dial(ctx, w.url+"?"+kind+query, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.CloseNow() })
				return conn
			}
			expect := func(who string, conn *websocket.Conn, want ...string) {
				t.Helper()
				for _, text := range want {
					if _, data, err := conn.Read(ctx); err != nil || string(data) != text {
						t.Fatalf("the %s got %q %v, want %q", who, data, err, text)
					}
				}
			}
			agent := dial("&rauth=" + w.cookie(t, id, "nodeA"))
			browser := dial("&auth=" + w.browserCookie(t, id, "nodeA"))
			signal := RelayConnectSignal(c.opens)
			expect("agent", agent, signal)
			expect("browser", browser, signal)
			if c.opens {
				v, _ := w.gw.relayHubs.Load(id)
				hub := v.(*relayHub)
				hub.mu.Lock()
				hub.recorder.file.Close()
				hub.mu.Unlock()
				if err := agent.Write(ctx, websocket.MessageText, []byte("picture")); err != nil {
					t.Fatal(err)
				}
			}
			expect("browser", browser, recordingFailedNotice)
			if c.opens {
				expect("browser", browser, "picture")
				// Said once, and a viewer who comes later hears it too
				if err := agent.Write(ctx, websocket.MessageText, []byte("more")); err != nil {
					t.Fatal(err)
				}
				expect("browser", browser, "more")
				expect("later browser", dial("&auth="+w.browserCookie(t, id, "nodeA")), RelayConnectSignal(false), recordingFailedNotice)
			}
			if err := browser.Write(ctx, websocket.MessageText, []byte(string(rune('0'+c.protocol)))); err != nil {
				t.Fatal(err)
			}
			expect("agent", agent, string(rune('0'+c.protocol)))
			browser.CloseNow()
			agent.CloseNow()
			// The entry comes after the sockets have closed
			for ; ctx.Err() == nil; time.Sleep(10 * time.Millisecond) {
				for _, e := range trail.Recent(10) {
					if e.Details["event"] == "mesh_session_end" {
						if e.Details["recording_error"] == "" || (e.Details["recording"] != "") != c.opens {
							t.Errorf("the audit entry: %v", e.Details)
						}
						return
					}
				}
			}
			t.Error("no audit entry of the session's end")
		})
	}
}
