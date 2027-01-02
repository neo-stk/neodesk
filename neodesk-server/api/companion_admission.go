package api

// One-time admissions of quick support sessions. When the console offers
// the person who got quick support to keep NeoDesk Companion installed,
// the redeem answer carries an admission: a random secret that lets one
// device enroll in managed or locked mode without a join request, as a
// single-use enrollment token without a folder would. The console asks
// for it over the in-process route below; the app sends it as
// "admission" with POST /api/devices/register. The secret is kept only
// as its SHA-256, under companion_admission_<hash>, with the session and
// the end of its 24 hours; its first use deletes it. Admissions made
// before the rename are kept under receiver_admission_<hash> and still
// admit until their time is up.
// Wire format of the app's side: console/routes/onboard/PROTOCOL.md.

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

const (
	companionAdmissionPrefix    = "companion_admission_"
	oldCompanionAdmissionPrefix = "receiver_admission_"
	// CompanionAdmissionLifetime is how long an admission can be used.
	CompanionAdmissionLifetime = 24 * time.Hour
	// companionAdmissionLen is the length of the secret in hex digits.
	companionAdmissionLen = 48
)

// admissionMu keeps the read and the delete of an admission together, so
// it admits one device only.
var admissionMu sync.Mutex

// companionAdmission is the stored record of an admission.
type companionAdmission struct {
	Session   string `json:"session"`
	ExpiresAt string `json:"expires_at"`
}

