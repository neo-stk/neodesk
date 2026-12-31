package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/policy"
)

// What an organization asks of its devices' security chips (#1465): two
// switches of its security policy, both off until an administrator turns
// them on.
//
//	require_security_chip       devices must have a proven security chip. The
//	                            Device verification page marks the ones without
//	                            (lacksChip). It refuses nothing by itself.
//	refuse_unverified_sessions  the server opens no session to a device whose
//	                            display status is anything but verified, which
//	                            includes every device without a chip.
//
// A device of several organizations follows each of them: one that switched
// it on is enough (policy.Merge). A device of none follows no switch.
const (
	requireChipSetting      = "require_security_chip"
	refuseUnverifiedSetting = "refuse_unverified_sessions"
)

// lacksChip reports whether a device with this display status has no proven
// security chip: it reported none, never reported, or stopped reporting it.
func lacksChip(status string) bool {
	return status == attestStateNone || status == attestStateReportedNoChip
}

// errAttestCorrupt marks a stored attestation record that is no JSON.
var errAttestCorrupt = errors.New("stored attestation record is not JSON")

// DeviceProofs answers for the devices' security-chip proofs from the
// database alone, so the signal server can ask before the API server runs.
type DeviceProofs struct{ db db.Database }

// NewDeviceProofs returns the proofs stored in database.
func NewDeviceProofs(database db.Database) *DeviceProofs { return &DeviceProofs{db: database} }

// securitySwitch reports whether the organization turned a switch of its
// security policy on.
func (p *DeviceProofs) securitySwitch(orgID, setting string) (bool, error) {
	value, err := p.db.GetOrgSetting(orgID, "policy_security")
	if db.IsNoRows(err) || err == nil && value == "" {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("security policy of organization %s: %w", orgID, err)
	}
	var stored any
	if err := json.Unmarshal([]byte(value), &stored); err != nil {
		return false, fmt.Errorf("security policy of organization %s is no JSON: %w", orgID, err)
	}
	return policy.SwitchedOn(map[string]any{"security": stored}, "security", setting), nil
}

// RefusesSession reports whether an organization of the device refuses
// sessions to devices that aren't verified and this one isn't. Nothing is
// cached: a switch, a proof and a new registration count for the next
// session on every replica. A caller refuses on an error.
func (p *DeviceProofs) RefusesSession(deviceID string) (bool, error) {
	orgIDs, err := p.db.DeviceOrgIDs(deviceID)
	if err != nil {
		return false, fmt.Errorf("organizations of %s: %w", deviceID, err)
	}
	for _, orgID := range orgIDs {
		on, err := p.securitySwitch(orgID, refuseUnverifiedSetting)
		if err != nil {
			return false, err
		}
		if !on {
			continue
		}
		rec, err := loadAttestRecord(p.db, deviceID)
		if err != nil {
			return false, err
		}
		status, err := attestDisplay(p.db, rec)
		if err != nil {
			return false, fmt.Errorf("last sign of life of %s: %w", deviceID, err)
		}
		return status != attestStateVerified, nil
	}
	return false, nil
}

// RequireFreshProof makes the device prove its chip again before it counts
// as verified. The signal server calls it for every new registration, and
// enrollment and a replaced device key do: verified belongs to the device
// ID, so a copy that takes the ID over must not inherit the original's
// proof, also not during a "Check now". An open challenge goes too, since its
// answer would be a proof from before the registration. A device without a chip on record has nothing to
// prove.
func (p *DeviceProofs) RequireFreshProof(deviceID string) error {
	rec, err := loadAttestRecord(p.db, deviceID)
	if errors.Is(err, errAttestCorrupt) {
		// It is not verified either (RefusesSession), and must not keep
		// the device from registering
		log.Printf("[attest] %s: %v", deviceID, err)
		return nil
	}
	if err != nil {
		return err
	}
	if rec.ChipPub == "" {
		return nil
	}
	if err := p.db.DeleteConfig(attestPendingPrefix + deviceID); err != nil {
		return err
	}
	if rec.Recheck != "" && !rec.Checking {
		return nil
	}
	_, err = updateAttestRecord(p.db, deviceID, func(rec *attestRecord) {
		rec.requireProof(time.Now().UTC())
		rec.NewRegistration = true
	})
	return err
}

