package signal

import (
	"bytes"
	"log"
	"net"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// resolveRegistrationPeerID maps a registration ID to the effective peer ID.
//
// When id was renamed via the panel/API, the same physical device may still
// heartbeat under the old ID until the RustDesk client adopts the new one.
// Redirect matching devices to the successor row instead of recreating the
// old ID (which desynchronizes the panel and Go backend).
//
// Returns ("", false) when registration must be rejected (impostor on old ID).
func (s *Server) resolveRegistrationPeerID(id, clientHost string, uuid, pk []byte) (string, bool) {
	renamed, err := s.db.IsRenamedPeerID(id)
	if err != nil {
		log.Printf("[signal] IsRenamedPeerID(%s): %v", id, err)
		return "", false
	}
	if !renamed {
		return id, true
	}

	newID, err := s.db.GetLatestRenameTarget(id)
	if err != nil {
		log.Printf("[signal] GetLatestRenameTarget(%s): %v", id, err)
		return "", false
	}
	if newID == "" {
		return "", false
	}

	successor, err := s.db.GetPeer(newID)
	if err != nil {
		log.Printf("[signal] GetPeer(%s) for rename successor: %v", newID, err)
		return "", false
	}
	if successor == nil {
		// Successor removed — old ID is free to reuse.
		return id, true
	}

	// Another key than the successor's is another device. NeoDesk Desktop
	// and the Companion on one computer send the same uuid: once the
	// Companion moved its device off the ID they shared (a client ID
	// change, neo-stk/neodesk#616), Desktop takes that ID as a device of
	// its own. An ID the panel renamed stays closed to other keys.
	if len(pk) > 0 && len(successor.PK) > 0 && !bytes.Equal(successor.PK, pk) {
		if s.movedByTheDevice(id) {
			return id, true
		}
		log.Printf("[signal] Rejected registration for renamed peer ID: %s (successor %s, another key)", id, newID)
		return "", false
	}

	if renamedPeerIdentityMatches(successor, clientHost, uuid, pk) {
		if newID != id {
			log.Printf("[signal] Redirect registration %s -> %s (console rename)", id, newID)
		}
		return newID, true
	}

	log.Printf("[signal] Rejected registration for renamed peer ID: %s (successor %s)", id, newID)
	return "", false
}

// movedByTheDevice reports whether the device itself moved off id, with a
// client ID change, rather than the panel renaming it.
func (s *Server) movedByTheDevice(id string) bool {
	history, err := s.db.GetIDChangeHistory(id)
	if err != nil {
		log.Printf("[signal] GetIDChangeHistory(%s): %v", id, err)
		return false
	}
	for _, change := range history {
		if change.OldID == id {
			return change.Reason == "client"
		}
	}
	return false
}

// rejectRenamedPeerRegistration is kept for call sites that only need a boolean.
func (s *Server) rejectRenamedPeerRegistration(id, clientHost string, uuid, pk []byte) bool {
	_, ok := s.resolveRegistrationPeerID(id, clientHost, uuid, pk)
	return !ok
}

func renamedPeerIdentityMatches(successor *db.Peer, clientHost string, uuid, pk []byte) bool {
	if len(pk) > 0 && len(successor.PK) > 0 && bytes.Equal(successor.PK, pk) {
		return true
	}
	if len(uuid) > 0 && successor.UUID != "" && peerUUIDEqual(peerUUIDFromDB(successor.UUID), uuid) {
		return true
	}
	if len(pk) == 0 && len(uuid) == 0 && clientHost != "" && peerIPMatches(clientHost, successor.IP) {
		return true
	}
	return false
}

func peerIPMatches(clientHost, storedIP string) bool {
	if clientHost == "" || storedIP == "" {
		return false
	}
	storedHost := storedIP
	if h, _, err := net.SplitHostPort(storedIP); err == nil && h != "" {
		storedHost = h
	}
	return clientHost == storedHost || strings.HasPrefix(storedIP, clientHost+":")
}
