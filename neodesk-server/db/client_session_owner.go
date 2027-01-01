package db

import (
	"log"
	"strings"
)

// BindPeerOwner sets peers.user for the peer identified by clientID or clientUUID.
// No-op when the peer row does not exist yet (caller may retry after registration).
func BindPeerOwner(database Database, clientID, clientUUID, username string) {
	if database == nil {
		return
	}
	username = strings.TrimSpace(username)
	clientID = strings.TrimSpace(clientID)
	clientUUID = strings.TrimSpace(clientUUID)
	if username == "" || (clientID == "" && clientUUID == "") {
		return
	}

	peer, err := resolvePeerForClient(database, clientID, clientUUID)
	if err != nil || peer == nil {
		return
	}
	if peer.User == username {
		return
	}
	if err := database.UpdatePeerFields(peer.ID, map[string]string{"user": username}); err != nil {
		log.Printf("[db] bind peer owner %s → %s: %v", peer.ID, username, err)
	}
}

// ApplyActiveSessionOwner sets peers.user from the newest active client_session
// for this device. Used when the peer appears after login (register / heartbeat).
// Does not clear peers.user when no session is active (keeps last known owner for audit).
func ApplyActiveSessionOwner(database Database, peerID, peerUUID string) {
	if database == nil {
		return
	}
	peerID = strings.TrimSpace(peerID)
	peerUUID = strings.TrimSpace(peerUUID)
	if peerID == "" && peerUUID == "" {
		return
	}

	sess, err := database.GetActiveClientSessionByClient(peerID, "")
	if err != nil {
		return
	}
	if sess != nil && sess.ClientUUID != "" && peerUUID != "" && !SameUUID(peerUUID, sess.ClientUUID) {
		// The sign-in was made on another computer
		sess = nil
	}
	if sess == nil && peerUUID != "" {
		// A sign-in found by the computer's uuid alone belongs to this
		// device only when it names no other ID: NeoDesk Desktop and the
		// Companion on one computer share the uuid (neo-stk/neodesk#616)
		sess, err = database.GetActiveClientSessionByClient("", peerUUID)
		if err != nil || (sess != nil && peerID != "" && strings.TrimSpace(sess.ClientID) != "" && strings.TrimSpace(sess.ClientID) != peerID) {
			return
		}
	}
	if sess == nil {
		return
	}
	user, err := database.GetUserByID(sess.UserID)
	if err != nil || user == nil || strings.TrimSpace(user.Username) == "" {
		return
	}
	BindPeerOwner(database, peerID, peerUUID, user.Username)
}

// resolvePeerForClient finds the device of a sign-in: by its ID, or by the
// computer's uuid when the sign-in names no ID. A sign-in of an ID the
// server doesn't know yet finds none; another app on the same computer has
// the uuid too (neo-stk/neodesk#616).
func resolvePeerForClient(database Database, clientID, clientUUID string) (*Peer, error) {
	if clientID != "" {
		return database.GetPeer(clientID)
	}
	if clientUUID != "" {
		return database.GetPeerByUUID(clientUUID)
	}
	return nil, nil
}

// SignInsEndedKey is the server_config key of the time (Unix seconds) at
// which a restore of a backup ended every sign-in. The API refuses an
// organization's sign-in token issued before it; an account's token ends
// by the account's credentials_changed_at.
const SignInsEndedKey = "sign_ins_ended_at"
