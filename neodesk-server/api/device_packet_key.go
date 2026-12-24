package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log"

	"github.com/neodeskapp/neodesk/neodesk-server/crypto/devicevault"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/hybrid"
)

// The hybrid key of a device, which saved sign-ins and device passwords are
// sealed to (docs/hybrid-encryption.md, Packets for a device). The device
// names it by its hash in every verified heartbeat and sends it when the
// server asks. Without it the packets go out in format 1.

// packetKeyConfigPrefix is the server_config key with a device's hybrid key.
const packetKeyConfigPrefix = "device_packet_key_"

// packetKeyReport is packet_key of a verified heartbeat.
type packetKeyReport struct {
	Format    int    `json:"format"`
	SHA256    string `json:"sha256"`
	PublicKey string `json:"public_key"`
}

// storedPacketKey is the row: the key, and the Ed25519 key that signed the
// heartbeat it came with. Another device under the same ID has another one.
type storedPacketKey struct {
	Key    []byte `json:"key"`
	Signer []byte `json:"signer"`
}

func (s *Server) loadPacketKey(deviceID string) storedPacketKey {
	var stored storedPacketKey
	raw, err := s.db.GetConfig(packetKeyConfigPrefix + deviceID)
	if err != nil {
		log.Printf("[packets] read the key of %s: %v", deviceID, err)
		return stored
	}
	if raw != "" && json.Unmarshal([]byte(raw), &stored) != nil {
		return storedPacketKey{}
	}
	return stored
}

// notePacketKey takes what a verified heartbeat, signed by signer, says about
// the device's hybrid key, and reports whether the device should send it. The
// last heartbeat decides: a key it does not name is not used again. It writes
// only when something changes.
func (s *Server) notePacketKey(deviceID string, signer []byte, report *packetKeyReport) (wanted bool) {
	stored := s.loadPacketKey(deviceID)
	var named []byte
	if report != nil && report.Format == devicevault.PacketFormat2 {
		if sum, err := hex.DecodeString(report.SHA256); err == nil && len(sum) == sha256.Size {
			named = sum
		}
	}
	matches := func(key []byte) bool {
		sum := sha256.Sum256(key)
		return named != nil && bytes.Equal(sum[:], named)
	}
	if len(stored.Key) > 0 && matches(stored.Key) && bytes.Equal(stored.Signer, signer) {
		return false
	}
	if named != nil && len(report.PublicKey) > 0 {
		key, err := base64.StdEncoding.DecodeString(report.PublicKey)
		if err == nil && matches(key) && hybrid.CheckPublicKey(key) == nil {
			row, err := json.Marshal(storedPacketKey{Key: key, Signer: signer})
			if err == nil {
				err = s.db.SetConfig(packetKeyConfigPrefix+deviceID, string(row))
			}
			if err != nil {
				log.Printf("[packets] store the key of %s: %v", deviceID, err)
			}
			return false
		}
		// Asking again would get the same one
		log.Printf("[packets] %s sent a key that is not the one it named or no key at all", deviceID)
		named = nil
	}
	if len(stored.Key) > 0 {
		if err := s.db.DeleteConfig(packetKeyConfigPrefix + deviceID); err != nil {
			log.Printf("[packets] drop the key of %s: %v", deviceID, err)
		}
	}
	return named != nil
}

// packetKeys are the keys to seal a packet of format 2 to for the device with
// the Ed25519 key signer, false when it gets format 1.
func (s *Server) packetKeys(deviceID string, signer []byte) (devicevault.DeviceKeys, bool) {
	stored := s.loadPacketKey(deviceID)
	if len(stored.Key) == 0 || len(signer) == 0 || !bytes.Equal(stored.Signer, signer) {
		return devicevault.DeviceKeys{}, false
	}
	return devicevault.DeviceKeys{Ed25519: signer, Hybrid: stored.Key}, true
}

// sealSignin seals a sign-in for the device: in format 2 when second says that
// the viewer can hand it over and the server has the device's hybrid key, else
// in format 1. It returns the format.
func (s *Server) sealSignin(deviceKey []byte, packet devicevault.SigninPacket, second bool) (sealed []byte, format int, err error) {
	if second {
		if keys, ok := s.packetKeys(packet.DeviceID, deviceKey); ok {
			sealed, err = devicevault.SealSignin2(keys, packet)
			return sealed, devicevault.PacketFormat2, err
		}
	}
	sealed, err = devicevault.SealSignin(deviceKey, packet, nil)
	return sealed, devicevault.SigninFormat, err
}

// sealPassword is the heartbeat's device_password field for packet.
func (s *Server) sealPassword(deviceKey []byte, packet devicevault.PasswordPacket) (map[string]any, error) {
	if keys, ok := s.packetKeys(packet.DeviceID, deviceKey); ok {
		sealed, err := devicevault.SealPassword2(keys, packet)
		if err != nil {
			return nil, err
		}
		return map[string]any{"format": devicevault.PacketFormat2, "packet": base64.StdEncoding.EncodeToString(sealed)}, nil
	}
	sealed, err := devicevault.SealPassword(deviceKey, packet, nil)
	if err != nil {
		return nil, err
	}
	return map[string]any{"packet": base64.StdEncoding.EncodeToString(sealed)}, nil
}