// handleCompanionAdmissionCreate makes an admission for a quick support
// session: {session} -> {success, admission, expires_at}. Expired
// admissions are removed on the way.
// POST /api/onboard/admissions
func (s *Server) handleCompanionAdmissionCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Session string `json:"session"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !supportSessionID.MatchString(body.Session) {
		onboardFail(w, http.StatusBadRequest, "invalid_session")
		return
	}
	s.pruneCompanionAdmissions()
	secret, err := generateSecureToken(companionAdmissionLen)
	if err != nil {
		onboardFail(w, http.StatusInternalServerError, "admission_failed")
		return
	}
	expires := httpx.ISOTime(s.clock().Add(CompanionAdmissionLifetime))
	data, _ := json.Marshal(companionAdmission{Session: body.Session, ExpiresAt: expires})
	if err := s.db.SetConfig(companionAdmissionPrefix+hashToken(secret), string(data)); err != nil {
		onboardFail(w, http.StatusInternalServerError, "store_failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "admission": secret, "expires_at": expires})
}

// clock is the time admissions are made and checked by.
func (s *Server) clock() time.Time {
	if s.admissionNow != nil {
		return s.admissionNow()
	}
	return time.Now()
}

// pruneCompanionAdmissions deletes the admissions whose time is up, under
// either prefix.
func (s *Server) pruneCompanionAdmissions() {
	now := s.clock()
	for _, prefix := range []string{companionAdmissionPrefix, oldCompanionAdmissionPrefix} {
		rows, err := s.db.ListConfigByPrefix(prefix)
		if err != nil {
			continue
		}
		for _, row := range rows {
			var rec companionAdmission
			if json.Unmarshal([]byte(row.Value), &rec) != nil || admissionExpired(rec, now) {
				_ = s.db.DeleteConfig(row.Key)
			}
		}
	}
}

func admissionExpired(rec companionAdmission, now time.Time) bool {
	end, err := time.Parse(time.RFC3339, rec.ExpiresAt)
	return err != nil || !now.Before(end)
}

// spendCompanionAdmission uses up an admission: it reports its record, with
// the session it was made for, when the admission exists and its time is not
// up, and deletes it either way.
func (s *Server) spendCompanionAdmission(secret string) (companionAdmission, bool) {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return companionAdmission{}, false
	}
	admissionMu.Lock()
	defer admissionMu.Unlock()
	var key, raw string
	for _, prefix := range []string{companionAdmissionPrefix, oldCompanionAdmissionPrefix} {
		key = prefix + hashToken(secret)
		if v, err := s.db.GetConfig(key); err == nil && v != "" {
			raw = v
			break
		}
	}
	if raw == "" {
		return companionAdmission{}, false
	}
	if err := s.db.DeleteConfig(key); err != nil {
		log.Printf("[API] Delete a used quick support admission: %v", err)
		return companionAdmission{}, false
	}
	var rec companionAdmission
	if json.Unmarshal([]byte(raw), &rec) != nil || admissionExpired(rec, s.clock()) {
		return companionAdmission{}, false
	}
	return rec, true
}

// giveBackCompanionAdmission makes a spent admission good again, for a device
// the database failed to store.
func (s *Server) giveBackCompanionAdmission(secret string, rec companionAdmission) {
	data, _ := json.Marshal(rec)
	if err := s.db.SetConfig(companionAdmissionPrefix+hashToken(strings.TrimSpace(secret)), string(data)); err != nil {
		log.Printf("[API] Give back a quick support admission: %v", err)
	}
}

// answerAdmission answers a registration in managed or locked mode that
// carries an admission: approved with a device token when the admission
// works, else 403 admission_rejected. When the device can't be stored it is
// 503, and the admission stays good; so it does for an ID under which another
// computer waits for approval (409, as with a token). The device goes into no
// folder and keeps only the tags of the NeoDesk apps.
func (s *Server) answerAdmission(w http.ResponseWriter, req *EnrollmentRequest, admission, clientIP, mode string) {
	if waits, err := s.anotherComputerWaits(req, "a quick support admission"); err != nil {
		enrollmentUnchecked(w, req.DeviceID, err)
		return
	} else if waits {
		s.refuseEnrollmentToken(w, req, enrollmentIDTaken, clientIP, mode)
		return
	}
	place, err := s.enrollmentPlaceOf(nil, req)
	if err != nil {
		enrollmentUnchecked(w, req.DeviceID, err)
		return
	}
	req.Tags = place.tags
	rec, ok := s.spendCompanionAdmission(admission)
	if ok {
		if err := s.createPeerFromEnrollment(req, clientIP, true, false); errors.Is(err, db.ErrPeerIDSoftDeleted) {
			log.Printf("[API] Failed to enroll %s by quick support admission: %v", req.DeviceID, err)
			ok = false
		} else if errors.Is(err, db.ErrPeerIDFormer) {
			// The ID is one another device had: it waits for approval and the
			// admission is given back, so it is not used up.
			s.giveBackCompanionAdmission(admission, rec)
			s.enqueueWaiting(w, req, clientIP)
			return
		} else if err != nil {
			s.giveBackCompanionAdmission(admission, rec)
			enrollmentUnchecked(w, req.DeviceID, err)
			return
		}
	}
	if !ok {
		writeJSON(w, http.StatusForbidden, EnrollmentResponse{
			Status:     "rejected",
			DeviceID:   req.DeviceID,
			Error:      "admission_rejected",
			Message:    "The admission of the quick support session is invalid, expired, or already used",
			ServerTime: time.Now().UnixMilli(),
		})
		if s.auditLog != nil {
			s.auditLog.Log(audit.ActionPeerRegistrationRejected, clientIP, req.DeviceID, map[string]string{
				"reason": "admission_rejected", "stage": "register", "mode": mode,
			})
		}
		return
	}
	s.closeAdmittedRequest(req, clientIP, "quick_support:"+rec.Session)
	resp := s.buildEnrollmentResponse("approved", req.DeviceID, "standard", "")
	if token, err := s.issueEnrollmentDeviceToken(req.DeviceID); err == nil {
		resp.DeviceToken = token
	} else {
		log.Printf("[API] Failed to issue device token after admission for %s: %v", req.DeviceID, err)
	}
	writeJSON(w, http.StatusOK, resp)
	if s.auditLog != nil {
		s.auditLog.Log("device_enrolled", clientIP, req.DeviceID, map[string]string{
			"mode": mode, "method": "quick_support_admission", "session": rec.Session, "hostname": req.Hostname,
		})
	}
}
