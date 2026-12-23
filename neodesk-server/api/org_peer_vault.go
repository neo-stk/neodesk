package api

import (
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

const maxOrgPeerPasswordLen = 128

// GET /api/org/{id}/peer-credentials — list password_set flags only (no secrets).
func (s *Server) handleListOrgPeerCredentials(w http.ResponseWriter, r *http.Request) {
	orgID := r.PathValue("id")
	flags, err := s.db.ListOrgPeerCredentialFlags(orgID)
	if err != nil {
		log.Printf("[org] ListOrgPeerCredentialFlags error: %v", err)
		http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
		return
	}
	if flags == nil {
		flags = []*db.OrgPeerCredential{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"credentials": flags})
}

// PUT /api/org/{id}/peer-credentials/{peerId} — set encrypted preset password.
func (s *Server) handleSetOrgPeerCredential(w http.ResponseWriter, r *http.Request) {
	orgID := r.PathValue("id")
	peerID := strings.TrimSpace(r.PathValue("peerId"))
	username := actorFromCtx(r)

	if !peerIDRegexp.MatchString(peerID) {
		http.Error(w, `{"error":"invalid peer id"}`, http.StatusBadRequest)
		return
	}
	if !s.orgPasswordsAvailable() {
		http.Error(w, `{"error":"peer credential vault not configured"}`, http.StatusServiceUnavailable)
		return
	}

	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":"invalid JSON"}`, http.StatusBadRequest)
		return
	}
	password := strings.TrimSpace(body.Password)
	if password == "" {
		http.Error(w, `{"error":"password required"}`, http.StatusBadRequest)
		return
	}
	if len(password) > maxOrgPeerPasswordLen {
		http.Error(w, `{"error":"password too long"}`, http.StatusBadRequest)
		return
	}

	nonce, ciphertext, keyID, err := s.sealOrgPassword(orgID, peerID, password)
	if err != nil {
		log.Printf("[org] peer vault seal error: %v", err)
		http.Error(w, `{"error":"failed to encrypt password"}`, http.StatusInternalServerError)
		return
	}
	row := &db.OrgPeerCredential{
		OrgID:      orgID,
		PeerID:     peerID,
		Ciphertext: ciphertext,
		Nonce:      nonce,
		KeyID:      keyID,
		UpdatedBy:  username,
	}
	if err := s.db.SaveOrgPeerCredential(row); err != nil {
		log.Printf("[org] SaveOrgPeerCredential error: %v", err)
		http.Error(w, `{"error":"failed to save credential"}`, http.StatusInternalServerError)
		return
	}
	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionOrgPeerCredentialSet, s.eventActor(r), peerID, map[string]string{
			"org_id": orgID,
			"actor":  username,
			"key_id": keyID,
			"action": "set",
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "password_set": true})
}

// DELETE /api/org/{id}/peer-credentials/{peerId}
func (s *Server) handleClearOrgPeerCredential(w http.ResponseWriter, r *http.Request) {
	orgID := r.PathValue("id")
	peerID := strings.TrimSpace(r.PathValue("peerId"))
	username := actorFromCtx(r)
	if !peerIDRegexp.MatchString(peerID) {
		http.Error(w, `{"error":"invalid peer id"}`, http.StatusBadRequest)
		return
	}
	if err := s.db.DeleteOrgPeerCredential(orgID, peerID); err != nil {
		log.Printf("[org] DeleteOrgPeerCredential error: %v", err)
		http.Error(w, `{"error":"failed to clear credential"}`, http.StatusInternalServerError)
		return
	}
	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionOrgPeerCredentialClear, s.eventActor(r), peerID, map[string]string{
			"org_id": orgID,
			"actor":  username,
			"action": "clear",
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// GET /api/peers/{id}/connect-password: whether an organization of the device
// stored a connect password, and which organization; never the password.
// The browser viewer signs in with the server's answer to the device's
// question (connect_password_answer.go), and RustDesk desktop clients get
// the password with the shared address book (org_peer_vault_ab.go).
func (s *Server) handleGetPeerConnectPassword(w http.ResponseWriter, r *http.Request) {
	peerID := strings.TrimSpace(r.PathValue("id"))
	role := getRoleFromCtx(r)
	if !peerIDRegexp.MatchString(peerID) {
		http.Error(w, `{"error":"invalid peer id"}`, http.StatusBadRequest)
		return
	}
	if !s.orgPasswordsAvailable() && s.peerVault == nil {
		http.Error(w, `{"error":"peer credential vault not configured"}`, http.StatusServiceUnavailable)
		return
	}

	orgIDs, err := s.db.DeviceOrgIDs(peerID)
	if err != nil {
		writeInternalError(w, err, "DeviceOrgIDs")
		return
	}
	if len(orgIDs) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"password_set": false})
		return
	}

	// Membership: the caller must belong to one of the device's
	// organizations, unless its role sees every organization and every
	// device, and learns only of its own organizations' passwords.
	if !auth.IsServerLevel(role) {
		own := s.resolveUserOrgIDsForAB(r)
		orgIDs = slices.DeleteFunc(orgIDs, func(id string) bool { return !slices.Contains(own, id) })
		if len(orgIDs) == 0 {
			http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
			return
		}
	}

	orgID := ""
	for _, id := range orgIDs {
		row, err := s.db.GetOrgPeerCredential(id, peerID)
		if err != nil {
			log.Printf("[org] GetOrgPeerCredential error: %v", err)
			http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
			return
		}
		if row != nil && row.Ciphertext != "" {
			orgID = id
			break
		}
	}
	if orgID == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"password_set": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"password_set": true,
		"org_id":       orgID,
	})
}
