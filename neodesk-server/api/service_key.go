package api

// The key of a Mac's background service (docs/root-channel.md). The app of
// the signed-in person seals the heartbeat, so it has the device's key. The
// service that runs as root signs with a key of its own, which the app never
// sees, and this server gives it work only after somebody with the right to
// admit computers approved that key.
//
// What is known of it stands in server_config under the device's ID, so it
// moves with a new ID and goes with the device. A new key of the device drops
// it: another computer may have the ID then.

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// serviceKeyPrefix is the server_config key of the record, before the ID.
const serviceKeyPrefix = "device_service_key_"

// serviceKeyProofLabel starts the text the device's key signs, so a request
// comes from the computer the server knows.
const serviceKeyProofLabel = "neodesk root service key"

// refusedServiceKeysKept is how many refused keys of a device stay refused.
const refusedServiceKeysKept = 32

// serviceKeySeenEvery is how old the time and the address of a waiting
// request get before they are written again.
const serviceKeySeenEvery = time.Hour

// What the service hears about its key.
const (
	serviceKeyApproved = "approved"
	serviceKeyWaiting  = "waiting"
	serviceKeyRefused  = "refused"
)

var (
	errNoServiceKey      = errors.New("no_service_key")
	errServiceKeyChanged = errors.New("service_key_changed")
	errServiceKeyProof   = errors.New("the request for the service's key has no signature of the device's key")
	errServiceKeyReplay  = errors.New("an earlier request for the service's key")
)

var serviceKeyMu sync.Mutex

// serviceComputer is what the service says about its computer, so somebody
// can recognise it.
type serviceComputer struct {
	Name   string `json:"name"`
	Model  string `json:"model"`
	Serial string `json:"serial"`
	System string `json:"system"`
}

func (c serviceComputer) short() serviceComputer {
	cut := func(text string) string {
		runes := []rune(strings.Map(func(r rune) rune {
			if r < ' ' || r == 0x7f {
				return -1
			}
			return r
		}, strings.TrimSpace(text)))
		return string(runes[:min(len(runes), 120)])
	}
	return serviceComputer{Name: cut(c.Name), Model: cut(c.Model), Serial: cut(c.Serial), System: cut(c.System)}
}

type serviceKey struct {
	Key string `json:"key"`
	// DeviceKey is the device's key that vouched for it
	DeviceKey string          `json:"device_key"`
	Computer  serviceComputer `json:"computer"`
	IP        string          `json:"ip"`
	At        string          `json:"at"`
	Sequence  uint64          `json:"sequence"`
	// Changed says that it took the place of another key that waited
	Changed bool `json:"changed,omitempty"`
	Refused bool `json:"refused,omitempty"`
}

type serviceKeyRecord struct {
	Approved   *serviceKey `json:"approved,omitempty"`
	ApprovedAt string      `json:"approved_at,omitempty"`
	ApprovedBy string      `json:"approved_by,omitempty"`
	// Request is the last key that isn't approved: it waits, or was refused
	Request *serviceKey `json:"request,omitempty"`
	Refused []string    `json:"refused,omitempty"`
	// Shell is what the approved service said about the Mac's shell
	// (shell_signed_out.go)
	Shell *rootShell `json:"shell,omitempty"`
	// SignedOutAt is when the approved service last said that nobody is
	// signed in at the Mac, in Unix seconds of this server's clock; 0 once it
	// said somebody is, or nothing (nobodySignedIn)
	SignedOutAt int64 `json:"signed_out_at,omitempty"`
	// State says that the approved service applies the response state: its
	// last request brought a report of it
	State bool `json:"state,omitempty"`
	// Resources says that the approved service takes the resource lists: its
	// last request named the revision it has
	Resources bool `json:"resources,omitempty"`
}

func fingerprintOf(key string) string {
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		return ""
	}
	return keyFingerprint(raw)
}

func (s *Server) loadServiceKey(deviceID string) serviceKeyRecord {
	record, _ := s.loadServiceKeyErr(deviceID)
	return record
}

