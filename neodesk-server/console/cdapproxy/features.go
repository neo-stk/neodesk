package cdapproxy

import (
	"context"
	"encoding/json"
	"slices"
	"sync/atomic"
)

// The account's client features (the switches of the access sheet) apply
// to the device's sockets: a channel that needs a feature the account may
// not use is refused (Channel.Feature), and the desktop drops what the
// account may not do. The desktop's messages are JSON with a type, which
// the API server reads with encoding/json too, so both see the same type.

// everyFeature is what an account may not use when its features cannot be
// looked up.
var everyFeature = []string{"remote_control", "file_transfer", "clipboard", "audio", "tunnel", "terminal", "reboot", "privacy_mode"}

// featuresOff returns the client features the account may not use; every
// feature when the lookup fails.
func (p *Proxy) featuresOff(ctx context.Context, userID int64) []string {
	if p.opts.FeaturesOff == nil {
		return nil
	}
	off, err := p.opts.FeaturesOff(ctx, userID)
	if err != nil {
		logf("WARN: [CDAP] client features of user %d: %v; every feature is off for this socket", userID, err)
		return everyFeature
	}
	return off
}

// featureSet is the client features the account of an open socket may not
// use, as the last check found them.
type featureSet struct{ off atomic.Pointer[[]string] }

func (f *featureSet) store(off []string) { f.off.Store(&off) }

func (f *featureSet) load() []string { return *f.off.Load() }

// desktopToDevice are the messages of the browser's desktop the API server
// knows (api handleCDAPDesktop) with the feature each needs: input and the
// controls that act on the device need remote control, the clipboard the
// clipboard, a restart the remote reboot, and privacy mode its own. ""
// needs none: the session's own messages, the picture's settings and the
// first message, which has no type.
var desktopToDevice = map[string]string{
	"input":              "remote_control",
	"block_input":        "remote_control",
	"lock_screen":        "remote_control",
	"lock_after_session": "remote_control",
	"disable_clipboard":  "remote_control",
	"clipboard_set":      "clipboard",
	"restart_device":     "reboot",
	"privacy_mode":       "privacy_mode",

	"":                 "",
	"presence_ping":    "",
	"resize":           "",
	"quality_report":   "",
	"quality_set":      "",
	"codec_offer":      "",
	"key_exchange":     "",
	"keyframe_request": "",
	"monitor_select":   "",
	"show_cursor":      "",
	"close":            "",
}

// desktopToBrowser are the device's messages that need a feature: the
// device's clipboard needs the clipboard.
var desktopToBrowser = map[string]string{
	"clipboard_update": "clipboard",
}

// desktopFilters returns the filters of a desktop socket for the features
// off answers now: each drops the messages whose type needs one of them. Toward
// the device that is text and binary messages alike, since the API server
// reads both kinds as JSON, and a type desktopToDevice doesn't list is
// dropped too; toward the browser only text, its binary messages are the
// screen. With no feature off everything passes.
func desktopFilters(features func() []string) (toDevice, toBrowser func(binary bool, data []byte) bool) {
	allowed := func(needs map[string]string, data []byte, unlisted bool) bool {
		off := features()
		if len(off) == 0 {
			return true
		}
		var msg struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(data, &msg) != nil {
			return true
		}
		feature, ok := needs[msg.Type]
		if !ok {
			return unlisted
		}
		return !slices.Contains(off, feature)
	}
	toDevice = func(_ bool, data []byte) bool { return allowed(desktopToDevice, data, false) }
	toBrowser = func(binary bool, data []byte) bool { return binary || allowed(desktopToBrowser, data, true) }
	return toDevice, toBrowser
}
