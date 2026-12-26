package api

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/clientaudit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/policy/unattended"
)

const connectionModeCapability = "connection-mode.remote-control"

type connectionModeRequest struct {
	Mode         string `json:"mode"`
	Reason       string `json:"reason"`
	OperatorID   string `json:"operator_id"`
	OperatorName string `json:"operator_name"`
}

type verifiedDeviceIdentity struct {
	ProductSKU   string   `json:"product_sku"`
	ConnMode     string   `json:"conn_mode"`
	Capabilities []string `json:"capabilities"`
	Schema       int      `json:"schema"`
	Companion    *bool    `json:"companion,omitempty"`
	FleetAdmin   *bool    `json:"fleet_admin,omitempty"`
	// WaitsForAdministrator: a managed Companion that takes no unattended
	// access, password or task until an administrator of the computer allows
	// this server there. It reports companion false as long
	WaitsForAdministrator bool `json:"waits_for_administrator,omitempty"`
	// ShellUser and ShellRoot of a device without a desktop (A283)
	ShellUser string `json:"shell_user,omitempty"`
	ShellRoot bool   `json:"shell_root,omitempty"`
}

func (s *Server) handleGetConnectionMode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.deviceInScope(w, r, id) {
		return
	}
	peer, err := s.db.GetPeer(id)
	if err != nil || peer == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "peer_not_found"})
		return
	}
	writeJSON(w, http.StatusOK, s.connectionModeView(peer))
}

func (s *Server) handleSetConnectionMode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.deviceInScope(w, r, id) {
		return
	}
	peer, err := s.db.GetPeer(id)
	if err != nil || peer == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "peer_not_found"})
		return
	}
	var body connectionModeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	}
	controllable, support := s.connectionModeEligibility(peer)
	if support {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "support_agent_permanent"})
		return
	}
	if !controllable {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "capability_required"})
		return
	}
	operatorID := strings.TrimSpace(body.OperatorID)
	operatorName := strings.TrimSpace(body.OperatorName)
	if operatorID == "" {
		operatorID = getUsernameFromCtx(r)
	}
	if operatorName == "" {
		operatorName = getUsernameFromCtx(r)
	}
	command, created, err := s.db.IssueConnectionMode(&db.ConnectionModeIssue{
		DeviceID:     id,
		Mode:         body.Mode,
		Reason:       body.Reason,
		OperatorID:   operatorID,
		OperatorName: operatorName,
	})
	if err != nil {
		writeConnectionModeError(w, err)
		return
	}
	if created && command != nil && s.auditLog != nil {
		s.auditLog.Log(audit.ActionConnectionModeChanged, operatorName, id, map[string]string{
			"operator_id":   command.OperatorID,
			"operator_name": command.OperatorName,
			"device_id":     command.DeviceID,
			"previous_mode": command.PreviousMode,
			"mode":          command.Mode,
			"reason":        command.Reason,
			"command_id":    command.CommandID,
			"revision":      strconv.FormatInt(command.Revision, 10),
			"issued_at":     strconv.FormatInt(command.IssuedAt, 10),
		})
	}
	policy, _ := s.db.GetConnectionModePolicy(id)
	writeJSON(w, http.StatusOK, map[string]any{
		"created": created,
		"command": command,
		"policy":  policy,
	})
}

func writeConnectionModeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrPeerNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "peer_not_found"})
	case errors.Is(err, db.ErrConnectionModeInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_mode"})
	case errors.Is(err, db.ErrConnectionModeReason):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "reason_required"})
	case errors.Is(err, db.ErrConnectionModeNoUUID):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "device_uuid_required"})
	case errors.Is(err, db.ErrConnectionModeBlocked):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "device_blocked"})
	default:
		writeInternalError(w, err, "IssueConnectionMode")
	}
}

func (s *Server) connectionModeView(peer *db.Peer) map[string]any {
	controllable, support := s.connectionModeEligibility(peer)
	policy, err := s.db.GetConnectionModePolicy(peer.ID)
	if err != nil {
		log.Printf("[api] connection mode policy for %s: %v", peer.ID, err)
	}
	command, err := s.db.LatestConnectionModeCommand(peer.ID)
	if err != nil {
		log.Printf("[api] connection mode command for %s: %v", peer.ID, err)
	}
	return map[string]any{
		"device_id":     peer.ID,
		"controllable":  controllable,
		"support_agent": support,
		"policy":        policy,
		"command":       command,
	}
}

