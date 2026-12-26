package signal

import (
	"log"
	"net"
	"strings"

	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// The device learns which connection session an attempt belongs to from
// the ControlledContext of the PunchHole, RequestRelay or FetchLocalAddr
// that announces it: conn_audit_ref, the attempt's own random reference
// (db.NewConnRef), which recordConnectionSession hands back with the row
// and the handler puts into that attempt's message. Nothing is kept
// between requests, so two attempts of the same pair at once (two console
// accounts opening the web client to one device) each carry their own.

// sessionAttempt is the connection session of one attempt: its row and its
// reference; zero when none was recorded.
type sessionAttempt struct {
	id  int64
	ref string
}

// context is the ControlledContext of the attempt's messages to the
// device, nil when the attempt has no reference.
func (a sessionAttempt) context() *pb.ControlledContext {
	if a.ref == "" {
		return nil
	}
	return &pb.ControlledContext{ConnAuditRef: a.ref}
}

// attachRelay records on the attempt the relay the server admitted for it
// and its route, so the session is known to be relayed and ends with its
// relay.
func (s *Server) attachRelay(attempt int64, relayUUID string) {
	relayUUID = strings.TrimSpace(relayUUID)
	if s.db == nil || attempt <= 0 || relayUUID == "" {
		return
	}
	if err := s.db.AttachConnectionSessionRelay(attempt, relayUUID); err != nil {
		log.Printf("[signal] relay of connection session %d not recorded: %v", attempt, err)
		return
	}
	if via := RelayVia(relayUUID); via != "" {
		if err := s.db.SetConnectionSessionRelayVia(relayUUID, via); err != nil {
			log.Printf("[signal] relay via not recorded for uuid=%s: %v", relayUUIDShort(relayUUID), err)
		}
	}
}

// notePendingAttempt adds the attempt to the pending relay entry of a
// punch request, so a relay the device answers with later is recorded on
// it (attachRelay), also on another server of the cluster.
func (s *Server) notePendingAttempt(targetID string, correlationAddr *net.UDPAddr, attempt int64) {
	if attempt <= 0 || correlationAddr == nil {
		return
	}
	key := pendingRelayKey(targetID, correlationAddr)
	if v, ok := s.pendingRelayUUIDs.Load(key); ok {
		if e, ok := v.(*pendingUUID); ok && e != nil {
			e.attempt.Store(attempt)
			s.sharePending(key, e)
		}
	}
}
