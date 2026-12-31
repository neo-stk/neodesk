package signal

import (
	"bytes"
	"fmt"
	"log"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	cryptopkg "github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// captureSignalLog collects what the standard logger writes while f runs.
func captureSignalLog(t *testing.T, f func()) string {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	f()
	log.SetOutput(prev)
	return buf.String()
}

// TestLogLinesLeaveOutSessionSecrets: a relay uuid pairs the two legs of a
// session at the relay and a device's uuid binds its id, so the log names
// both by their start only; a proxied API request is logged without its
// query, which can carry the code of a sign-in in progress.
func TestLogLinesLeaveOutSessionSecrets(t *testing.T) {
	const (
		tcpUUID      = "11111111-aaaa-4bbb-8ccc-tcp-request-relay"
		udpUUID      = "22222222-aaaa-4bbb-8ccc-udp-request-relay"
		answerUUID   = "33333333-aaaa-4bbb-8ccc-relay-response-msg"
		orphanUUID   = "44444444-aaaa-4bbb-8ccc-unresolved-answer"
		forwardUUID  = "55555555-aaaa-4bbb-8ccc-forwarded-answer"
		ticketUUID   = "66666666-aaaa-4bbb-8ccc-tcp-request-ticket"
		oidcCode     = "oidc-poll-code-7c1e9d"
		storedDevice = "test-uuid-LOGUUID1"
	)
	secrets := []string{tcpUUID, udpUUID, answerUUID, orphanUUID, forwardUUID, ticketUUID, oidcCode,
		fmt.Sprintf("%x", storedDevice), fmt.Sprintf("%x", "other-device-uuid")}

	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	from := udpAddr("198.51.100.40", 40000)
	out := captureSignalLog(t, func() {
		srv.logAndCheckKeepAlive(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{
			RequestRelay: &pb.RequestRelay{Id: "LOGTGT1", Uuid: tcpUUID}}}, from.String(), false)
		srv.logAndCheckKeepAlive(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{
			RelayResponse: &pb.RelayResponse{Uuid: answerUUID}}}, from.String(), false)
		srv.logAndCheckKeepAlive(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_HttpProxyRequest{
			HttpProxyRequest: &pb.HttpProxyRequest{Method: "GET", Path: "/api/oidc/auth-query?code=" + oidcCode + "&id=1"}}}, from.String(), false)

		srv.handleRequestRelay(&pb.RequestRelay{Id: "LOGTGT1", Uuid: udpUUID}, from)
		srv.handleRequestRelayTCP(&pb.RequestRelay{Id: "LOGTGT1", Uuid: ticketUUID}, from, peer.ConnTCP)
		srv.storePendingUUID("", udpAddr("203.0.113.9", 41000), orphanUUID, "")
		srv.handleRelayResponseForward(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{
			RelayResponse: &pb.RelayResponse{SocketAddr: cryptopkg.EncodeAddr(udpAddr("203.0.113.9", 41000)), Uuid: orphanUUID}}}, from)

		dev := udpAddr("198.51.100.41", 40001)
		srv.processRegisterPk(newRegisterPk("LOGUUID1"), dev.String())
		other := newRegisterPk("LOGUUID1")
		other.Uuid = []byte("other-device-uuid")
		if got := registerPkResult(srv.processRegisterPk(other, dev.String())); got != pb.RegisterPkResponse_UUID_MISMATCH {
			t.Errorf("RegisterPk with another uuid = %v, want UUID_MISMATCH", got)
		}

		f := newSiteFixture(t, nil)
		f.srv.storePendingUUID("SITETGT1", f.iniA, forwardUUID, "SITEINI1")
		f.srv.handleRelayResponseForward(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{
			RelayResponse: &pb.RelayResponse{
				SocketAddr: cryptopkg.EncodeAddr(f.iniA), Uuid: forwardUUID,
				RelayServer: nodeTargetAddr, Union: &pb.RelayResponse_Id{Id: "SITETGT1"},
			},
		}}, f.tgtA)
		readUDPRendezvous(t, f.ini)
	})

	for _, want := range []string{"RequestRelay (target=\"LOGTGT1\"", "UUID mismatch for LOGUUID1", "path=\"/api/oidc/auth-query?…\"",
		"unresolved pair", "RelayResponse forwarded", tcpUUID[:8], forwardUUID[:8]} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q, so the test does not reach the line it checks:\n%s", want, out)
		}
	}
	for _, secret := range secrets {
		if strings.Contains(out, secret) {
			t.Errorf("the log holds %q:\n%s", secret, out)
		}
	}
}
