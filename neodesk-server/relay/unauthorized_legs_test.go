package relay

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/coder/websocket"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"google.golang.org/protobuf/proto"
)

// TestTwoLegsWithoutATicketNeverPair: two connections that name the same
// session are joined only when the signal server authorized it. Without
// that the relay closes both, whichever way they come in.
func TestTwoLegsWithoutATicketNeverPair(t *testing.T) {
	for name, open := range map[string]func(t *testing.T, srv *Server, addr, uuid string) net.Conn{
		"TCP": func(t *testing.T, _ *Server, addr, uuid string) net.Conn {
			return relayLeg(t, addr, uuid, "", "")
		},
		"WebSocket": func(t *testing.T, srv *Server, _, uuid string) net.Conn {
			url := fmt.Sprintf("ws://127.0.0.1:%d/", srv.cfg.WSRelayPort())
			ws, _, err := websocket.Dial(t.Context(), url, nil)
			// The relay opens this port in the background
			for deadline := time.Now().Add(10 * time.Second); err != nil && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				ws, _, err = websocket.Dial(t.Context(), url, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ws.CloseNow() })
			data, err := proto.Marshal(&pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{
				RequestRelay: &pb.RequestRelay{Uuid: uuid},
			}})
			if err != nil {
				t.Fatal(err)
			}
			if err := ws.Write(t.Context(), websocket.MessageBinary, data); err != nil {
				t.Fatal(err)
			}
			return websocket.NetConn(t.Context(), ws, websocket.MessageBinary)
		},
		"forwarded by another node": func(t *testing.T, srv *Server, _, uuid string) net.Conn {
			client, server := net.Pipe()
			t.Cleanup(func() { client.Close() })
			go srv.serveForwardedLeg("node-b", map[string]string{"uuid": uuid, "remote": "198.51.100.7:40000"}, server)
			return client
		},
	} {
		srv, _, _, addr := keyCheckRelay(t, false)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			legs := []net.Conn{open(t, srv, addr, "nobody-authorized-uuid"), open(t, srv, addr, "nobody-authorized-uuid")}
			for i, leg := range legs {
				// The relay waits RelayAuthWait for the ticket first
				_ = leg.SetReadDeadline(time.Now().Add(10 * time.Second))
				if _, err := leg.Read(make([]byte, 1)); err == nil || isTimeout(err) {
					t.Errorf("leg %d is still open: %v", i+1, err)
				}
			}
			if n := srv.TotalRelayed.Load(); n != 0 {
				t.Errorf("%d sessions without a ticket", n)
			}
		})
	}
}