// loadServiceKeyErr reads the record and reports a read error of the record
// itself. A caller that then stores must not overwrite on an error, or a
// momentary database fault would erase the approval. A fault reading the
// device's own key likewise keeps the approval and the request as they are
// (deviceKeyLookup ok == false), so a blip never drops them.
func (s *Server) loadServiceKeyErr(deviceID string) (serviceKeyRecord, error) {
	var record serviceKeyRecord
	raw, err := s.db.GetConfig(serviceKeyPrefix + deviceID)
	if err != nil {
		return record, err
	}
	if raw == "" {
		return record, nil
	}
	_ = json.Unmarshal([]byte(raw), &record)
	key, ok := s.deviceKeyLookup(deviceID)
	if record.Approved != nil && ok && key != record.Approved.DeviceKey {
		// It counts while the device has the key that vouched for it. Another
		// one may be another computer's
		record.Approved, record.ApprovedAt, record.ApprovedBy = nil, "", ""
	}
	if record.Request != nil && ok && !slices.Contains(s.deviceKeysOf(deviceID), record.Request.DeviceKey) {
		// The computer came in with another key than the one that vouched
		record.Request = nil
	}
	return record, nil
}

func (s *Server) storeServiceKey(deviceID string, record serviceKeyRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return s.db.SetConfig(serviceKeyPrefix+deviceID, string(data))
}

// hasRootService reports whether the device has a background service that
// takes root's work, whatever became of its key: the app gets none of it, so
// a task waits for the approval.
func (s *Server) hasRootService(deviceID string) bool {
	record := s.loadServiceKey(deviceID)
	return record.Approved != nil || record.Request != nil || s.DeviceCapable(deviceID, CapRootChannel)
}

// isApprovedServiceKey reports whether serviceKey is the device's approved
// service key, a cheap read for the rate limiter before the proof is checked.
func (s *Server) isApprovedServiceKey(deviceID, serviceKey string) bool {
	record := s.loadServiceKey(deviceID)
	return record.Approved != nil && record.Approved.Key == serviceKey
}

// serviceTakesState reports whether the device's approved service applies the
// response state.
func (s *Server) serviceTakesState(deviceID string) bool {
	record := s.loadServiceKey(deviceID)
	return record.Approved != nil && record.State
}

// noteServiceState keeps whether the approved service reports a response
// state, which it does where it can isolate the computer. serviceKey is the
// key that signed the request: a stale request of a key that was replaced
// since must not write onto the new one's record.
func (s *Server) noteServiceState(deviceID, serviceKey string, reports bool) error {
	serviceKeyMu.Lock()
	defer serviceKeyMu.Unlock()
	record, err := s.loadServiceKeyErr(deviceID)
	if err != nil {
		return err
	}
	if record.Approved == nil || record.Approved.Key != serviceKey || record.State == reports {
		return nil
	}
	record.State = reports
	return s.storeServiceKey(deviceID, record)
}

// noteServiceResources keeps whether the approved service takes the resource
// lists, so they go to it whatever the app says. serviceKey is the key that
// signed the request, as in noteServiceState.
func (s *Server) noteServiceResources(deviceID, serviceKey string, takes bool) error {
	serviceKeyMu.Lock()
	defer serviceKeyMu.Unlock()
	record, err := s.loadServiceKeyErr(deviceID)
	if err != nil {
		return err
	}
	if record.Approved == nil || record.Approved.Key != serviceKey || record.Resources == takes {
		return nil
	}
	record.Resources = takes
	return s.storeServiceKey(deviceID, record)
}

// rootTakesResources reports whether the device's resource lists are for its
// root service, whatever became of its key: a list waits for the approval.
func (s *Server) rootTakesResources(deviceID string) bool {
	return s.loadServiceKey(deviceID).Resources || s.DeviceCapable(deviceID, CapRootResources)
}

