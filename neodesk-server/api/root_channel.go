package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The root channel (docs/root-channel.md): on a Mac the app that seals the
// heartbeat runs as the signed-in person, and only the background service
// runs as root. That service asks for its own work, in a request it seals
// itself: signed with a key of its own that somebody approved
// (service_key.go), numbered by its own counter, and answered to a response
// key it made for this one request. The person's app never sees or carries
// the work; it only hears that there is some (root_check).

// CapRootChannel is the capability of a device whose root service is
// paired with this server and has asked it for work.
const CapRootChannel = "root_channel_v1"

// CapRootResources is the capability of a device whose root service takes the
// resource lists (fleet.resources). The app of the signed-in person may not
// set up what they name.
const CapRootResources = "root_resources_v1"

// envelopeChannelRoot is the channel in the envelopes of the root service.
const envelopeChannelRoot = "root"

var errRootChannelPayload = errors.New("root channel payload mismatch")

// rootChannelRequest is what the root service says in its envelope.
type rootChannelRequest struct {
	ID             string                         `json:"id"`
	Results        []clientTelemetryCommandResult `json:"results"`
	Snapshots      []clientTelemetrySnapshot      `json:"snapshots"`
	ResponseReport json.RawMessage                `json:"response_report"`
	// ServiceKey is the key of the envelope once more, inside it, and
	// DeviceProof the device's word for it
	ServiceKey  string          `json:"service_key"`
	DeviceProof string          `json:"device_proof"`
	Computer    serviceComputer `json:"computer"`
	// AppMissing, when set, says whether the NeoDesk app is gone from the
	// computer while this background service keeps running (#1285). nil
	// means the service didn't report it; it is taken only from an
	// approved service.
	AppMissing *bool `json:"app_missing"`
	// Shell is the Mac's own word on terminal and file sessions while
	// nobody is signed in (shell_signed_out.go)
	Shell *rootShell `json:"shell"`
	// FleetRevision is the revision of the resource list the service has in
	// place, "" for none. nil from a service that takes no lists
	FleetRevision *string `json:"fleet_revision"`
}

// isRootEnvelope reports whether an envelope names the root channel. It
// proves nothing: the signature is checked when it is opened.
func isRootEnvelope(raw json.RawMessage) bool {
	var envelope struct {
		Channel string `json:"channel"`
	}
	return len(raw) > 0 && json.Unmarshal(raw, &envelope) == nil && envelope.Channel == envelopeChannelRoot
}

// commandFilter says whether a command is one of those somebody takes.
type commandFilter func(command, args string) bool

func everyCommand(string, string) bool { return true }

// rootCommand reports whether a command is the root service's: every fleet
// task that needs administrator rights (all but scripts, which run as the
// signed-in person on a Mac), and the screen lock.
func rootCommand(command, args string) bool {
	switch command {
	case fleetRunCommand:
		var task struct {
			Type string `json:"type"`
		}
		return json.Unmarshal([]byte(args), &task) != nil || task.Type != "script"
	case responseCommandPrefix + db.ResponseLockScreen:
		return true
	}
	return false
}

// rootCommandsOf are the commands the device's root service takes: those of
// rootCommand, and the resource lists where it can take them.
func (s *Server) rootCommandsOf(deviceID string) commandFilter {
	if !s.rootTakesResources(deviceID) {
		return rootCommand
	}
	return func(command, args string) bool {
		return command == fleetResourcesCommand || rootCommand(command, args)
	}
}

// appCommandsOf is the rest: what the app of the signed-in person does.
func (s *Server) appCommandsOf(deviceID string) commandFilter {
	roots := s.rootCommandsOf(deviceID)
	return func(command, args string) bool { return !roots(command, args) }
}

// rootClockLead is how far the number of a root request, the time in
// milliseconds, may be ahead of this server's clock. Nobody can use up the
// numbers of the years to come with one request.
const rootClockLead = 24 * time.Hour

func rootSequenceInTime(sequence uint64, now time.Time) error {
	if sequence > uint64(now.Add(rootClockLead).UnixMilli()) {
		return errors.New("the number of a root request is ahead of the server's clock: the device's clock may be wrong")
	}
	return nil
}

// rootCall is what a request of the root service is sent as.
var rootCall = sealedCall{method: http.MethodPost, path: "/api/heartbeat", channel: envelopeChannelRoot}

// rootStateWaits reports whether the device's response state has a
// revision its root service has not reported yet.
func (s *Server) rootStateWaits(deviceID string) bool {
	if !s.responseStateTaker(deviceID) {
		return false
	}
	st, err := s.db.Response().GetResponseState(deviceID)
	if err != nil || st == nil || st.Revision == 0 {
		return false
	}
	var report responseReport
	if st.Report == "" || json.Unmarshal([]byte(st.Report), &report) != nil {
		return true
	}
	return report.Revision < st.Revision
}

