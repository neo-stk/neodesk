package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"golang.org/x/crypto/nacl/secretbox"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto/devicevault"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
	"github.com/neodeskapp/neodesk/neodesk-server/relay"
)

// The key a device names in its heartbeats decides the format of the packets
// it gets, and the server asks for one it does not have.
func TestPacketsFollowTheKeyTheDeviceNames(t *testing.T) {
	srv, id, uuid, device, _, _ := newConnectionModeFixture(t)
	if err := srv.InitDeviceVault(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	app := newHybridApp(t, srv, id, device)
	mine, err := hybrid.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	other, err := hybrid.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.storeDevicePassword(id, devicePasswordTestPassword, devicePasswordTyped, devicePasswordManual, "boss"); err != nil {
		t.Fatal(err)
	}
	sequence := uint64(0)
	beat := func(report map[string]any) map[string]any {
		t.Helper()
		sequence++
		content := map[string]any{"id": id, "uuid": uuid}
		if report != nil {
			content["packet_key"] = report
		}
		payload, _ := json.Marshal(content)
		body, _ := json.Marshal(map[string]any{"id": id, "uuid": uuid, "neodesk_envelope": app.seal(sequence, "POST", "/api/heartbeat", "", string(payload))})
		req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(body))
		req.RemoteAddr = "198.51.100.7:9"
		rec := httptest.NewRecorder()
		srv.mux.get(srv).ServeHTTP(rec, req)
		if exact(t, rec.Body.Bytes())["packet_key_wanted"] != nil {
			t.Error("the question is outside of the sealed answer")
		}
		return app.open(rec.Body.Bytes())
	}
	names := func(key *hybrid.PrivateKey) map[string]any {
		return map[string]any{"format": 2, "sha256": hex.EncodeToString(digest(key.PublicKey()))}
	}
	sends := func(named, sent *hybrid.PrivateKey) map[string]any {
		report := names(named)
		report["public_key"] = b64(sent.PublicKey())
		return report
	}
	format := func(answer map[string]any) string {
		push, ok := answer["device_password"].(map[string]any)
		if !ok {
			t.Fatalf("no push in %#v", answer)
		}
		if push["format"] == nil {
			return "1"
		}
		return string(push["format"].(json.Number))
	}
	stored := func() string {
		value, err := srv.db.GetConfig("device_packet_key_" + id)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	for _, step := range []struct {
		name   string
		report map[string]any
		wanted bool
		format string
	}{
		{"an app of format 1", nil, false, "1"},
		{"names a key", names(mine), true, "1"},
		{"sends it", sends(mine, mine), false, "2"},
		{"names it", names(mine), false, "2"},
		{"names another", names(other), true, "1"},
		{"sends another one than it named", sends(mine, other), false, "1"},
		{"sends the other", sends(other, other), false, "2"},
		{"a format of the future", map[string]any{"format": 3, "sha256": "00"}, false, "1"},
		{"sends the first again", sends(mine, mine), false, "2"},
		{"an older app again", nil, false, "1"},
		{"sends garbage", map[string]any{"format": 2, "sha256": names(mine)["sha256"], "public_key": "%"}, false, "1"},
		{"sends its key", sends(mine, mine), false, "2"},
	} {
		answer := beat(step.report)
		if (answer["packet_key_wanted"] == true) != step.wanted || format(answer) != step.format {
			t.Errorf("%s: wanted %v, format %s", step.name, answer["packet_key_wanted"], format(answer))
		}
	}

	// What the device opens
	push := beat(names(mine))["device_password"].(map[string]any)
	packet, err := base64.StdEncoding.DecodeString(push["packet"].(string))
	if err != nil {
		t.Fatal(err)
	}
	open := func(label string, packet []byte) map[string]any {
		t.Helper()
		secret, err := mine.Decapsulate(packet[:1120])
		if err != nil {
			t.Fatal(err)
		}
		key, err := secret.Key(label, []byte(id), device.Public().(ed25519.PublicKey), mine.PublicKey(), packet[:1120])
		if err != nil {
			t.Fatal(err)
		}
		plain, ok := secretbox.Open(nil, packet[1120:], new([24]byte), &key)
		if !ok {
			t.Fatalf("%s: the device does not open the packet", label)
		}
		return exact(t, plain)
	}
	if got := open("neodesk packet2 password", packet); got["v"] != json.Number("2") || got["op"] != "set" || got["device_id"] != id {
		t.Errorf("the password packet: %v", got)
	}

	// A saved sign-in: format 2 only for a viewer that can hand it on
	public := device.Public().(ed25519.PublicKey)
	signin := devicevault.SigninPacket{V: 1, DeviceID: id, Session: "s-1", Password: "made-up"}
	sealed, number, err := srv.sealSignin(public, signin, true)
	if err != nil || number != 2 {
		t.Fatalf("format %d, %v", number, err)
	}
	if got := open("neodesk packet2 signin", sealed); got["password"] != "made-up" || got["v"] != json.Number("2") {
		t.Errorf("the sign-in packet: %v", got)
	}
	if _, number, err = srv.sealSignin(public, signin, false); err != nil || number != 1 {
		t.Errorf("a viewer of format 1 gets %d, %v", number, err)
	}
	// The key counts for the device that signed it only
	_, stranger, _ := ed25519.GenerateKey(nil)
	if _, ok := srv.packetKeys(id, stranger.Public().(ed25519.PublicKey)); ok {
		t.Error("a new install under the ID gets packets for the old one's key")
	}
	if stored() == "" {
		t.Fatal("no key is stored")
	}
	if err := srv.resetSecureDeviceState(id); err != nil || stored() != "" {
		t.Errorf("a new enrollment keeps the key: %v", err)
	}
}

// The viewer asks with the formats it knows, and the answer names the one it
// got.
func TestSigninAnswerNamesItsFormat(t *testing.T) {
	srv, id, _, device, _, _ := newConnectionModeFixture(t)
	if err := srv.InitDeviceVault(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	key, err := hybrid.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	srv.signinLiveFn = func(string) (relay.LivePair, bool) {
		return relay.LivePair{Initiator: webRemoteInitiator, Target: id, Account: 5, ConsoleSession: "c"}, true
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/peers/"+id+"/signin", `{"username":"admin","password":"made-up"}`); status != http.StatusOK {
		t.Fatalf("set: %d %s", status, body)
	}
	use := func(session, formats string) json.Number {
		t.Helper()
		status, body := asConsole(t, srv, http.MethodPost, "/api/peers/"+id+"/signin/use",
			`{"session":"`+session+`","account":5,"console_session":"c","mode":"sealed"`+formats+`}`)
		if status != http.StatusOK {
			t.Fatalf("use: %d %s", status, body)
		}
		return exact(t, []byte(body))["packet_format"].(json.Number)
	}
	if got := use("a", `,"packet_formats":[1,2]`); got != "1" {
		t.Errorf("without a key of the device: format %s", got)
	}
	public := device.Public().(ed25519.PublicKey)
	if srv.notePacketKey(id, public, &packetKeyReport{Format: 2, SHA256: hex.EncodeToString(digest(key.PublicKey())), PublicKey: b64(key.PublicKey())}) {
		t.Fatal("asked for the key it got")
	}
	for i, c := range []struct {
		formats string
		want    json.Number
	}{{`,"packet_formats":[1,2]`, "2"}, {`,"packet_formats":[1]`, "1"}, {"", "1"}, {`,"packet_formats":null`, "1"}} {
		if got := use(fmt.Sprint("s", i), c.formats); got != c.want {
			t.Errorf("%q: format %s, want %s", c.formats, got, c.want)
		}
	}
}
