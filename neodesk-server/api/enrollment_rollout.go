package api

// Rollout tokens (A278): an enrollment token for many computers, made for
// a rollout of the Companion's MSI to a whole fleet. It admits computers
// until it expires, max_uses computers joined or an admin revoked it.
// Each computer that joins gets its own device token, as with a token of
// one computer; the rollout token itself is never bound to a device and
// never counts as a device's credential (hasEnrollmentCredential, the
// console's device sockets). Revoking it stops new joins and leaves the
// computers that joined alone.

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The error codes of a registration a rollout token no longer admits.
const (
	rolloutTokenExpired = "rollout_token_expired"
	rolloutTokenRevoked = "rollout_token_revoked"
	rolloutTokenUsedUp  = "rollout_token_used_up"
)

// enrollmentIDTaken is the error code of a token registration under the id
// of another computer that waits in Join requests (anotherComputerWaits):
// deploy's ID_TAKEN in the style of the registration's codes.
const enrollmentIDTaken = "id_taken"

// enrollmentUncheckedCode is the error code of a registration while the
// database fails: the device or its token may be good, so the computer asks
// again.
const enrollmentUncheckedCode = "database_busy"

// enrollmentFormerWaits is the internal code for a registration under an ID
// another device gave up: the caller puts the device in the approval queue and
// answers it "waiting", like any other new device. The token, code or admission
// is not used up.
const enrollmentFormerWaits = "former_waits"

// rolloutRefusalMessages are the messages of those refusals. The NeoDesk
// app shows the message of a refused registration in its status line.
var rolloutRefusalMessages = map[string]string{
	rolloutTokenExpired: "The rollout token has expired",
	rolloutTokenRevoked: "The rollout token was revoked",
	rolloutTokenUsedUp:  "All the computers the rollout token allows have joined",
	enrollmentIDTaken:   "Another computer is already waiting to join with this computer's ID. Ask your IT team to look at Devices, Waiting to join.",
}

// rolloutRefusal is why the rollout token with this hash admits no more
// computers: rolloutTokenRevoked, rolloutTokenExpired or
// rolloutTokenUsedUp. It is "" for an unknown token, a token of one
// computer, or a rollout token that still admits computers.
func (s *Server) rolloutRefusal(tokenHash string) string {
	tok, err := s.db.GetDeviceTokenByHash(tokenHash)
	if err != nil || !tok.IsRollout() {
		return ""
	}
	switch {
	case tok.Status == db.TokenStatusRevoked:
		return rolloutTokenRevoked
	case tok.Status == db.TokenStatusExpired || tok.ExpiresAt != nil && !time.Now().Before(tok.ExpiresAt.Time):
		return rolloutTokenExpired
	case tok.UseCount >= tok.MaxUses:
		return rolloutTokenUsedUp
	}
	return ""
}