// provesNow reports whether the heartbeat's answer asks the app for a proof at
// once: an administrator waits for it ("Check now", an accepted chip, a chosen
// computer, a lifted revoke). After a new registration the apps prove
// themselves unasked, spread over some seconds, so that a restarted server
// doesn't hear them all at once.
func (p *DeviceProofs) provesNow(deviceID string) (bool, error) {
	rec, err := loadAttestRecord(p.db, deviceID)
	if err != nil {
		return false, err
	}
	return rec.Recheck != "" && !rec.NewRegistration && !rec.Revoked, nil
}

// refuseUnverified answers 409 device_not_verified for a device whose
// organization refuses sessions until it proved its chip, and a server
// error when that can't be read; it reports whether it answered.
func (s *Server) refuseUnverified(w http.ResponseWriter, deviceID string) bool {
	refused, err := NewDeviceProofs(s.db).RefusesSession(deviceID)
	if err != nil {
		writeInternalError(w, err, "device verification")
		return true
	}
	if refused {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "device_not_verified",
			"message": "This computer has not proven its security chip, and its organization refuses sessions until it does"})
	}
	return refused
}

// handleOrgPolicyLockout answers GET /api/org/{id}/policy/lockout: how many
// of the organization's devices each switch is about right now, whether it
// is on or not, so an administrator sees it before turning one on.
//
//	{devices, chipless_devices, unverified_devices}
//
// chipless_devices are what require_security_chip is about,
// unverified_devices what refuse_unverified_sessions is.
// Deleted devices don't count; one that never reported counts as without a
// chip.
func (s *Server) handleOrgPolicyLockout(w http.ResponseWriter, r *http.Request) {
	assigned, err := s.db.ListOrgDevices(r.PathValue("id"))
	if err != nil {
		writeInternalError(w, err, "list organization devices")
		return
	}
	peers, err := s.db.ListPeers(false)
	if err != nil {
		writeInternalError(w, err, "list devices")
		return
	}
	configs, err := s.db.ListConfigByPrefix(attestConfigPrefix)
	if err != nil {
		writeInternalError(w, err, "list attestation records")
		return
	}
	seen := lastSeen(peers)
	now := time.Now().UTC()
	statuses := make(map[string]string, len(configs))
	for _, c := range configs {
		var rec attestRecord
		if err := json.Unmarshal([]byte(c.Value), &rec); err != nil {
			// Not verified, and nobody knows about its chip
			statuses[strings.TrimPrefix(c.Key, attestConfigPrefix)] = attestStateFailed
			continue
		}
		statuses[strings.TrimPrefix(c.Key, attestConfigPrefix)] = attestDisplayStatus(&rec, now, seen[strings.TrimPrefix(c.Key, attestConfigPrefix)])
	}
	devices, withoutChip, unverified := 0, 0, 0
	for _, d := range assigned {
		if _, present := seen[d.DeviceID]; !present {
			continue
		}
		devices++
		status, reported := statuses[d.DeviceID]
		if !reported {
			status = attestStateNone
		}
		if lacksChip(status) {
			withoutChip++
		}
		if status != attestStateVerified {
			unverified++
		}
	}
	writeJSON(w, http.StatusOK, map[string]int{
		"devices":            devices,
		"chipless_devices":   withoutChip,
		"unverified_devices": unverified,
	})
}

// chipRequiredOn are the devices whose organizations require a security chip.
func (s *Server) chipRequiredOn() (map[string]bool, error) {
	orgs, err := s.db.ListOrganizations()
	if err != nil {
		return nil, err
	}
	required := map[string]bool{}
	for _, org := range orgs {
		on, err := NewDeviceProofs(s.db).securitySwitch(org.ID, requireChipSetting)
		if err != nil {
			return nil, err
		}
		if !on {
			continue
		}
		devices, err := s.db.ListOrgDevices(org.ID)
		if err != nil {
			return nil, err
		}
		for _, d := range devices {
			required[d.DeviceID] = true
		}
	}
	return required, nil
}
