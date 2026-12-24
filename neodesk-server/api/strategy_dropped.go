package api

import (
	"encoding/json"
	"log"
	"maps"
	"slices"
)

// A stock RustDesk client changes only the options an answer names and
// removes one that comes with an empty value. An answer without the options
// of a strategy that no longer applies would leave them on the client for
// good (#1261); NeoDesk's own apps reset them by themselves. So the server
// keeps which options it last sent to a stock client, and sends the ones no
// strategy sets any more once more, empty. The client then goes back to its
// own default.

// strategySentPrefix is the server_config key of the options last sent to a
// device, a JSON list; it goes with the device (db/hard_delete.go).
const strategySentPrefix = "strategy_sent_"

// stockHeartbeat reports whether a heartbeat is a stock RustDesk client's:
// it has the version number every one of them carries and none of what
// NeoDesk's apps send.
func stockHeartbeat(body clientHeartbeatRequest) bool {
	return len(body.Ver) > 0 && string(body.Ver) != "null" && body.ProductSKU == "" && body.TelemetrySchema == 0 &&
		len(body.Capabilities) == 0 && body.ConnMode == "" && len(body.TelemetryEnvelope) == 0 && len(body.NeoDeskEnvelope) == 0
}

// droppedStrategyOptions returns the options a stock client got from a
// strategy that none sets now, and keeps the ones it gets now. locked are
// the options the branding sets: they stay whatever the strategies say.
func (s *Server) droppedStrategyOptions(deviceID string, strategy, locked map[string]string) []string {
	key := strategySentPrefix + deviceID
	stored, err := s.db.GetConfig(key)
	if err != nil {
		log.Printf("[api] strategy options sent to %s: %v", deviceID, err)
		return nil
	}
	var before []string
	if stored != "" {
		if err := json.Unmarshal([]byte(stored), &before); err != nil {
			log.Printf("[api] strategy options sent to %s: %v", deviceID, err)
		}
	}
	now := slices.Sorted(maps.Keys(strategy))
	now = slices.DeleteFunc(now, func(option string) bool {
		_, allowed := rustDeskStrategyOptionKeys[option]
		return !allowed || option == optionAuditFile || option == optionAuditFileNames
	})
	if slices.Equal(before, now) {
		return nil
	}
	value, err := json.Marshal(now)
	if err != nil {
		return nil
	}
	if err := s.db.SetConfig(key, string(value)); err != nil {
		// Told again with the next heartbeat
		log.Printf("[api] strategy options sent to %s: %v", deviceID, err)
	}
	return slices.DeleteFunc(before, func(option string) bool {
		_, set := strategy[option]
		_, lockedNow := locked[option]
		return set || lockedNow
	})
}
