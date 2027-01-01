package signal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// signedInController makes an account with a client login session and
// returns the account's id and the session's token.
func signedInController(t *testing.T, database db.Database, name string) (int64, string) {
	t.Helper()
	user := &db.User{Username: name, PasswordHash: "hash", Role: "operator"}
	if err := database.CreateUser(user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	token := strings.Repeat(hex.EncodeToString([]byte{byte(user.ID)}), 32)
	sum := sha256.Sum256([]byte(token))
	if err := database.CreateClientSession(&db.ClientSession{
		TokenHash: hex.EncodeToString(sum[:]),
		UserID:    user.ID,
		ExpiresAt: httpx.TimeOf(time.Now().Add(24 * time.Hour)),
		CreatedAt: httpx.TimeOf(time.Now()),
	}); err != nil {
		t.Fatalf("CreateClientSession: %v", err)
	}
	return user.ID, token
}

// featuresOf answers SetControllerFeatures from a fixed list per account.
func featuresOf(off map[int64][]string) ControllerFeatures {
	return func(_ context.Context, userID int64) ([]string, error) {
		return off[userID], nil
	}
}

// sessionPath is a request that starts a session at the target.
type sessionPath struct {
	name string
	run  func(srv *Server, target, token string, initiator *net.UDPAddr)
}

var sessionPaths = []sessionPath{
	{"punch hole over UDP", func(srv *Server, target, token string, initiator *net.UDPAddr) {
		srv.handlePunchHoleRequest(&pb.PunchHoleRequest{Id: target, Token: token}, initiator)
	}},
	{"punch hole over TCP", func(srv *Server, target, token string, initiator *net.UDPAddr) {
		srv.handlePunchHoleRequestTCPWithHint(&pb.PunchHoleRequest{Id: target, Token: token}, initiator, peer.ConnTCP)
	}},
	{"forced relay of a UDP punch hole", func(srv *Server, target, token string, initiator *net.UDPAddr) {
		srv.handlePunchHoleRequest(&pb.PunchHoleRequest{Id: target, Token: token, ForceRelay: true}, initiator)
	}},
	// Each relay request gets its own UUID: the relay tickets live in one
	// registry for the whole package, and a ticket another test left for a
	// different pair refuses the request for 30 seconds
	{"relay over UDP", func(srv *Server, target, token string, initiator *net.UDPAddr) {
		srv.handleRequestRelay(&pb.RequestRelay{Id: target, Uuid: uuid.NewString(), Token: token}, initiator)
	}},
	{"relay over TCP", func(srv *Server, target, token string, initiator *net.UDPAddr) {
		srv.handleRequestRelayTCP(&pb.RequestRelay{Id: target, Uuid: uuid.NewString(), Token: token}, initiator, peer.ConnTCP)
	}},
}

// permissionsAtTarget reads the next session message of the target and
// returns its control_permissions.
func permissionsAtTarget(t *testing.T, recv *net.UDPConn) *pb.ControlPermissions {
	t.Helper()
	msg := readUDPRendezvous(t, recv)
	switch {
	case msg.GetPunchHole() != nil:
		return msg.GetPunchHole().GetControlPermissions()
	case msg.GetRequestRelay() != nil:
		return msg.GetRequestRelay().GetControlPermissions()
	case msg.GetFetchLocalAddr() != nil:
		return msg.GetFetchLocalAddr().GetControlPermissions()
	}
	t.Fatalf("the target got %v, not a session message", msg)
	return nil
}

// bitsOff is control_permissions with the permissions turned off.
func bitsOff(permissions ...pb.ControlPermissions_Permission) uint64 {
	var bits uint64
	for _, p := range permissions {
		bits |= 1 << (2 * uint(p))
	}
	return bits
}

// A session a signed-in controller starts carries the features its
// account may not use as "off" to the device, on every path that starts
// one; nothing is ever turned on.
func TestSessionsOfASignedInControllerTurnItsFeaturesOff(t *testing.T) {
	want := bitsOff(pb.ControlPermissions_file, pb.ControlPermissions_remote_printer, pb.ControlPermissions_clipboard)
	for _, path := range sessionPaths {
		t.Run(path.name, func(t *testing.T) {
			srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
			srv.cfg.P2PFirst = false
			srv.localIP.Store("198.51.100.20")
			recv, targetAddr := attachTestUDPPair(t, srv)
			putOnlinePeer(srv, "FEATTGT01", targetAddr.IP.String(), targetAddr.Port, peer.ConnUDP)
			userID, token := signedInController(t, database, "feat-op")
			srv.SetControllerFeatures(featuresOf(map[int64][]string{userID: {"file_transfer", "clipboard"}}))

			path.run(srv, "FEATTGT01", token, udpAddr("203.0.113.71", 51000))
			got := permissionsAtTarget(t, recv)
			if got.GetPermissions() != want {
				t.Fatalf("control_permissions = %#x, want %#x", got.GetPermissions(), want)
			}
		})
	}
}

// The LAN address exchange carries them too.
func TestLANExchangeOfASignedInControllerTurnsItsFeaturesOff(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.cfg.SameNATRelay = false
	srv.cfg.P2PFallbackMs = 500
	recv, targetAddr := attachTestUDPPair(t, srv)
	_, initiatorAddr := openLANInitiator(t)
	t.Cleanup(func() { srv.cancelPendingLAN(pendingLANKey("FEATLAN01", initiatorAddr)) })
	putOnlinePeer(srv, "FEATLAN01", targetAddr.IP.String(), targetAddr.Port, peer.ConnUDP)
	userID, token := signedInController(t, database, "feat-lan")
	srv.SetControllerFeatures(featuresOf(map[int64][]string{userID: {"remote_control", "terminal"}}))

	srv.handlePunchHoleRequest(&pb.PunchHoleRequest{Id: "FEATLAN01", Token: token}, initiatorAddr)
	fetch := readUDPRendezvous(t, recv).GetFetchLocalAddr()
	if fetch == nil {
		t.Fatal("expected FetchLocalAddr at the target")
	}
	if want := bitsOff(pb.ControlPermissions_keyboard, pb.ControlPermissions_terminal); fetch.GetControlPermissions().GetPermissions() != want {
		t.Fatalf("control_permissions = %#x, want %#x", fetch.GetControlPermissions().GetPermissions(), want)
	}
}

// What control_permissions a session gets for each kind of controller:
// the device decides alone without an account or with every feature on,
// and every feature is off when the account's features cannot be looked
// up.
func TestSessionPermissionsByController(t *testing.T) {
	allOff := bitsOff(pb.ControlPermissions_keyboard, pb.ControlPermissions_file, pb.ControlPermissions_remote_printer,
		pb.ControlPermissions_clipboard, pb.ControlPermissions_audio, pb.ControlPermissions_tunnel,
		pb.ControlPermissions_terminal, pb.ControlPermissions_restart, pb.ControlPermissions_privacy_mode)
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	addr := udpAddr("203.0.113.72", 51000)
	userID, token := signedInController(t, database, "feat-kinds")

	if got := srv.sessionPolicy(token, addr, false, pb.ConnType_DEFAULT_CONN).permissions; got != nil {
		t.Errorf("before the console sets the lookup: %#x", got.GetPermissions())
	}
	srv.SetControllerFeatures(featuresOf(map[int64][]string{userID: {}}))
	if got := srv.sessionPolicy(token, addr, false, pb.ConnType_DEFAULT_CONN).permissions; got != nil {
		t.Errorf("every feature on: %#x", got.GetPermissions())
	}
	if got := srv.sessionPolicy("", addr, false, pb.ConnType_DEFAULT_CONN).permissions; got != nil {
		t.Errorf("no token: %#x", got.GetPermissions())
	}
	if got := srv.sessionPolicy(strings.Repeat("cd", 32), addr, false, pb.ConnType_DEFAULT_CONN).permissions; got != nil {
		t.Errorf("a token nobody holds: %#x", got.GetPermissions())
	}
	everything := []string{}
	for _, f := range access.ClientFeatures {
		everything = append(everything, f.Key)
	}
	srv.SetControllerFeatures(featuresOf(map[int64][]string{userID: everything}))
	if got := srv.sessionPolicy(token, addr, false, pb.ConnType_DEFAULT_CONN).permissions.GetPermissions(); got != allOff {
		t.Errorf("every feature off: %#x, want %#x", got, allOff)
	}
	srv.SetControllerFeatures(func(context.Context, int64) ([]string, error) { return nil, errors.New("store down") })
	if got := srv.sessionPolicy(token, addr, false, pb.ConnType_DEFAULT_CONN).permissions.GetPermissions(); got != allOff {
		t.Errorf("failed lookup: %#x, want %#x", got, allOff)
	}
	srv.SetControllerFeatures(nil)
	if got := srv.sessionPolicy(token, addr, false, pb.ConnType_DEFAULT_CONN).permissions; got != nil {
		t.Errorf("after the console stopped: %#x", got.GetPermissions())
	}
}

// Every switch of the access sheet that is not locked turns off at least
// one session permission, so no switch is saved without an effect on
// RustDesk sessions.
func TestEverySwitchTurnsOffASessionPermission(t *testing.T) {
	for _, feature := range access.ClientFeatures {
		if feature.HardLock {
			continue
		}
		if len(featurePermissions[feature.Key]) == 0 {
			t.Errorf("switch %q turns off no session permission", feature.Key)
		}
	}
}

// enableAll is a control_permissions value that turns every session
// permission on: two bits per permission, 2 meaning enable.
const enableAll uint64 = 0xAAAAAAAAAAAAAAAA

// The device gets the relay request without the controller's own
// control_permissions and login token, on the UDP and the TCP path: a
// controller cannot switch on a feature the device turned off, and the
// device never sees the controller's token.
func TestRelayRequestToTheDeviceDropsTheControllersPermissionsAndToken(t *testing.T) {
	for _, path := range []string{"udp", "tcp"} {
		t.Run(path, func(t *testing.T) {
			srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
			srv.localIP.Store("198.51.100.20")
			recv, targetAddr := attachTestUDPPair(t, srv)
			putOnlinePeer(srv, "PERMTGT01", targetAddr.IP.String(), targetAddr.Port, peer.ConnUDP)
			putOnlinePeer(srv, "PERMINIT1", "203.0.113.70", 51000, peer.ConnTCP)
			req := &pb.RequestRelay{
				Id:                 "PERMTGT01",
				Uuid:               "perm-relay-uuid",
				Token:              "controller-login-token",
				ControlPermissions: &pb.ControlPermissions{Permissions: enableAll},
			}
			if path == "udp" {
				srv.handleRequestRelay(req, udpAddr("203.0.113.70", 51000))
			} else {
				srv.handleRequestRelayTCP(req, udpAddr("203.0.113.70", 51000), peer.ConnTCP)
			}
			got := readUDPRendezvous(t, recv).GetRequestRelay()
			if got == nil {
				t.Fatal("the device got no relay request")
			}
			if got.GetUuid() != "perm-relay-uuid" {
				t.Fatalf("uuid = %q", got.GetUuid())
			}
			if got.GetControlPermissions() != nil {
				t.Errorf("the device got the controller's control_permissions %#x", got.GetControlPermissions().GetPermissions())
			}
			if got.GetToken() != "" {
				t.Errorf("the device got the controller's token %q", got.GetToken())
			}
		})
	}
}

// The console's web client names the signed-in account in its panel
// proof: the account's features apply to the sessions it starts. A
// guest's proof names none, so the device decides alone.
func TestWebClientSessionsCarryTheAccountsFeatures(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeManaged)
	recv, targetAddr := attachTestUDPPair(t, srv)
	putOnlinePeer(srv, "WEBFEAT01", targetAddr.IP.String(), targetAddr.Port, peer.ConnUDP)
	srv.SetControllerFeatures(featuresOf(map[int64][]string{9: {"clipboard", "reboot"}}))
	addr := serveTCPOnLoopback(t, srv)

	if rr, err := relayRequestOverTCP(t, addr, srv.PanelProofForBrowser(9, "", false, ""), "WEBFEAT01"); err != nil || rr.RefuseReason != "" {
		t.Fatalf("account's web client: %+v, %v", rr, err)
	}
	want := bitsOff(pb.ControlPermissions_clipboard, pb.ControlPermissions_restart)
	if got := permissionsAtTarget(t, recv); got.GetPermissions() != want {
		t.Fatalf("account's web client: control_permissions = %#x, want %#x", got.GetPermissions(), want)
	}

	if rr, err := relayRequestOverTCPWithUUID(t, addr, srv.PanelProofForBrowser(0, "", false, ""), "WEBFEAT01", "panel-proof-guest-WEBFEAT01"); err != nil || rr.RefuseReason != "" {
		t.Fatalf("guest's web client: %+v, %v", rr, err)
	}
	if got := permissionsAtTarget(t, recv); got != nil {
		t.Fatalf("guest's web client: control_permissions = %#x, want none", got.GetPermissions())
	}
}