func (s *Server) connectionModeEligibility(peer *db.Peer) (controllable, support bool) {
	if peer == nil {
		return false, false
	}
	identity := s.verifiedIdentity(peer.ID)
	if isCompanionSKU(identity.ProductSKU) {
		return false, true
	}
	if identity.ProductSKU == "" && (identity.ConnMode == db.ConnectionModeIncomingOnly || strings.EqualFold(peer.DeviceType, "neodesk-support")) {
		return false, true
	}
	if identity.ProductSKU == "neodesk-desktop" && hasConnectionModeCapability(identity.Capabilities) {
		return true, false
	}
	return false, false
}

func (s *Server) verifiedIdentity(deviceID string) verifiedDeviceIdentity {
	var identity verifiedDeviceIdentity
	snap, err := s.db.GetTelemetrySnapshot(deviceID, db.VerifiedIdentityKind)
	if err != nil || snap == nil || snap.Payload == "" {
		return identity
	}
	_ = json.Unmarshal([]byte(snap.Payload), &identity)
	return identity
}

func hasConnectionModeCapability(capabilities []string) bool {
	for _, capability := range capabilities {
		if capability == connectionModeCapability {
			return true
		}
	}
	return false
}

func (s *Server) rememberVerifiedIdentity(device *db.Peer, body clientHeartbeatRequest) {
	deviceID := device.ID
	if body.ProductSKU == "" && body.ConnMode == "" && len(body.Capabilities) == 0 {
		return
	}
	identity := verifiedDeviceIdentity{
		ProductSKU:   body.ProductSKU,
		ConnMode:     body.ConnMode,
		Capabilities: body.Capabilities,
		Schema:       body.TelemetrySchema,
		Companion:    body.Companion,
		FleetAdmin:   body.FleetAdmin,

		WaitsForAdministrator: body.WaitsForAdministrator,
	}
	if body.ProductSKU == headlessSKU {
		identity.ShellUser, identity.ShellRoot = shellUserOf(body.ShellUser), body.ShellRoot
	}
	payload, err := json.Marshal(identity)
	if err != nil {
		return
	}
	s.saveTelemetrySnapshot(deviceID, "identity", "", "ok", "", payload)
	s.saveTelemetrySnapshot(deviceID, db.VerifiedIdentityKind, "", "ok", "", payload)
	s.classifyPeerFromClient(device, body.ProductSKU, body.ConnMode, true)
}

func (s *Server) rememberUnverifiedIdentity(device *db.Peer, body clientHeartbeatRequest) {
	deviceID := device.ID
	if snap, err := s.db.GetTelemetrySnapshot(deviceID, db.VerifiedIdentityKind); err == nil && snap != nil {
		return
	}
	if body.ProductSKU == "" && body.ConnMode == "" && len(body.Capabilities) == 0 {
		return
	}
	payload, err := json.Marshal(verifiedDeviceIdentity{
		ProductSKU:   body.ProductSKU,
		ConnMode:     body.ConnMode,
		Capabilities: body.Capabilities,
		Schema:       body.TelemetrySchema,
	})
	if err != nil {
		return
	}
	s.saveTelemetrySnapshot(deviceID, "identity", "", "ok", "", payload)
	s.classifyPeerFromClient(device, body.ProductSKU, body.ConnMode, false)
}

// classifyPeerFromClient types a device by what its app says it is. A quick
// support session's temporary device keeps its type: the ID server and the end
// of the session go by it.
func (s *Server) classifyPeerFromClient(device *db.Peer, productSKU, connMode string, trusted bool) {
	deviceID := device.ID
	deviceType := classifyNeoDeskDevice(productSKU, connMode)
	if deviceType == "" || device.DeviceType == onboardDeviceType {
		return
	}
	if !trusted && deviceType == "neodesk-support" && s.verifiedIdentity(deviceID).ProductSKU == "neodesk-desktop" {
		return
	}
	if err := s.db.UpdatePeerFields(deviceID, map[string]string{"device_type": deviceType}); err != nil {
		log.Printf("[api] failed to classify NeoDesk device %s: %v", deviceID, err)
	}
}

func (s *Server) withholdClientStrategy(deviceID string, body clientHeartbeatRequest, peerDeviceType string, envelopeVerified bool) bool {
	if envelopeVerified {
		if isCompanionSKU(body.ProductSKU) || body.ConnMode == db.ConnectionModeIncomingOnly {
			return true
		}
	} else if identity := s.verifiedIdentity(deviceID); identity.ProductSKU != "" || identity.ConnMode != "" {
		if isCompanionSKU(identity.ProductSKU) || identity.ConnMode == db.ConnectionModeIncomingOnly {
			return true
		}
	} else if classifyNeoDeskDevice(body.ProductSKU, body.ConnMode) == "neodesk-support" || strings.EqualFold(peerDeviceType, "neodesk-support") {
		return true
	}
	policy, err := s.db.GetConnectionModePolicy(deviceID)
	return err == nil && policy != nil && policy.DesiredMode == db.ConnectionModeIncomingOnly
}