// answerRootChannel answers a request of the device's root service with
// its commands and the response state, sealed to the key of that request.
// It takes no metrics and no identity, and says nothing about whether
// anyone can connect: the app's heartbeat does.
func (s *Server) answerRootChannel(w http.ResponseWriter, deviceID, clientIP string, raw json.RawMessage, banned func() bool) {
	refuse := func(err error) {
		sealedRejections.rejected("root channel", deviceID, err)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "root_channel_rejected"})
	}
	opened, err := s.openTelemetryEnvelope(deviceID, raw, rootCall)
	if err != nil {
		refuse(err)
		return
	}
	var body rootChannelRequest
	serviceKey := base64.StdEncoding.EncodeToString(opened.DevicePublicKey)
	if err := json.Unmarshal(opened.Payload, &body); err != nil || body.ID != deviceID || body.ServiceKey != serviceKey {
		refuse(errRootChannelPayload)
		return
	}
	// Everything that is not the approved service's own key (an unknown key,
	// one that waits, a wrong proof) spends the smaller budget of its device
	// and address before any further work, so a flood of self-signed envelopes
	// for a known id can't drive the proof check. The per-address ceiling
	// already bounded the crypto before the envelope was opened.
	if !s.isApprovedServiceKey(deviceID, serviceKey) {
		if !s.allowRootUnauth(w, deviceID, clientIP) {
			return
		}
	}
	if banned() {
		return
	}
	state, err := s.seenServiceKey(deviceID, serviceKey, body.DeviceProof, clientIP, opened.Sequence, body.Computer)
	if err == nil && state == serviceKeyApproved {
		err = s.takeSequence(rootCall.sequencePrefix()+deviceID, opened.Sequence)
	}
	if err != nil {
		refuse(err)
		return
	}
	// The approved service spends a budget of its own, which no other key can
	// reach, and only once the request is authorized and its sequence is
	// fresh, so a replayed envelope is rejected above before it can take the
	// service's share.
	if state == serviceKeyApproved {
		if !s.allowClientAPIDevice(w, "root-service|"+deviceID, clientIP, "heartbeat") {
			return
		}
	}
	sealedRejections.opened("root channel", deviceID)
	answer := map[string]any{
		"root_channel": 1,
		"device_id":    deviceID,
		"key_fp":       responseKeyFP(opened.DevicePublicKey),
		"service_key":  state,
		"server_time":  httpx.ISOTime(time.Now()),
	}
	if state != serviceKeyApproved {
		// The results it brought wait in the service
		s.sealRootAnswer(w, deviceID, answer, opened.Reply)
		return
	}
	if len(body.Results) > 0 {
		s.saveCommandResults(deviceID, body.Results, s.rootCommandsOf(deviceID))
	}
	if err := s.noteServiceResources(deviceID, serviceKey, body.FleetRevision != nil); err != nil {
		log.Printf("[fleet] resources of the service of %s: %v", deviceID, err)
	}
	if body.FleetRevision != nil {
		// After the results, which say what it has just set up
		s.noteFleetRevision(deviceID, *body.FleetRevision, time.Now())
		s.fleetHeartbeat(deviceID)
	}
	for _, snapshot := range body.Snapshots {
		// What only root can read of the computer: the Wazuh agent
		if snapshot.Kind == FleetTypeWazuhAgent {
			s.saveDeviceSnapshot(deviceID, snapshot)
		}
	}
	accepted := s.noteResponseReport(deviceID, body.ResponseReport)
	if err := s.noteServiceState(deviceID, serviceKey, accepted); err != nil {
		log.Printf("[response] report of the service of %s: %v", deviceID, err)
	}
	if body.AppMissing != nil {
		s.reportAppMissing(deviceID, *body.AppMissing)
	}
	if err := s.noteRootShell(deviceID, body.Shell); err != nil {
		log.Printf("[shell] word of %s on its shell: %v", deviceID, err)
	}

	// What is made for the device's own key goes to its approved service
	signer, _ := base64.StdEncoding.DecodeString(s.deviceKeyOf(deviceID))
	lasting, err := s.serviceResponseState(deviceID, signer)
	if err != nil {
		log.Printf("[response] state of %s: %v", deviceID, err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "response_state_unavailable"})
		return
	}
	answer["response_state"] = lasting
	commands := s.telemetryCommandsForDevice(deviceID, s.rootCommandsOf(deviceID))
	commands = s.responseCommands(deviceID, s.wazuhEnrolments(deviceID, commands, signer), signer)
	if len(commands) > 0 {
		answer["commands"] = commands
	}
	s.sealRootAnswer(w, deviceID, answer, opened.Reply)
}

func (s *Server) sealRootAnswer(w http.ResponseWriter, deviceID string, answer map[string]any, reply *telemetryReply) {
	envelope, err := s.sealTelemetryResponse(deviceID, answer, *reply)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "root_channel_unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"neodesk_envelope": envelope})
}