// The proof is the secret, then nothing or the account's id; anything
// else after the secret is not a proof.
func TestReadPanelProof(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	message := func(frame []byte) *pb.RendezvousMessage {
		t.Helper()
		var msg pb.RendezvousMessage
		// A one-byte header (length*4) or a two-byte one (length*4+1)
		body := frame[1:]
		if frame[0]&3 == 1 {
			body = frame[2:]
		}
		if err := proto.Unmarshal(body, &msg); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return &msg
	}
	withField := func(field []byte) *pb.RendezvousMessage {
		var msg pb.RendezvousMessage
		msg.ProtoReflect().SetUnknown(append(append([]byte(nil), srv.panelProof...), field...))
		return &msg
	}
	handle := strings.Repeat("ab", 16)
	account9 := protowire.AppendVarint(protowire.AppendTag(nil, panelAccountField, protowire.VarintType), 9)
	for _, c := range []struct {
		name    string
		msg     *pb.RendezvousMessage
		userID  int64
		ok      bool
		session string
	}{
		{"guest", message(srv.PanelProofForBrowser(0, "", false, "")), 0, true, ""},
		{"account", message(srv.PanelProofForBrowser(9, "", false, "")), 9, true, ""},
		{"large account id", message(srv.PanelProofForBrowser(1<<40, "", false, "")), 1 << 40, true, ""},
		{"account and console session", message(srv.PanelProofForBrowser(9, handle, false, "")), 9, true, handle},
		{"a guest names no console session", message(srv.PanelProofForBrowser(0, handle, false, "")), 0, true, ""},
		{"console session of another form", withField(protowire.AppendBytes(protowire.AppendTag(account9, panelSessionField, protowire.BytesType), []byte("short"))), 0, false, ""},
		{"console session before the account", withField(append(protowire.AppendBytes(protowire.AppendTag(nil, panelSessionField, protowire.BytesType), []byte(handle)), account9...)), 0, false, ""},
		{"account 0", withField(protowire.AppendVarint(protowire.AppendTag(nil, panelAccountField, protowire.VarintType), 0)), 0, false, ""},
		{"another field", withField(protowire.AppendVarint(protowire.AppendTag(nil, 1003, protowire.VarintType), 9)), 0, false, ""},
		{"console session as a number", withField(protowire.AppendVarint(protowire.AppendTag(account9, panelSessionField, protowire.VarintType), 9)), 0, false, ""},
		{"account as bytes", withField(protowire.AppendBytes(protowire.AppendTag(nil, panelAccountField, protowire.BytesType), []byte{9})), 0, false, ""},
		{"bytes after the account", withField(append(protowire.AppendVarint(protowire.AppendTag(nil, panelAccountField, protowire.VarintType), 9), 0x08, 0x01)), 0, false, ""},
		{"another secret", message(New(config.DefaultConfig(), nil, nil).PanelProofForBrowser(9, "", false, "")), 0, false, ""},
	} {
		got, ok := srv.readPanel(c.msg)
		if got.userID != c.userID || ok != c.ok || got.session != c.session {
			t.Errorf("%s: (%d, %q, %v), want (%d, %q, %v)", c.name, got.userID, got.session, ok, c.userID, c.session, c.ok)
		}
	}
}

