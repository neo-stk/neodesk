package api

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
)

// CompanionUpdateQuery is what an installed Companion's verified heartbeat
// says about it: its id, its kind (generic or embedded), the Companion
// version it runs and, embedded, its profile.
type CompanionUpdateQuery struct {
	DeviceID       string
	Kind           string
	Version        string
	Bundle         string
	Identity       string
	Platform       string
	Arch           string
	Format         string
	Protocol       int
	FailedManifest string
}

// CompanionUpdate is the update a Companion can take: the kind, the
// version, and the path below the client API where its manifest.json,
// manifest.sig and packages are. The Companion checks all of them against
// a key compiled into it. A rollout also binds the offer to its signed
// manifest, and an authorized rollback names the exact starting version.
type CompanionUpdate struct {
	Kind     string `json:"kind"`
	Version  string `json:"version"`
	Base     string `json:"base"`
	From     string `json:"from,omitempty"`
	Digest   string `json:"manifest_sha256,omitempty"`
	Rollback bool   `json:"rollback,omitempty"`
}

// SetCompanionUpdates names who answers a Companion's heartbeat with its
// update (the console, which imports the releases and builds the
// embedded profiles); nil for nobody.
func (s *Server) SetCompanionUpdates(fn func(context.Context, CompanionUpdateQuery) *CompanionUpdate) {
	if fn == nil {
		s.companionUpdates.Store(nil)
		return
	}
	s.companionUpdates.Store(&fn)
}

// companionUpdate is the update for the heartbeat body, nil when the
// device names no kind or nobody answers.
func (s *Server) companionUpdate(ctx context.Context, deviceID string, deviceKey []byte, body clientHeartbeatRequest) *CompanionUpdate {
	kind := strings.TrimSpace(body.CompanionKind)
	if kind == "" {
		return nil
	}
	fn := s.companionUpdates.Load()
	if fn == nil {
		return nil
	}
	return (*fn)(ctx, CompanionUpdateQuery{
		DeviceID:       deviceID,
		Kind:           kind,
		Version:        strings.TrimSpace(body.CompanionVersion),
		Bundle:         strings.TrimSpace(body.CompanionBundle),
		Identity:       hex.EncodeToString(deviceKey),
		Platform:       body.CompanionPlatform,
		Arch:           body.CompanionArch,
		Format:         body.CompanionFormat,
		Protocol:       body.CompanionRolloutProtocol,
		FailedManifest: body.CompanionFailedManifest,
	})
}

// A macOS root updater asks the device process to sign this read. The
// request names a one-time response key held by root. It must not replace
// the device's ordinary response key or deliver unrelated commands.
func (s *Server) answerCompanionUpdateCheck(w http.ResponseWriter, r *http.Request, deviceID string, body clientHeartbeatRequest, opened *openedTelemetryEnvelope) {
	if opened.Reply == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "response_key_required"})
		return
	}
	payload := map[string]any{"companion_update_check": true}
	if update := s.companionUpdate(r.Context(), deviceID, opened.DevicePublicKey, body); update != nil {
		payload["companion_update"] = update
	}
	envelope, err := s.sealTelemetryResponse(deviceID, payload, *opened.Reply)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "companion_update_check_unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"neodesk_envelope": envelope})
}

// The options a NeoDesk app takes from the server for its updates (the
// client's SERVER_MANAGED_OPTIONS): whether it installs updates by itself
// (Y or N) and its update channel (stable or beta).
const (
	optionAllowAutoUpdate = "allow-auto-update"
	optionUpdateChannel   = "update-channel"
	// optionShareIdleTime is whether the usage report says how long nobody
	// used the device (Y or N); only for an app that lists CapIdleTime
	optionShareIdleTime = "telemetry-idle-enabled"
	// optionAllowHeadlessAutoUpdate is NeoDesk Headless's own switch
	// (#1340). allow-auto-update means nothing to it.
	optionAllowHeadlessAutoUpdate = "allow-headless-auto-update"
)

// CapIdleTime is listed by an app that has the switch of
// optionShareIdleTime. An older app would store the option as the person's
// own choice, which stays when the policy goes.
const CapIdleTime = "telemetry.idle_v1"

// policyOptions turns the policies of the device's organizations into those
// options: Install updates automatically into
// allow-auto-update, Update channel Stable or Beta into update-channel.
// The channel Development builds has no counterpart in the apps and is left
// out, as is a setting the policy doesn't set; the app keeps its own value
// then. Update NeoDesk Headless automatically, a setting of its own that is
// off unless every organization of the device switched it on, goes to NeoDesk
// Headless only, and Share idle time with the server to an app that knows
// it. The error is a policy that can't be read.
func (s *Server) policyOptions(deviceID string, capabilities []string) (map[string]string, error) {
	out := map[string]string{}
	if s == nil || s.db == nil {
		return out, nil
	}
	orgIDs, err := s.db.DeviceOrgIDs(deviceID)
	if err != nil || len(orgIDs) == 0 {
		return out, err
	}
	policies, err := s.policiesOfOrgs(orgIDs)
	if errors.Is(err, errPolicyUnread) {
		return nil, err
	}
	update, _ := policies["update"].(map[string]interface{})
	if auto, ok := update["auto_update"].(bool); ok {
		if auto {
			out[optionAllowAutoUpdate] = "Y"
		} else {
			out[optionAllowAutoUpdate] = "N"
		}
	}
	if channel, ok := update["channel"].(string); ok && (channel == "stable" || channel == "beta") {
		out[optionUpdateChannel] = channel
	}
	security, _ := policies["security"].(map[string]interface{})
	if share, ok := security["share_idle_time"].(bool); ok && slices.Contains(capabilities, CapIdleTime) {
		if share {
			out[optionShareIdleTime] = "Y"
		} else {
			out[optionShareIdleTime] = "N"
		}
	}
	if auto, ok := security["auto_update_headless"].(bool); ok && s.verifiedIdentity(deviceID).ProductSKU == headlessSKU {
		if auto {
			out[optionAllowHeadlessAutoUpdate] = "Y"
		} else {
			out[optionAllowHeadlessAutoUpdate] = "N"
		}
	}
	return out, nil
}

// Where the update files are, below the API: those of the installed
// Companions and those of NeoDesk Headless.
const (
	companionUpdatePrefix = "/api/companion-update/"
	headlessUpdatePrefix  = "/api/headless-update/"
)

func isUpdateFile(path string) bool {
	return strings.HasPrefix(path, companionUpdatePrefix) || strings.HasPrefix(path, headlessUpdatePrefix)
}

// SetCompanionUpdateFiles names the handler of the update files (the
// console's), which the API port serves to every caller: a Companion
// whose API address is this port takes its update from here. nil serves
// none.
func (s *Server) SetCompanionUpdateFiles(h http.Handler) {
	if h == nil {
		s.companionFiles.Store(nil)
		return
	}
	s.companionFiles.Store(&h)
}