// resourcesNeedKey reports whether the device's root service can't get its
// resource list because its key isn't approved, and whether the key waits for
// that.
func (s *Server) resourcesNeedKey(deviceID string) (needs, waits bool) {
	if !s.rootTakesResources(deviceID) {
		return false, false
	}
	record := s.loadServiceKey(deviceID)
	needs = record.Approved == nil
	return needs, needs && record.Request != nil && !record.Request.Refused
}

// pendingDevice reports whether the computer waits for approval itself.
func (s *Server) pendingDevice(deviceID string) bool {
	raw, err := s.db.GetConfig(pendingDevicePrefix + deviceID)
	return err == nil && raw != ""
}

// serviceKeyView is the service's key as the console shows it, nil without
// one.
func (s *Server) serviceKeyView(deviceID string) map[string]any {
	record := s.loadServiceKey(deviceID)
	view := func(key *serviceKey) map[string]any {
		return map[string]any{
			"fingerprint": fingerprintOf(key.Key), "name": key.Computer.Name, "model": key.Computer.Model,
			"serial": key.Computer.Serial, "system": key.Computer.System, "ip": key.IP, "requested_at": key.At,
		}
	}
	out := map[string]any{}
	if record.Approved != nil {
		approved := view(record.Approved)
		approved["approved_at"], approved["approved_by"] = record.ApprovedAt, record.ApprovedBy
		if record.Shell != nil {
			// It opens terminal and file sessions while nobody is signed in
			approved["signed_out_shell"] = true
			if s.nobodySignedIn(deviceID, record) {
				approved["nobody_signed_in"] = true
			}
		}
		out["approved"] = approved
	}
	if record.Request != nil {
		request := view(record.Request)
		request["changed"], request["refused"] = record.Request.Changed, record.Request.Refused
		// Whoever has the device's key, as the person at the Mac does, can
		// ask with a key of their own beside the approved one
		request["replaces"] = record.Approved != nil
		out["request"] = request
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// deviceKeyOf is the key of an enrolled device: the one it registers with, or
// until it first did, the one it was enrolled with. "" for none.
func (s *Server) deviceKeyOf(deviceID string) string {
	key, _ := s.deviceKeyLookup(deviceID)
	return key
}

// deviceKeyLookup is the device's enrolled key; ok is false only when it
// could not be read (a momentary database fault), told apart from a device
// that has none yet (ok, "").
func (s *Server) deviceKeyLookup(deviceID string) (string, bool) {
	peer, err := s.db.GetPeer(deviceID)
	if err != nil {
		return "", false
	}
	if peer == nil {
		return "", true
	}
	if len(peer.PK) == ed25519.PublicKeySize {
		return base64.StdEncoding.EncodeToString(peer.PK), true
	}
	// peer.PK is not an Ed25519 key: a management key bound at enrollment may
	// stand in. A read fault here is a fault, not an absent key, so the
	// approval is kept; a stored key that is missing or malformed is a real
	// absence.
	stored, err := s.db.GetConfig(ndMgmtPublicKeyConfigPref + deviceID)
	if err != nil {
		return "", false
	}
	decoded, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(stored))
	if stored == "" || derr != nil || len(decoded) != ed25519.PublicKeySize {
		return "", true
	}
	return base64.StdEncoding.EncodeToString(decoded), true
}

// deviceKeysOf are the keys that may vouch for the device's service: the
// device's own, or while that waits for approval itself, the waiting one.
func (s *Server) deviceKeysOf(deviceID string) []string {
	var keys []string
	add := func(key string) {
		if key, err := canonicalizeDevicePublicKey(key); err == nil {
			keys = append(keys, key)
		}
	}
	if key := s.deviceKeyOf(deviceID); key != "" {
		add(key)
	} else if raw, err := s.db.GetConfig(pendingDevicePrefix + deviceID); err == nil && raw != "" {
		add(parsePendingEnrollmentMeta(raw).PublicKey)
	}
	if req := s.loadDeviceKeyRequest(deviceID); req != nil {
		add(req.PublicKey)
	}
	return keys
}

// vouchedBy is the device's key that signed for the service's, "" for none.
func (s *Server) vouchedBy(deviceID, key, proof string) string {
	signature, err := base64.StdEncoding.DecodeString(proof)
	if err != nil || len(signature) != ed25519.SignatureSize {
		return ""
	}
	text := []byte(strings.Join([]string{serviceKeyProofLabel, deviceID, key, s.keyPair.PublicKeyBase64()}, "|"))
	for _, deviceKey := range s.deviceKeysOf(deviceID) {
		raw, _ := base64.StdEncoding.DecodeString(deviceKey)
		if ed25519.Verify(raw, text, signature) {
			return deviceKey
		}
	}
	return ""
}

// seenServiceKey notes a request signed with key and says what becomes of it.
// A device has one request at a time: a newer one replaces it.
func (s *Server) seenServiceKey(deviceID, key, proof, ip string, sequence uint64, computer serviceComputer) (string, error) {
	serviceKeyMu.Lock()
	defer serviceKeyMu.Unlock()
	record, err := s.loadServiceKeyErr(deviceID)
	if err != nil {
		return "", err
	}
	if record.Approved != nil && record.Approved.Key == key {
		return serviceKeyApproved, nil
	}
	if slices.Contains(record.Refused, key) {
		return serviceKeyRefused, nil
	}
	deviceKey := s.vouchedBy(deviceID, key, proof)
	if deviceKey == "" {
		return "", errServiceKeyProof
	}
	last := record.Request
	if last != nil && sequence <= last.Sequence {
		return "", errServiceKeyReplay
	}
	now := s.now()
	next := &serviceKey{Key: key, DeviceKey: deviceKey, Computer: computer.short(), IP: ip, At: httpx.ISOTime(now), Sequence: sequence}
	if last != nil && last.Key == key {
		if at, err := time.Parse(time.RFC3339Nano, last.At); err == nil && now.Sub(at) < serviceKeySeenEvery &&
			last.IP == ip && last.DeviceKey == deviceKey && last.Computer == next.Computer {
			return serviceKeyWaiting, nil
		}
		next.Changed = last.Changed
	} else if last != nil && !last.Refused {
		next.Changed = true
	}
	record.Request = next
	return serviceKeyWaiting, s.storeServiceKey(deviceID, record)
}

// decideServiceKey approves or refuses the request with this fingerprint, the
// one somebody was shown, or takes the approval of that key back.
func (s *Server) decideServiceKey(r *http.Request, deviceID, verb, fingerprint, actor string) error {
	serviceKeyMu.Lock()
	defer serviceKeyMu.Unlock()
	record, err := s.loadServiceKeyErr(deviceID)
	if err != nil {
		return err
	}
	key := record.Request
	if verb == "withdraw" {
		key = record.Approved
	}
	if key == nil {
		return errNoServiceKey
	}
	if fingerprint == "" || fingerprintOf(key.Key) != fingerprint {
		return errServiceKeyChanged
	}
	action := map[string]audit.Action{"approve": "device_service_key_approved", "refuse": "device_service_key_refused", "withdraw": "device_service_key_withdrawn"}[verb]
	switch verb {
	case "approve":
		if s.deviceKeyOf(deviceID) != key.DeviceKey {
			// The computer itself waits still, or has another key by now
			return errServiceKeyChanged
		}
		record.Refused = slices.DeleteFunc(record.Refused, func(k string) bool { return k == key.Key })
		record.Approved, record.Request, record.Shell, record.State, record.Resources = key, nil, nil, false, false
		record.Approved.Refused, record.Approved.Changed, record.SignedOutAt = false, false, 0
		record.ApprovedAt, record.ApprovedBy = httpx.ISOTime(s.now()), actor
	case "refuse", "withdraw":
		if verb == "withdraw" {
			record.Approved, record.ApprovedAt, record.ApprovedBy = nil, "", ""
			// A key that waits meanwhile goes on waiting
			if record.Request == nil {
				record.Request = key
			}
		}
		key.Refused = true
		if !slices.Contains(record.Refused, key.Key) {
			record.Refused = append(record.Refused, key.Key)
			record.Refused = record.Refused[max(0, len(record.Refused)-refusedServiceKeysKept):]
		}
	default:
		return errNoServiceKey
	}
	if err := s.storeServiceKey(deviceID, record); err != nil {
		return err
	}
	if s.auditLog != nil {
		// audit actions: device_service_key_approved device_service_key_refused device_service_key_withdrawn
		s.auditLog.Log(action, actor, deviceID, map[string]string{
			"device_id": deviceID, "hostname": key.Computer.Name, "fingerprint": fingerprint, "from_ip": key.IP, "ip": s.remoteIP(r),
		})
	}
	return nil
}

// serviceKeyWithDevice checks, before the device's own key is approved, that
// the service's key somebody was shown next to it still waits and was vouched
// for by that key. Without a fingerprint only the device is approved.
func (s *Server) serviceKeyWithDevice(deviceID, fingerprint, deviceKey string) error {
	if fingerprint == "" {
		return nil
	}
	request := s.loadServiceKey(deviceID).Request
	canonical, err := canonicalizeDevicePublicKey(deviceKey)
	if err != nil || request == nil || fingerprintOf(request.Key) != fingerprint || request.DeviceKey != canonical {
		return errServiceKeyChanged
	}
	return nil
}

// dropServiceKey forgets the service's key when the device's own key changes
// to deviceKey, but not a request that this new key vouched for.
func (s *Server) dropServiceKey(deviceID, deviceKey string) error {
	serviceKeyMu.Lock()
	defer serviceKeyMu.Unlock()
	record := s.loadServiceKey(deviceID)
	if record.Request != nil && record.Request.DeviceKey == deviceKey {
		return s.storeServiceKey(deviceID, serviceKeyRecord{Request: record.Request})
	}
	return s.db.DeleteConfig(serviceKeyPrefix + deviceID)
}

// handleServiceKeys lists the keys of the devices' services that wait for
// approval, by device ID. A computer that waits itself isn't among them: it is
// approved with its service (handleListPendingDevices).
// GET /api/onboard/service-keys
func (s *Server) handleServiceKeys(w http.ResponseWriter, _ *http.Request) {
	rows, err := s.db.ListConfigByPrefix(serviceKeyPrefix)
	if err != nil {
		onboardFail(w, http.StatusInternalServerError, "service_key_failed")
		return
	}
	waiting := []map[string]any{}
	for _, row := range rows {
		id := strings.TrimPrefix(row.Key, serviceKeyPrefix)
		request := s.loadServiceKey(id).Request
		if request == nil || request.Refused || s.deviceKeyOf(id) != request.DeviceKey {
			continue
		}
		view := s.serviceKeyView(id)["request"].(map[string]any)
		view["device_id"] = id
		waiting = append(waiting, view)
	}
	slices.SortFunc(waiting, func(a, b map[string]any) int {
		return strings.Compare(a["device_id"].(string), b["device_id"].(string))
	})
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "keys": waiting})
}

// handleServiceKey decides about the key of the device's service.
// POST /api/onboard/devices/{id}/service-key/{verb} {fingerprint, actor}
func (s *Server) handleServiceKey(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		Fingerprint string `json:"fingerprint"`
		Actor       string `json:"actor"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	actor := strings.TrimSpace(body.Actor)
	if actor == "" {
		actor = actorFromCtx(r)
	}
	switch err := s.decideServiceKey(r, id, r.PathValue("verb"), strings.TrimSpace(body.Fingerprint), actor); {
	case errors.Is(err, errNoServiceKey):
		onboardFail(w, http.StatusNotFound, errNoServiceKey.Error())
	case errors.Is(err, errServiceKeyChanged):
		onboardFail(w, http.StatusConflict, errServiceKeyChanged.Error())
	case err != nil:
		onboardFail(w, http.StatusInternalServerError, "service_key_failed")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"success": true})
	}
}
