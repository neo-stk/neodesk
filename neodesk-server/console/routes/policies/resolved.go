package policies

import (
	"context"
	"net/http"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
)

// sessionFeatures are the features group's settings the NeoDesk apps
// apply to every remote session (neodesk-client, Desktop 1.6.0-rc.2 and
// Companion 0.0.15): what is off is off for the operator whatever the
// device's own settings or the operator's account say. Stock RustDesk
// apps don't read the device policy and apply none of them.
var sessionFeatures = []string{"allow_audio", "allow_clipboard", "allow_file_transfer", "allow_printing", "allow_recording"}

// desktopAppApplies are the settings, per group, that the full NeoDesk
// desktop app applies from GET /api/nd/device-policy: session approval
// and the accounts that may connect without asking since
// neodesk-client#39, the session features and the allowed IP ranges
// since Desktop 1.6.0-rc.2, the blocked ones since Desktop 1.7.1. It
// reads the policy only when it's enrolled with a device token and talks
// to the API over HTTPS. The update settings reach it with its heartbeat
// as the options allow-auto-update and update-channel
// (api.policyOptions, neodesk-client#147), Share idle time with the server
// as telemetry-idle-enabled when the app knows it (neodesk-client#567). It applies no other
// setting.
var desktopAppApplies = map[string][]string{
	"connection": {"mode"},
	"features":   sessionFeatures,
	"security":   {"allowed_operators", "share_idle_time"},
	"network":    {"ip_allowlist", "ip_blocklist"},
	"update":     {"auto_update", "channel"},
}

// companionApplies are the settings, per group, that NeoDesk Companion
// (installed with its MSI) applies from GET
// /api/nd/device-policy: session approval and whether people at the
// computer can remove the app since neodesk-client#28, the accounts
// that may connect without asking (A279), which the server's caller check
// applies too, the session features and the allowed IP ranges since
// Companion 0.0.15, and the blocked ones since Companion 1.7.1. Terminal and
// files on a Mac while nobody is signed in are up to the server's shell
// check, which the Companion there asks. It checks
// every five minutes. An installed Companion also takes Install updates
// automatically as allow-auto-update with its heartbeat; it updates to
// the version its server offers, so the update channel means nothing to
// it, and Share idle time with the server the same way as Desktop. It
// applies no other setting.
var companionApplies = map[string][]string{
	"connection": {"mode"},
	"features":   sessionFeatures,
	"security":   {"allow_shell_signed_out", "allow_uninstall", "allowed_operators", "share_idle_time"},
	"network":    {"ip_allowlist", "ip_blocklist"},
	"update":     {"auto_update"},
}

// headlessApplies are the settings, per group, that NeoDesk on a server
// without a desktop applies together with the server's shell check
// (A281): whether its shell opens, how a caller gets in, and whether file
// sessions are allowed; as NeoDesk Desktop does, the allowed and the
// blocked IP ranges; and whether it updates itself, which it gets with its
// heartbeat as allow-headless-auto-update (api.policyOptions).
var headlessApplies = map[string][]string{
	"features": {"allow_file_transfer"},
	"security": {"allow_shell", "auto_update_headless", "shell_login"},
	"network":  {"ip_allowlist", "ip_blocklist"},
}

// serverApplies are the settings, per group, the server applies itself
// (package policy, signal routing, with a cache of a minute): the device
// app has nothing to do for them. IP ranges are the devices'
// to apply: only the device sees the address of the computer that
// connects, also on a direct connection that never reaches the server.
// The security chip switches are the server's too (api/attestation_policy.go).
var serverApplies = map[string][]string{
	"network":  {"allowed_relay_servers", "block_direct_p2p"},
	"security": {"refuse_unverified_sessions", "require_security_chip"},
}

// chipSwitches are the security settings that say with "devices" how many of
// the organization's devices they are about, on or off, each with the name
// of its count in GET /api/org/{id}/policy/lockout.
var chipSwitches = map[string]string{
	"refuse_unverified_sessions": "unverified_devices",
	"require_security_chip":      "chipless_devices",
}

// serverSetting is a server-wide setting a policy field falls back to: the
// translation key of its name and where in the console it is set.
type serverSetting struct {
	LabelKey string `json:"label_key"`
	Href     string `json:"href"`
}

// connectionStrategy is Settings > Server > General, connection strategy (the
// section connection-mode-section of web-ui/src/lib/settings/search-index.ts).
var connectionStrategy = serverSetting{LabelKey: "settings.connection_mode_title", Href: "/settings#connection-mode-section"}

