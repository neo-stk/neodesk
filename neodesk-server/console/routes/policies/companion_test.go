package policies

import (
	"slices"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
)

// TestCompanionAppliesNamesRealSettings: every setting the console says the
// receiver app, the desktop app or the server applies is a setting of that
// group, named once, and none is applied by the server and a device app at
// once, so a renamed setting can't leave the console naming one that no
// longer exists.
func TestCompanionAppliesNamesRealSettings(t *testing.T) {
	fields := map[string]map[string]bool{}
	for _, group := range api.PolicyFields() {
		fields[group.Group] = map[string]bool{}
		for _, name := range group.Fields {
			fields[group.Group][name] = true
		}
	}
	byServer := map[string]bool{}
	for group, names := range serverApplies {
		for _, name := range names {
			byServer[group+"."+name] = true
		}
	}
	for app, applies := range map[string]map[string][]string{"companionApplies": companionApplies, "desktopAppApplies": desktopAppApplies, "headlessApplies": headlessApplies, "serverApplies": serverApplies} {
		for group, names := range applies {
			seen := map[string]bool{}
			for _, name := range names {
				if app != "serverApplies" && byServer[group+"."+name] {
					t.Errorf("%s: %s.%s is applied by the server, not by a device app", app, group, name)
				}
				if !fields[group][name] || seen[name] {
					t.Errorf("%s names %s.%s, which is no policy setting or named twice", app, group, name)
				}
				seen[name] = true
			}
		}
	}
}

// TestCompanionAppliesTheAllowedOperators: the receiver app and the
// server's caller check apply the organization's allowed operators to
// unattended callers (A279), so the policy page says so.
func TestCompanionAppliesTheAllowedOperators(t *testing.T) {
	found := false
	for _, name := range companionApplies["security"] {
		found = found || name == "allowed_operators"
	}
	if !found {
		t.Fatalf("companionApplies security %v, want allowed_operators among them", companionApplies["security"])
	}
}

// TestDeviceAppsApplyTheSessionFeatures: NeoDesk Desktop and NeoDesk
// Companion apply every switch of the features group and the allowed IP
// ranges, so the policy page doesn't say they wait for a client release.
func TestDeviceAppsApplyTheSessionFeatures(t *testing.T) {
	var features []string
	for _, group := range api.PolicyFields() {
		if group.Group == "features" {
			features = group.Fields
		}
	}
	for app, applies := range map[string]map[string][]string{"companionApplies": companionApplies, "desktopAppApplies": desktopAppApplies} {
		if !slices.Equal(applies["features"], features) {
			t.Errorf("%s features %v, want every feature %v", app, applies["features"], features)
		}
		if !slices.Equal(applies["network"], []string{"ip_allowlist", "ip_blocklist"}) {
			t.Errorf("%s network %v, want [ip_allowlist ip_blocklist]", app, applies["network"])
		}
	}
}
