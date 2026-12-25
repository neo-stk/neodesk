package signal

import (
	"log"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// A device that can't use UDP keeps the TCP connection it registered on, for
// what the server sends it. The app takes the connection for dead when nothing
// came for one and a half times the heartbeat the server names, so the server
// sends an empty frame every few seconds, as on WebSocket (wsSignalKeepAlive).
// The app answers with an empty frame, on an encrypted connection too.
//
// Only a connection with an accepted RegisterPk gets it, and the first one
// after an interval: whoever asks something on a connection of its own takes
// the next frame for the answer.

// tcpAlive is the state of a tcpPunchConn that gets signs of life. The zero
// value is one that doesn't.
type tcpAlive struct {
	done chan struct{} // nil before the device registered; the read loop's own
	seen atomic.Int64  // when the app last answered, in Unix nanoseconds
}

// keepAliveAfter starts the signs of life when resp accepts the registration
// in msg. For the read loop, once resp is written.
func (s *Server) keepAliveAfter(pc *tcpPunchConn, msg, resp *pb.RendezvousMessage) {
	if pc.alive.done != nil || msg.GetRegisterPk() == nil || !registerPkAccepted(msg.GetRegisterPk(), resp) {
		return
	}
	interval := wsSignalKeepAliveInterval()
	if interval <= 0 {
		return
	}
	done := make(chan struct{})
	pc.alive.done = done
	pc.alive.seen.Store(time.Now().UnixNano())
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-s.ctx.Done():
				pc.conn.Close()
				return
			case <-ticker.C:
				if s.draining.Load() {
					// The device registers with another pod
					pc.conn.Close()
					return
				}
				if err := pc.writeKeepAlive(); err != nil {
					if !isNormalClose(err) {
						log.Printf("[signal] TCP keepalive write to %s: %v", pc.conn.RemoteAddr(), err)
					}
					return
				}
			}
		}
	}()
}

// stopKeepAlive ends the signs of life with the read loop.
func (pc *tcpPunchConn) stopKeepAlive() {
	if pc.alive.done != nil {
		close(pc.alive.done)
	}
}

// answeredKeepAlive notes that the app on pc is there, and keeps its device
// online. False when the connection should end: it gets no signs of life, or
// the server no longer knows the device under this ID (deleted, banned,
// renamed), which then has to register anew.
func (s *Server) answeredKeepAlive(pc *tcpPunchConn) bool {
	if pc.alive.done == nil {
		return false
	}
	pc.alive.seen.Store(time.Now().UnixNano())
	return s.peers.TouchHeartbeat(pc.peerID)
}

// writeKeepAlive sends an empty frame. It isn't encrypted and doesn't count
// for the nonce, on either side.
func (pc *tcpPunchConn) writeKeepAlive() error {
	pc.writeMu.Lock()
	defer pc.writeMu.Unlock()
	return codec.WriteRawBytes(pc.conn, nil)
}

// lastSeen is when the connection was made or its app last answered.
func (pc *tcpPunchConn) lastSeen() time.Time {
	if seen := pc.alive.seen.Load(); seen != 0 {
		return time.Unix(0, seen)
	}
	return pc.createdAt
}