// Which kinds of session the server refuses: a file transfer, terminal or
// TCP tunnel session (RDP included) when the account may not use the
// feature; a desktop or camera session never, whatever is off.
func TestSessionPolicyRefusesKindsOfSessionTheAccountMayNotOpen(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	addr := udpAddr("203.0.113.73", 51000)
	userID, token := signedInController(t, database, "feat-kind")
	everything := []string{}
	for _, f := range access.ClientFeatures {
		everything = append(everything, f.Key)
	}
	for _, c := range []struct {
		connType pb.ConnType
		off      []string
		refusal  string
	}{
		{pb.ConnType_FILE_TRANSFER, []string{"file_transfer"}, "File transfer is turned off for your account on this server"},
		{pb.ConnType_TERMINAL, []string{"terminal"}, "The terminal is turned off for your account on this server"},
		{pb.ConnType_PORT_FORWARD, []string{"tunnel"}, "TCP tunnels are turned off for your account on this server"},
		{pb.ConnType_RDP, []string{"tunnel"}, "TCP tunnels are turned off for your account on this server"},
		{pb.ConnType_FILE_TRANSFER, []string{"terminal", "tunnel"}, ""},
		{pb.ConnType_DEFAULT_CONN, everything, ""},
		{pb.ConnType_VIEW_CAMERA, everything, ""},
	} {
		srv.SetControllerFeatures(featuresOf(map[int64][]string{userID: c.off}))
		if got := srv.sessionPolicy(token, addr, false, c.connType).refusal; got != c.refusal {
			t.Errorf("%v with %v off: refusal %q, want %q", c.connType, c.off, got, c.refusal)
		}
	}
	// Without an account nothing is refused.
	srv.SetControllerFeatures(featuresOf(map[int64][]string{userID: everything}))
	if got := srv.sessionPolicy("", addr, false, pb.ConnType_FILE_TRANSFER).refusal; got != "" {
		t.Errorf("without an account: %q", got)
	}
}