// resolved answers GET /api/panel/policies/{orgId}/resolved: for each
// policy group whether anything is stored, who applies it and when, and
// for each of its settings (api.PolicyFields) the stored value and where
// the value in force comes from:
//
//	{<group>: {set, applied_by: "server"|"device"|"server_and_device",
//	  device_app_applies, desktop_app_applies: [<field>...],
//	  receiver_applies: [<field>...], headless_applies: [<field>...],
//	  server_applies: [<field>...],
//	  timing: "server_minute"|"device_next_check"|"server_minute_and_device_next_check",
//	  fields: {<field>: {value, source: "organization"|"server"|"none",
//	    server_value?, server_setting?: {label_key, href}, devices?}}}}
//
// desktop_app_applies names the group's settings NeoDesk Desktop
// applies (desktopAppApplies), receiver_applies those NeoDesk Companion
// applies (companionApplies), server_applies those the server applies
// itself (serverApplies), [] for none. applied_by and timing say the
// same for the group: "server" when the server applies every setting,
// "device" when it applies none, both otherwise (the network group, whose
// IP ranges the devices apply). device_app_applies is whether
// the desktop app applies every setting of the group, for consoles that
// read only that. "none" is a setting without a rule:
// each device keeps its own. Only
// block_direct_p2p has a server-wide setting, the connection strategy:
// with "Always through the relay" no connection goes direct. devices is on
// the chipSwitches only: how many devices of the organization fall short of
// the switch now, null when that can't be read.
func (h *handlers) resolved(w http.ResponseWriter, r *http.Request) {
	path, err := policyPath(r, "")
	if err != nil {
		refuse(w, r, err)
		return
	}
	stored := goapi.NewObject()
	resp, err := h.api.Request(r.Context(), http.MethodGet, path)
	if err == nil {
		if o, isObject := resp.Data().(*goapi.Object); isObject {
			stored = o
		}
	} else if status, data := goapipath.FailureOf(err, "Go server unreachable"); status != http.StatusNotFound {
		goapipath.WriteJSON(w, r, status, data)
		return
	}
	relayOnly := h.relayOnly(r.Context())
	var lockout *goapi.Object
	if resp, err := h.api.Request(r.Context(), http.MethodGet, path+"/lockout"); err == nil {
		lockout, _ = resp.Data().(*goapi.Object)
	} else {
		h.log.Warn("The devices without a proven security chip can't be counted:", err)
	}
	out := goapi.NewObject()
	for _, group := range api.PolicyFields() {
		values, _ := stored.Get(group.Group).(*goapi.Object)
		desktop, companion := names(desktopAppApplies[group.Group]), names(companionApplies[group.Group])
		headless, server := names(headlessApplies[group.Group]), names(serverApplies[group.Group])
		appliedBy, timing := "device", "device_next_check"
		switch {
		case len(server) == len(group.Fields):
			appliedBy, timing = "server", "server_minute"
		case len(server) > 0:
			appliedBy, timing = "server_and_device", "server_minute_and_device_next_check"
		}
		whole := len(group.Fields) > 0 && len(desktop) == len(group.Fields)
		fields := goapi.NewObject()
		for _, name := range group.Fields {
			field := goapi.NewObject("value", nil, "source", "none")
			if values.Has(name) {
				field.Set("value", values.Get(name)).Set("source", "organization")
			}
			if group.Group == "network" && name == "block_direct_p2p" {
				if !values.Has(name) {
					field.Set("source", "server")
				}
				field.Set("server_value", relayOnly).Set("server_setting", connectionStrategy)
			}
			if count := chipSwitches[name]; group.Group == "security" && count != "" {
				field.Set("devices", lockout.Get(count))
			}
			fields.Set(name, field)
		}
		out.Set(group.Group, goapi.NewObject(
			"set", values.Len() > 0,
			"applied_by", appliedBy,
			"device_app_applies", whole,
			"desktop_app_applies", desktop,
			"receiver_applies", companion,
			"headless_applies", headless,
			"server_applies", server,
			"timing", timing,
			"fields", fields,
		))
	}
	goapipath.WriteJSON(w, r, http.StatusOK, out)
}

// names is a list of setting names as JSON values, [] for none.
func names(list []string) []any {
	out := []any{}
	for _, name := range list {
		out = append(out, name)
	}
	return out
}

// relayOnly is the server's connection strategy as true for "Always
// through the relay": what the running server reports, else the saved
// setting, else nil when neither can be read.
func (h *handlers) relayOnly(ctx context.Context) any {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if always, isBool := goapi.Dig(h.api.GetHealth(ctx), "connection", "always_use_relay").(bool); isBool {
		return always
	}
	if h.info == nil {
		return nil
	}
	saved, err := h.info.GetConnectionMode(ctx)
	if err != nil {
		return nil
	}
	return saved.Mode == serverinfo.ModeRelayOnly
}

// clear answers DELETE /api/panel/policies/{orgId}/{category}: the group
// is stored empty, so none of its settings has a rule any more.
func (h *handlers) clear(suffix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		path, err := policyPath(r, suffix)
		if err != nil {
			refuse(w, r, err)
			return
		}
		h.proxy(w, r, http.MethodPut, path, false, goapipath.Body(goapi.NewObject()))
	}
}
