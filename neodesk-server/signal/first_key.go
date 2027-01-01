package signal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/clientaddr"
)

// The first key of a device the server knows without one. An approval of a
// waiting computer and a deploy store the key with the device (api
// approvedIdentity, device_deploy.go). A NeoDesk app enrolled with its key,
// which the API keeps beside the device, and registers here with the same
// one. For a device that has neither, the key waits for an administrator, as
// the changed key of a reinstalled computer does: the device's page shows it
// with its address, time and fingerprint, and approving it there stores it
// (api handleApproveDeviceKey).

const (
	// enrolledKeyConfigPrefix is where the API keeps the key a device was
	// enrolled with, by device id (api ndMgmtPublicKeyConfigPref).
	enrolledKeyConfigPrefix = "device_public_key_"
	// keyRequestConfigPrefix is where a key waits for an administrator, by
	// device id (api deviceKeyRequestPrefix).
	keyRequestConfigPrefix = "device_key_request_"
	// keyRequestSource marks a key the ID server put up (api
	// deviceKeyRequest.Source).
	keyRequestSource = "id_server"
)

// enrolledKey is the key the device was enrolled with, nil without one.
func (s *Server) enrolledKey(id string) ([]byte, error) {
	stored, err := s.db.GetConfig(enrolledKeyConfigPrefix + id)
	if err != nil {
		return nil, fmt.Errorf("load the enrolled key: %w", err)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(stored))
	if err != nil || len(key) != maxRegisterPkKey {
		return nil, nil
	}
	return key, nil
}

// isFirstKey reports whether pk becomes the first key of device: the one the
// device was enrolled with, or for the temporary device of a quick support
// session the one its app registers during the session. The session is noted
// before the app registers here. A device of CDAP or MeshCentral has no first
// key.
func (s *Server) isFirstKey(device *db.Peer, enrolled, uuid, pk []byte) (bool, error) {
	if ofAGateway(device.DeviceType) {
		return false, nil
	}
	if len(enrolled) > 0 {
		return bytes.Equal(enrolled, pk), nil
	}
	if device.DeviceType != quickSupportDeviceType || len(pk) != maxRegisterPkKey ||
		device.UUID == "" || !peerUUIDEqual(peerUUIDFromDB(device.UUID), uuid) {
		return false, nil
	}
	session, err := s.db.GetConfig(quickSupportDevicePrefix + device.ID)
	return err == nil && session != "", err
}

// refuseFirstKey notes a key that is not the device's first one (isFirstKey).
// It waits for an administrator when the device has no enrolled key, or when
// it came with the device's uuid: the computer was reset or installed anew
// (a RegisterPk with another uuid is refused before). A device of CDAP or
// MeshCentral never registers a key here, so none waits for it.
func (s *Server) refuseFirstKey(device *db.Peer, enrolled, pk []byte, addr string) {
	host := clientaddr.Host(addr)
	log.Printf("[signal] The key of %s from %s is not one it was enrolled or approved with", device.ID, host)
	s.securityEvent(events.SecurityKeyMismatch, host, device.ID, "first_key_unapproved")
	s.auditRefusal(audit.ActionPeerRegistrationRejected, host, device.ID, map[string]string{
		"reason": "first_key_unapproved",
		"stage":  "register_pk",
	})
	if len(pk) != maxRegisterPkKey || !registersKeys(device.DeviceType) {
		return
	}
	s.refuseKey(device.ID, addr)
	if len(enrolled) == 0 || device.UUID != "" {
		s.requestKey(device, pk, host)
	}
}

// requestKey puts a key the server refuses up for an administrator, unless
// another one waits already. It names the address the key came from and leaves
// the name and system empty.
func (s *Server) requestKey(device *db.Peer, pk []byte, host string) {
	if len(pk) != maxRegisterPkKey || !registersKeys(device.DeviceType) {
		return
	}
	key := keyRequestConfigPrefix + device.ID
	if waiting, err := s.db.GetConfig(key); err != nil || waiting != "" {
		return
	}
	// The fields of api deviceKeyRequest
	request, err := json.Marshal(map[string]string{
		"public_key": base64.StdEncoding.EncodeToString(pk), "hostname": "", "platform": "", "version": "",
		"ip": host, "requested_at": httpx.ISOTime(time.Now()), "source": keyRequestSource,
	})
	if err != nil {
		return
	}
	if err := s.db.SetConfig(key, string(request)); err != nil {
		log.Printf("[signal] Failed to note the waiting key of %s: %v", device.ID, err)
	}
}

// dropRequestedKey takes back a key the ID server put up for the device
// (requestKey), once it registers with a key the server takes. One that came
// with a join stays, and so does one from the address unlessFrom ("" for none).
func (s *Server) dropRequestedKey(id, unlessFrom string) {
	key := keyRequestConfigPrefix + id
	raw, err := s.db.GetConfig(key)
	if err != nil || raw == "" {
		return
	}
	var request struct {
		Source string `json:"source"`
		IP     string `json:"ip"`
	}
	if json.Unmarshal([]byte(raw), &request) != nil || request.Source != keyRequestSource ||
		unlessFrom != "" && sameHost(request.IP, unlessFrom) {
		return
	}
	if err := s.db.DeleteConfig(key); err != nil {
		log.Printf("[signal] Failed to forget the waiting key of %s: %v", id, err)
	}
}

// deviceIsBack takes back the key that waits for a device whose first
// heartbeat puts it back into memory, with a stored key the server doesn't
// refuse. A key from the heartbeat's own address can be the device's, reset or
// installed anew: the server asks for the key with its answer, and the
// registration decides.
func (s *Server) deviceIsBack(stored *db.Peer, host string) {
	if stored != nil && len(stored.PK) > 0 {
		s.dropRequestedKey(stored.ID, host)
	}
}

// onlineWithKey reports whether the device is online with the key pk. Asked
// after refuseKey, which can end that.
func (s *Server) onlineWithKey(id string, pk []byte) bool {
	live := s.peers.Get(id)
	return live != nil && live.Reachable(config.RegTimeout) && bytes.Equal(live.PK, pk)
}

// ofAGateway reports whether devices of the type come in through the CDAP
// gateway (cdap allowedDeviceTypes) or MeshCentral, and never register a key
// at the ID server.
func ofAGateway(deviceType string) bool {
	switch deviceType {
	case "mesh_agent", "scada", "iot", "os_agent", "network", "camera", "desktop", "custom":
		return true
	}
	return false
}

// registersKeys reports whether a refused key of a device of the type can
// wait for an administrator: not for a gateway's, nor for a quick support
// session's temporary device.
func registersKeys(deviceType string) bool {
	return !ofAGateway(deviceType) && deviceType != quickSupportDeviceType
}
