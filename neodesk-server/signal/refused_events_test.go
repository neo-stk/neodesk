package signal

import (
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// TestRefusedSessionsReachTheBus: a session the server refuses, because
// the initiator isn't known or the relay isn't granted, goes to the bus
// with the controller's address and the reason, once per address and
// reason in a window.
func TestRefusedSessionsReachTheBus(t *testing.T) {
	srv, database := newTestSignalServer(t, config.EnrollmentModeOpen)
	got := collectEvents(t, srv, events.EventSessionRefused)
	addDeviceContract(t, database, "BILLTGT01")
	srv.SetBillingService(refusingBilling(database))
	putOnlinePeer(srv, "BILLTGT01", "198.51.100.61", 52000, peer.ConnUDP)
	putOnlinePeer(srv, "BILLINI01", "203.0.113.61", 41000, peer.ConnTCP)
	for i := 0; i < 2; i++ {
		resp := srv.handleRequestRelayTCP(&pb.RequestRelay{Id: "BILLTGT01", Uuid: "refused-relay"}, udpAddr("203.0.113.61", 41000), peer.ConnTCP)
		if rr := resp.GetRelayResponse(); rr == nil || rr.RefuseReason != "Billing suspended" {
			t.Fatalf("relay request %d: %+v", i, resp)
		}
	}
	// an address no device registered from
	srv.handlePunchHoleRequestTCPWithHint(&pb.PunchHoleRequest{Id: "BILLTGT01"}, udpAddr("192.0.2.44", 40000), peer.ConnTCP)

	list := got()
	if len(list) != 2 {
		t.Fatalf("refusals on the bus: %v, want one for the billing (twice) and one for the stranger", list)
	}
	want := map[string]string{"target_id": "BILLTGT01", "initiator_id": "BILLINI01", "ip": "203.0.113.61",
		"reason": "billing_suspended", "feature": "", "suppressed": "0"}
	for k, v := range want {
		if list[0][k] != v {
			t.Errorf("billing refusal: %s is %q, want %q (%v)", k, list[0][k], v, list[0])
		}
	}
	if len(list[0]) != len(want) {
		t.Errorf("billing refusal: %v", list[0])
	}
	stranger := list[1]
	if stranger["ip"] != "192.0.2.44" || stranger["target_id"] != "BILLTGT01" || stranger["initiator_id"] != "" ||
		stranger["reason"] == "" || stranger["suppressed"] != "0" {
		t.Errorf("refusal of the stranger: %v", stranger)
	}
}

// TestRefusalsOfTheWebClientNameTheBrowser: a refusal of the console's web
// client names the browser's address from the proof, never the console's
// socket, and no controller ID; two browsers behind the same console count
// apart.
func TestRefusalsOfTheWebClientNameTheBrowser(t *testing.T) {
	srv, _ := newTestSignalServer(t, config.EnrollmentModeOpen)
	got := collectEvents(t, srv, events.EventSessionRefused)
	first, second := udpAddr("127.0.0.1", 51861), udpAddr("127.0.0.1", 51862)
	srv.panelConns.Store(normalizeAddrKey(first.String()), &panelConn{userID: 7, clientIP: "198.51.100.8"})
	srv.panelConns.Store(normalizeAddrKey(second.String()), &panelConn{userID: 8, clientIP: "198.51.100.9"})

	srv.noteRouteRefusal(first, panelWebRemoteInitiatorID, "WEBTGT01", refuseBillingSuspended)
	srv.noteRouteRefusal(second, panelWebRemoteInitiatorID, "WEBTGT01", refuseBillingSuspended)
	srv.logUnauthorizedInitiator(first, panelWebRemoteInitiatorID, "WEBTGT02", "initiator_login_required")

	list := got()
	if len(list) != 3 {
		t.Fatalf("refusals on the bus: %v, want one per browser and one more", list)
	}
	for i, ip := range []string{"198.51.100.8", "198.51.100.9", "198.51.100.8"} {
		if list[i]["ip"] != ip || list[i]["initiator_id"] != "" {
			t.Errorf("refusal %d: %v, want the browser's address %s and no controller ID", i, list[i], ip)
		}
	}
}