func (s *Server) processConnectionModeAck(deviceID string, body clientHeartbeatRequest) {
	if strings.TrimSpace(body.LastCommandID) == "" || strings.TrimSpace(body.PolicyStatus) == "" {
		return
	}
	updated, err := s.db.AcknowledgeConnectionMode(&db.ConnectionModeAck{
		DeviceID:      deviceID,
		CommandID:     body.LastCommandID,
		Revision:      body.PolicyRevision,
		Status:        body.PolicyStatus,
		EffectiveMode: body.EffectiveConnMode,
		RejectionCode: body.PolicyError,
		Now:           time.Now().UTC(),
	})
	if err != nil {
		log.Printf("[api] connection mode ack for %s: %v", deviceID, err)
		return
	}
	if !updated {
		return
	}
}

// wireTime is a unix time as the device protocol writes times: RFC 3339
// in UTC with milliseconds.
func wireTime(unix int64) string {
	return httpx.ISOTime(time.Unix(unix, 0))
}

func connectionModeWire(command *db.ConnectionModeCommand) map[string]any {
	return map[string]any{
		"command_id":  command.CommandID,
		"revision":    command.Revision,
		"target_id":   command.DeviceID,
		"target_uuid": command.DeviceUUID,
		"mode":        command.Mode,
		"issued_at":   wireTime(command.IssuedAt),
		"expires_at":  wireTime(command.ExpiresAt),
		"reason":      command.Reason,
	}
}