// expectNothingAt fails when the target gets a message within a moment.
func expectNothingAt(t *testing.T, recv *net.UDPConn) {
	t.Helper()
	if err := recv.SetReadDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 65535)
	if n, _, err := recv.ReadFromUDP(buf); err == nil {
		t.Fatalf("the target got %d bytes of a refused session", n)
	}
}

// A refused request gets the message on every path, and the device is not
// asked at all.
func TestARefusedSessionReachesNoDevice(t *testing.T) {
	const refusal = "File transfer is turned off for your account on this server"
	for _, path := range []string{"punch hole over UDP", "punch hole over TCP", "relay over UDP", "relay over TCP"} {
		t.Run(path, func(t *testing.T) {
			srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
			srv.localIP.Store("198.51.100.20")
			recv, targetAddr := attachTestUDPPair(t, srv)
			putOnlinePeer(srv, "FEATREF01", targetAddr.IP.String(), targetAddr.Port, peer.ConnUDP)
			userID, token := signedInController(t, database, "feat-ref")
			srv.SetControllerFeatures(featuresOf(map[int64][]string{userID: {"file_transfer"}}))
			initiator, initiatorAddr := openLANInitiator(t)

			var answer *pb.RendezvousMessage
			punch := &pb.PunchHoleRequest{Id: "FEATREF01", Token: token, ConnType: pb.ConnType_FILE_TRANSFER}
			relay := &pb.RequestRelay{Id: "FEATREF01", Uuid: "feat-ref", Token: token, ConnType: pb.ConnType_FILE_TRANSFER}
			switch path {
			case "punch hole over UDP":
				srv.handlePunchHoleRequest(punch, initiatorAddr)
				answer = readUDPRendezvous(t, initiator)
			case "punch hole over TCP":
				answer = srv.handlePunchHoleRequestTCPWithHint(punch, initiatorAddr, peer.ConnTCP)
			case "relay over UDP":
				srv.handleRequestRelay(relay, initiatorAddr)
				answer = readUDPRendezvous(t, initiator)
			case "relay over TCP":
				answer = srv.handleRequestRelayTCP(relay, initiatorAddr, peer.ConnTCP)
			}
			got := answer.GetPunchHoleResponse().GetOtherFailure()
			if answer.GetRelayResponse() != nil {
				got = answer.GetRelayResponse().GetRefuseReason()
			}
			if got != refusal {
				t.Fatalf("answer %v, want the refusal %q", answer, refusal)
			}
			if len(answer.GetPunchHoleResponse().GetSocketAddr()) > 0 {
				t.Fatal("a refused punch carries an address")
			}
			expectNothingAt(t, recv)
		})
	}
}

