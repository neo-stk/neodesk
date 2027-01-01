package signal

import (
	"bytes"
	"net"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/metrics"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

func metricLines(t *testing.T, mc *metrics.Collector, prefix string) string {
	t.Helper()
	var out bytes.Buffer
	if err := mc.WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(l, prefix) {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

// Punch-hole and relay requests are counted by type and transport, timed,
// and refusals are counted by reason, over UDP and TCP.
func TestRendezvousMetrics(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	mc := metrics.New(metrics.Settings{Rendezvous: true})
	srv.SetMetrics(mc.Rendezvous())
	recv, initAddr := attachTestUDPPair(t, srv)
	putOnlinePeer(srv, "METRICI01", initAddr.IP.String(), initAddr.Port, peer.ConnUDP)
	putOnlinePeer(srv, "METRICT01", "203.0.113.71", 52000, peer.ConnUDP)

	// UDP relay to an online target: answered, no failure
	srv.handleUDPMessage(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{
		RequestRelay: &pb.RequestRelay{Id: "METRICT01", Uuid: "metric-uuid-1"}}}, initAddr)
	if rr := readUDPRendezvous(t, recv).GetRelayResponse(); rr == nil || rr.RefuseReason != "" {
		t.Fatalf("relay to an online target: %+v", rr)
	}
	// UDP relay to a target nobody knows: refused as offline
	srv.handleUDPMessage(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{
		RequestRelay: &pb.RequestRelay{Id: "METRICX99", Uuid: "metric-uuid-2"}}}, initAddr)
	_ = readUDPRendezvous(t, recv)
	// TCP punch to a target nobody knows: refused
	resp := srv.dispatchFrom(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_PunchHoleRequest{
		PunchHoleRequest: &pb.PunchHoleRequest{Id: "METRICX98"}}}, &net.TCPAddr{IP: initAddr.IP, Port: initAddr.Port}, nil)
	if resp.GetPunchHoleResponse() == nil {
		t.Fatalf("TCP punch to an unknown target answered %v", resp)
	}

	got := metricLines(t, mc, "neodesk_rendezvous_")
	for _, want := range []string{
		`neodesk_rendezvous_requests_total{transport="udp",type="relay"} 2`,
		`neodesk_rendezvous_requests_total{transport="tcp",type="punch_hole"} 1`,
		`neodesk_rendezvous_failures_total{reason="offline",type="relay"} 1`,
		`neodesk_rendezvous_failures_total{reason="offline",type="punch_hole"} 1`,
		`neodesk_rendezvous_request_duration_seconds_count{type="relay"} 2`,
		`neodesk_rendezvous_request_duration_seconds_count{type="punch_hole"} 1`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("metrics lack %s:\n%s", want, got)
		}
	}
}

// What counts as a refusal: an answer with an address or a relay grant
// does not, an empty answer or one with a reason does.
func TestRendezvousFailureClassification(t *testing.T) {
	cases := []struct {
		msg    *pb.RendezvousMessage
		failed bool
		reason string
	}{
		{&pb.RendezvousMessage{Union: &pb.RendezvousMessage_PunchHoleResponse{PunchHoleResponse: &pb.PunchHoleResponse{SocketAddr: []byte{1}}}}, false, ""},
		{&pb.RendezvousMessage{Union: &pb.RendezvousMessage_PunchHoleResponse{PunchHoleResponse: &pb.PunchHoleResponse{Failure: pb.PunchHoleResponse_OFFLINE, RelayServer: "r"}}}, true, "offline"},
		{&pb.RendezvousMessage{Union: &pb.RendezvousMessage_PunchHoleResponse{PunchHoleResponse: &pb.PunchHoleResponse{}}}, true, "id_not_exist"},
		{&pb.RendezvousMessage{Union: &pb.RendezvousMessage_PunchHoleResponse{PunchHoleResponse: &pb.PunchHoleResponse{OtherFailure: "no"}}}, true, "refused"},
		{&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{RelayResponse: &pb.RelayResponse{Uuid: "u", RelayServer: "r"}}}, false, ""},
		{relayRefusedResponse(refuseBillingBlocked, ""), true, "billing"},
		{relayRefusedResponse("some new text", ""), true, "refused"},
	}
	for i, c := range cases {
		_, reason, failed := rendezvousFailure(c.msg)
		if failed != c.failed || reason != c.reason {
			t.Errorf("case %d: failed=%v reason=%q, want %v %q", i, failed, reason, c.failed, c.reason)
		}
	}
}