// admitByRolloutToken admits a new computer with a rollout token: it takes
// one of the token's places atomically (db.ClaimRolloutJoin, so two
// registrations at once never pass the limit), creates the peer, puts it
// into the token's folder and organization and issues the computer's own
// device token. A join that fails after the claim gives the place back.
// The result is that of admitByEnrollmentToken.
func (s *Server) admitByRolloutToken(req *EnrollmentRequest, tok *db.DeviceToken, clientIP, mode string) (bool, string, string) {
	// An ID another device had waits before a rollout place is taken, so a
	// rejected request doesn't spend a place on an ID nobody may use.
	if former, ferr := s.db.GetFormerPeerID(req.DeviceID); ferr != nil {
		return false, "", enrollmentUncheckedCode
	} else if former != nil {
		return false, "", enrollmentFormerWaits
	}
	if waits, err := s.anotherComputerWaits(req, tokenName(tok)); err != nil {
		return false, "", enrollmentUncheckedCode
	} else if waits {
		return false, "", enrollmentIDTaken
	}
	place, err := s.enrollmentPlaceOf(tok, req)
	if err != nil {
		log.Printf("[API] Folder %q and tags %q for %s: %v", req.Group, req.Tags, req.DeviceID, err)
		return false, "", enrollmentUncheckedCode
	}
	req.Tags = place.tags
	claimed, err := s.db.ClaimRolloutJoin(tok.ID)
	if err != nil {
		log.Printf("[API] Rollout token %d for %s: %v", tok.ID, req.DeviceID, err)
		return false, "", enrollmentUncheckedCode
	}
	if !claimed {
		refusal := s.rolloutRefusal(tok.TokenHash)
		if refusal == "" {
			refusal = rolloutTokenUsedUp
		}
		return false, "", refusal
	}
	if err := s.createPeerFromEnrollment(req, clientIP, true, false); err != nil {
		if rerr := s.db.ReleaseRolloutJoin(tok.ID); rerr != nil {
			log.Printf("[API] Give back the place of rollout token %d: %v", tok.ID, rerr)
		}
		if errors.Is(err, db.ErrPeerIDFormer) {
			// The ID is one another device had: it waits for approval and the
			// rollout place is given back, so the token is not used up.
			return false, "", enrollmentFormerWaits
		}
		log.Printf("[API] Failed to enroll %s by rollout token %d: %v", req.DeviceID, tok.ID, err)
		return false, "", notCreatedCode(err)
	}
	s.placeEnrolledDevice(tok, req.DeviceID, place.folder)
	s.closeAdmittedRequest(req, clientIP, "token:"+tok.Name)
	deviceToken, err := s.issueEnrollmentDeviceToken(req.DeviceID)
	if err != nil {
		// The computer is enrolled; it can get its token later with its key
		// proof. The rollout token is never handed out as its credential.
		log.Printf("[API] Failed to issue device token after rollout enroll for %s: %v", req.DeviceID, err)
		deviceToken = ""
	}
	if s.auditLog != nil {
		s.auditLog.Log("device_enrolled", clientIP, req.DeviceID, place.note(map[string]string{
			"mode": mode, "method": "rollout_token", "token_id": strconv.FormatInt(tok.ID, 10), "hostname": req.Hostname,
		}))
	}
	return true, deviceToken, ""
}

// refuseEnrollmentToken answers a registration its token does not admit:
// 409 when another computer waits under its id (enrollmentIDTaken), as
// deploy answers, else 403 for a rollout token that admits no more
// computers; in the shape of a refused enrollment token with the refusal's
// own error code. A token that couldn't be checked is no refusal: 503.
func (s *Server) refuseEnrollmentToken(w http.ResponseWriter, req *EnrollmentRequest, refusal, clientIP, mode string) {
	if refusal == enrollmentUncheckedCode {
		enrollmentUnchecked(w, req.DeviceID, errors.New("its token could not be read or bound, or the device not be stored"))
		return
	}
	status := http.StatusForbidden
	if refusal == enrollmentIDTaken {
		status = http.StatusConflict
	}
	resp := EnrollmentResponse{
		Status:     "rejected",
		DeviceID:   req.DeviceID,
		Error:      refusal,
		Message:    rolloutRefusalMessages[refusal],
		ServerTime: time.Now().UnixMilli(),
	}
	writeJSON(w, status, resp)
	if s.auditLog != nil {
		s.auditLog.Log(audit.ActionPeerRegistrationRejected, clientIP, req.DeviceID, map[string]string{
			"reason": refusal,
			"stage":  "register",
			"mode":   mode,
		})
	}
}

// tokenName names a token for the log.
func tokenName(tok *db.DeviceToken) string { return "token " + strconv.FormatInt(tok.ID, 10) }

// anotherComputerWaits reports whether another computer waits in Join
// requests under req's id (A280): its request names a uuid or a key that
// is not the registration's (requestQueuedFor). What admits the
// registration, a token or a quick support admission (by), then admits
// nothing: the id stays with the computer that waits, and its request stays
// for the admin. The computer whose own request waits gets in, and so does
// one whose request names no uuid or key.
func (s *Server) anotherComputerWaits(req *EnrollmentRequest, by string) (bool, error) {
	_, whose, err := s.waitingRequest(req)
	if err != nil {
		log.Printf("[API] Registration of %s with %s could not be checked: %v", req.DeviceID, by, err)
		return false, err
	}
	if whose != queuedForAnotherComputer {
		return false, nil
	}
	log.Printf("[API] Registration of %s with %s refused: another computer waits in Join requests under this id", req.DeviceID, by)
	return true, nil
}
