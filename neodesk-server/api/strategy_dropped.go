package api

import (
	"encoding/json"
	"log"
	"slices"
	"time"
)

// A stock RustDesk client changes only the options an answer names and
// removes one that comes with an empty value. An answer without the options
// of a strategy that no longer applies would leave them on the client for
// good (#1261); NeoDesk's own apps reset them by themselves. So the server
// keeps which options it sent to a stock client, and sends the ones no
// strategy sets any more with an empty value. The client then goes back to
// its own default.
//
// An answer can get lost. The client sends the modified_at of the last
// answer it took with every heartbeat, whatever the value is. An answer with
// empty options has one of its own, and the options go out with every answer
// until a heartbeat carries it.

// strategySentPrefix is the server_config key of what a stock client got
// (sentStrategy as JSON); it goes with the device (db/hard_delete.go).
const strategySentPrefix = "strategy_sent_"

// sentStrategy is what the server keeps of the strategy options a stock
// client got.
type sentStrategy struct {
	// Options are the ones it got last, sorted.
	Options []string `json:"options"`
	// Dropped are the ones it still has to remove, sorted.
	Dropped []string `json:"dropped,omitempty"`
	// ModifiedAt marks the answers that name Dropped; 0 without any.
	ModifiedAt int64 `json:"modified_at,omitempty"`
}

// stockHeartbeat reports whether a heartbeat is a stock RustDesk client's:
// it has the version number every one of them carries and none of what
// NeoDesk's apps send.
func stockHeartbeat(body clientHeartbeatRequest) bool {
	return len(body.Ver) > 0 && string(body.Ver) != "null" && body.ProductSKU == "" && body.TelemetrySchema == 0 &&
		len(body.Capabilities) == 0 && body.ConnMode == "" && len(body.TelemetryEnvelope) == 0 && len(body.NeoDeskEnvelope) == 0
}

// droppedStrategyOptions returns the options a stock client got from a
// strategy, that none sets now and that it hasn't removed yet, with the
// modified_at of the answer that names them. seen is the modified_at of the
// client's heartbeat. locked are the options the branding sets: they stay
// whatever the strategies say.
func (s *Server) droppedStrategyOptions(deviceID string, seen int64, strategy, locked map[string]string) ([]string, int64) {
	key := strategySentPrefix + deviceID
	stored, err := s.db.GetConfig(key)
	if err != nil {
		log.Printf("[api] strategy options sent to %s: %v", deviceID, err)
		return nil, 0
	}
	var before sentStrategy
	if stored != "" {
		if err := json.Unmarshal([]byte(stored), &before); err != nil {
			log.Printf("[api] strategy options sent to %s: %v", deviceID, err)
		}
	}
	now := sentStrategy{ModifiedAt: before.ModifiedAt}
	for option := range strategy {
		if _, allowed := rustDeskStrategyOptionKeys[option]; allowed && option != optionAuditFile && option != optionAuditFileNames {
			now.Options = append(now.Options, option)
		}
	}
	slices.Sort(now.Options)
	stays := func(option string) bool {
		_, set := strategy[option]
		_, lockedNow := locked[option]
		return set || lockedNow
	}
	if before.ModifiedAt == 0 || seen != before.ModifiedAt {
		now.Dropped = slices.DeleteFunc(slices.Clone(before.Dropped), stays)
	}
	for _, option := range before.Options {
		if !stays(option) && !slices.Contains(now.Dropped, option) {
			now.Dropped = append(now.Dropped, option)
			// Another answer than the ones before: they didn't name it
			now.ModifiedAt = 0
		}
	}
	slices.Sort(now.Dropped)
	switch {
	case len(now.Dropped) == 0:
		now.ModifiedAt = 0
	case now.ModifiedAt == 0:
		now.ModifiedAt = max(time.Now().UnixMilli(), before.ModifiedAt+1, seen+1)
	}
	if now.ModifiedAt != before.ModifiedAt || !slices.Equal(now.Options, before.Options) || !slices.Equal(now.Dropped, before.Dropped) {
		value, err := json.Marshal(now)
		if err == nil {
			err = s.db.SetConfig(key, string(value))
		}
		if err != nil {
			// The next heartbeat finds the same difference
			log.Printf("[api] strategy options sent to %s: %v", deviceID, err)
		}
	}
	return now.Dropped, now.ModifiedAt
}
