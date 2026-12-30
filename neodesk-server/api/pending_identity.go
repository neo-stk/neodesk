package api

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Which computer a waiting join request belongs to. The first registration
// under the ID says it: an app's own, with its key and uuid, or for a request
// the ID server queued the computer's key registration there (register_uuid
// and register_pk, signal notePendingRegisterPk). NeoDesk apps use one key for
// both. A later registration of that computer completes the request, and the
// approval binds what the ID server noted, so the computer comes online with
// the key it waited with.

// changePendingDevice adds what a later registration brings to the waiting
// request raw and reports whether the request changed. Fields it doesn't know
// stay. An error says that the registration doesn't belong to the request.
func changePendingDevice(raw string, req *EnrollmentRequest, clientIP string) (string, bool, error) {
	var entry pendingDeployEntry
	fields := map[string]any{}
	if json.Unmarshal([]byte(raw), &fields) == nil {
		_ = json.Unmarshal([]byte(raw), &entry)
	} else {
		fields = map[string]any{}
	}
	incoming := ""
	if req.PublicKey != "" {
		incoming, _ = canonicalizeDevicePublicKey(req.PublicKey)
	}

	if entry.UUID != "" && req.UUID != "" && entry.UUID != req.UUID {
		return "", false, fmt.Errorf("pending device UUID does not match")
	}
	if entry.PublicKey != "" && req.PublicKey != "" {
		if stored, err := canonicalizeDevicePublicKey(entry.PublicKey); err != nil || incoming != stored {
			return "", false, fmt.Errorf("pending device public key does not match")
		}
	}
	registered, _ := canonicalizeDevicePublicKey(entry.RegisterPK)
	if registered != "" && req.PublicKey != "" && incoming != registered {
		return "", false, fmt.Errorf("pending device public key does not match its registration")
	}
	sameUUID := entry.RegisterUUID != "" && req.UUID != "" && deployUUIDMatches(entry.RegisterUUID, []byte(req.UUID))
	if entry.RegisterUUID != "" && req.UUID != "" && req.PublicKey == "" && !sameUUID {
		return "", false, fmt.Errorf("pending device UUID does not match its registration")
	}
	if entry.BundleID != "" && req.BundleID != "" &&
		normalizeEnrollmentBundleID(entry.BundleID) != normalizeEnrollmentBundleID(req.BundleID) {
		return "", false, fmt.Errorf("pending device bundle ID does not match")
	}

	changed := false
	fill := func(name, current, value string) {
		if current == "" && value != "" {
			fields[name] = value
			changed = true
		}
	}
	// The name, the platform and the address follow the computer while it
	// waits, for one that names the uuid of the request, and its key when the
	// request has one. Anyone else only fills what is empty.
	same := entry.UUID != "" && entry.UUID == req.UUID && (entry.PublicKey == "" || req.PublicKey != "")
	follow := func(name, current, value string) {
		if same && value != "" && value != current {
			current = ""
		}
		fill(name, current, value)
	}
	follow("hostname", entry.Hostname, req.Hostname)
	follow("platform", entry.Platform, req.Platform)
	fill("version", entry.Version, req.Version)
	fill("device_type", entry.DeviceType, strings.TrimSpace(req.DeviceType))
	fill("bundle_id", entry.BundleID, normalizeEnrollmentBundleID(req.BundleID))
	fill("tags", entry.Tags, normalizeEnrollmentTags(req.Tags))
	follow("ip", entry.IP, clientIP)
	if registered != "" && incoming == registered {
		fill("public_key", entry.PublicKey, req.PublicKey)
	}
	if sameUUID {
		fill("uuid", entry.UUID, req.UUID)
	}
	if !changed {
		return raw, false, nil
	}
	fill("device_id", entry.DeviceID, req.DeviceID)
	data, err := json.Marshal(fields)
	return string(data), true, err
}

// approvedIdentity is the key the approval of the waiting request raw binds
// to the device for the ID server, nil when the request has none noted or the
// device has a key already. It puts the uuid of the same registration into
// pending, and leaves out a uuid and key that don't belong to it.
func (s *Server) approvedIdentity(deviceID, raw string, pending *pendingEnrollmentMeta) ([]byte, error) {
	var entry pendingDeployEntry
	if json.Unmarshal([]byte(raw), &entry) != nil || entry.RegisterUUID == "" {
		return nil, nil
	}
	own, _ := base64.StdEncoding.DecodeString(pending.PublicKey)
	registered, err := canonicalizeDevicePublicKey(entry.RegisterPK)
	if err != nil {
		// A phone's uuid is its key
		if pending.UUID != "" && !deployUUIDMatches(entry.RegisterUUID, []byte(pending.UUID)) &&
			!strings.EqualFold(entry.RegisterUUID, hex.EncodeToString(own)) {
			pending.UUID, pending.PublicKey = entry.RegisterUUID, ""
		}
		return nil, nil
	}
	existing, err := s.db.GetPeer(deviceID)
	if err != nil {
		return nil, fmt.Errorf("load device: %w", err)
	}
	if existing != nil {
		if _, err := s.loadNdMgmtPublicKey(deviceID); err == nil {
			return nil, nil
		} else if errors.Is(err, errDeviceKeyUnread) {
			return nil, err
		}
	}
	pending.UUID = entry.RegisterUUID
	return base64.StdEncoding.DecodeString(registered)
}