// TestASessionNamesItsAccountHoweverTheTokenIsWritten: a token in upper case
// or with a space around it signs in, and the audit entry and the session
// record name the account too.
func TestASessionNamesItsAccountHoweverTheTokenIsWritten(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	srv.localIP.Store("198.51.100.20")
	srv.SetAuditLogger(audit.NewLogger(""))
	user := &db.User{Username: "caller", PasswordHash: "hash", Role: "operator"}
	if err := database.CreateUser(user); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("ab", 32)
	if err := database.CreateClientSession(&db.ClientSession{
		TokenHash: hashOpaqueClientToken(token), UserID: user.ID,
		CreatedAt: httpx.TimeOf(time.Now()), ExpiresAt: httpx.TimeOf(time.Now().Add(time.Hour)),
	}); err != nil {
		t.Fatal(err)
	}
	putOnlinePeer(srv, "TOKENTGT1", "203.0.113.91", 52000, peer.ConnTCP)
	rr := srv.handleRequestRelayTCP(&pb.RequestRelay{Id: "TOKENTGT1", Uuid: "token-form", Token: " " + strings.ToUpper(token) + " "},
		udpAddr("198.51.100.91", 51000), peer.ConnTCP).GetRelayResponse()
	if rr == nil || rr.RefuseReason != "" {
		t.Fatalf("the relay request: %+v", rr)
	}
	if got := srv.auditLog.RecentByAction(audit.ActionConnectionAllowed, 5); len(got) != 1 || got[0].Details["username"] != "caller" {
		t.Errorf("the audit entry doesn't name the account: %+v", got)
	}
	if list, err := database.ListPeerConnectionSessions("TOKENTGT1", 5); err != nil || len(list) != 1 || list[0].Username != "caller" {
		t.Errorf("the session record doesn't name the account: %+v, %v", list, err)
	}
}