// signer is the device key that authenticated the heartbeat this answers;
// a wazuh_agent enrolment is sealed only when it is still the device's
// pinned key.
func (s *Server) writeHeartbeatResponse(w http.ResponseWriter, deviceID string, publicResp map[string]any, reply *telemetryReply, signer []byte) {
	if reply == nil {
		writeJSON(w, http.StatusOK, publicResp)
		return
	}
	payload := make(map[string]any, len(publicResp)+1)
	for key, value := range publicResp {
		payload[key] = value
	}
	// The tickets of the computer with an answer it has not read, so the
	// app shows them when its chat socket was down (A277). A server
	// without the console's tickets leaves it out
	if unread, err := s.db.UnreadDeviceTickets(deviceID); err == nil {
		payload["tickets_unread"] = unread
	}
	// The device's access policy, which the Companion applies to unattended
	// callers (UNATTENDED-CONTRACT.md, A279), goes only to a device that
	// proved itself, sealed to its key
	if policy, ok := s.accessPolicyWire(deviceID); ok {
		payload["access_policy"] = policy
	}
	// Whether anyone gets in without the person at the computer, which
	// NeoDesk Desktop applies to its permanent password (#1017); left out
	// when the database could not be read, so the device keeps its last
	if access, ok := s.unattendedAccessWire(deviceID); ok {
		payload["unattended_access"] = access
	}
	// The password the console set, while it waits for the device, sealed
	// once more to the device's key
	// The oldest key exchange version the server accepts: the app refuses
	// peers below it in both roles. Only the signed answer carries it, so
	// nobody in between can lower it (kx_minimum.go)
	payload["min_kx_version"] = s.cfg.MinKxVersion()
	// The ID server's WebSocket runs the key exchange for an app that asks
	// for it (signal/ws.go), so an app that knows it can insist on it
	payload["ws_kx"] = true
	// How old an audit record may be for its own time to count: the app drops
	// an older one, and one of a server that says nothing sooner
	payload["audit_max_age_seconds"] = int64(clientaudit.MaxHeld.Seconds())
	if push := s.devicePasswordPush(deviceID); push != nil {
		payload["device_password"] = push
	}
	// The enrolment of a wazuh_agent task goes only into the sealed
	// answer (docs/wazuh-agent-job.md)
	if commands, ok := payload["telemetry_commands"].([]queuedTelemetryCommand); ok {
		payload["telemetry_commands"] = s.responseCommands(deviceID, s.wazuhEnrolments(deviceID, commands, signer), signer)
	}
	var deliverID string
	if command, err := s.db.DeliverableConnectionModeCommand(deviceID, time.Now().UTC()); err != nil {
		log.Printf("[api] connection mode delivery for %s: %v", deviceID, err)
	} else if command != nil {
		payload["connection_mode_command"] = connectionModeWire(command)
		deliverID = command.CommandID
	}
	envelope, err := s.sealTelemetryResponse(deviceID, payload, *reply)
	if err != nil {
		// What only the sealed answer may carry stays here
		delete(publicResp, "companion_update")
		delete(publicResp, "telemetry_commands")
		delete(publicResp, "response_state")
		delete(publicResp, "packet_key_wanted")
		writeJSON(w, http.StatusOK, publicResp)
		return
	}
	if deliverID != "" {
		if err := s.db.MarkConnectionModeDelivered(deliverID, time.Now().UTC()); err != nil {
			log.Printf("[api] connection mode delivered mark for %s: %v", deviceID, err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"neodesk_envelope": envelope})
}

// accessPolicyWire is the device's access policy as the sealed heartbeat
// carries it: every field, with the schedule's days and the allowed
// operators as lists. A device without a policy gets the defaults, which
// the rule reads like no policy, so a policy the admin deleted does not
// live on in the device's copy. ok is false when the policy could not be
// read.
func (s *Server) accessPolicyWire(deviceID string) (map[string]any, bool) {
	policy, err := s.db.GetAccessPolicy(deviceID)
	switch {
	case err != nil && !db.IsNoRows(err):
		log.Printf("[api] access policy of %s for its heartbeat: %v", deviceID, err)
		return nil, false
	case err != nil || policy == nil:
		policy = &db.AccessPolicy{PeerID: deviceID}
	}
	a := unattended.FromDB(policy)
	return map[string]any{
		"unattended_enabled": a.UnattendedEnabled,
		"password_set":       policy.PasswordSet,
		"schedule_enabled":   a.ScheduleEnabled,
		"schedule_days":      a.ScheduleDays,
		"schedule_start":     a.ScheduleStart,
		"schedule_end":       a.ScheduleEnd,
		"schedule_timezone":  a.ScheduleTimezone,
		"allowed_operators":  a.AllowedOperators,
	}, true
}

// unattendedAccessWire is the device's unattended access as the sealed
// heartbeat carries it: "on", "off" or "none" (unattended.DeviceAccess
// per organization the device is in, the organization's connection mode
// first, then the device's access policy row, when an administrator saved
// it). A device in several
// organizations is off when any of them says off, on when none says off
// and one says on. NeoDesk Headless (by its verified identity) is
// "none": nobody is at it to allow a session, and its device password has
// the shell's own rules (A282, W108). An organization policy of another shape than the policy check
// stores is off, as the caller check refuses then. ok is false when the
// database could not be read: the answer then carries no decision and the
// device keeps its last one.
func (s *Server) unattendedAccessWire(deviceID string) (string, bool) {
	// Headless by the device's verified identity (the signed heartbeat's
	// product), as the shell rule reads it, not by the stored device type
	// that an enrolment request or an unverified heartbeat can write too
	snap, err := s.db.GetTelemetrySnapshot(deviceID, db.VerifiedIdentityKind)
	if err != nil && !db.IsNoRows(err) {
		log.Printf("[api] verified identity of %s for its heartbeat's unattended access: %v", deviceID, err)
		return "", false
	}
	if snap != nil && snap.Payload != "" {
		var identity verifiedDeviceIdentity
		if json.Unmarshal([]byte(snap.Payload), &identity) == nil && identity.ProductSKU == headlessSKU {
			return unattended.AccessNone, true
		}
	}
	var row *bool
	policy, err := s.db.GetAccessPolicy(deviceID)
	switch {
	case err != nil && !db.IsNoRows(err):
		log.Printf("[api] access policy of %s for its heartbeat: %v", deviceID, err)
		return "", false
	case err == nil && policy.SavedByAdmin():
		// Only a rule an administrator saved counts: the row the device's
		// own password report makes is no rule (#1017)
		row = &policy.UnattendedEnabled
	}
	memberships, err := s.db.DeviceMembershipsOf(deviceID)
	if err != nil {
		log.Printf("[api] organizations of %s for its heartbeat: %v", deviceID, err)
		return "", false
	}
	if len(memberships.OrgIDs) == 0 {
		return unattended.DeviceAccess("", true, row), true
	}
	answers := make([]string, 0, len(memberships.OrgIDs))
	for _, orgID := range memberships.OrgIDs {
		raw, err := s.db.GetOrgSetting(orgID, "policy_connection")
		if err != nil && !db.IsNoRows(err) {
			log.Printf("[api] connection policy of organization %s for %s's heartbeat: %v", orgID, deviceID, err)
			return "", false
		}
		mode, known := orgConnectionMode(raw)
		answers = append(answers, unattended.DeviceAccess(mode, known, row))
	}
	return unattended.Strictest(answers), true
}

// orgConnectionMode is an organization's connection mode as the rule reads
// its stored connection policy: "" for none; known is false for a policy
// that is no JSON or has another shape than the policy check stores.
func orgConnectionMode(raw string) (mode string, known bool) {
	if strings.TrimSpace(raw) == "" {
		return "", true
	}
	var parsed any
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return "", false
	}
	mode, _, err := unattended.OrgInputs(map[string]any{"connection": parsed})
	return mode, err == nil
}
