package cdap

import (
	"testing"
)

func TestNeoDeskDesktopManifestCapabilitiesAreAccepted(t *testing.T) {
	manifest := &Manifest{
		ManifestVersion: "1.0",
		Device: ManifestDevice{
			Name: "NeoDesk Desktop",
			Type: "desktop",
		},
		Capabilities: []string{
			"remote_desktop",
			"keyboard_input",
			"mouse_input",
			"multi_monitor",
			"unattended_access",
			"clipboard",
			"file_transfer",
			"audio",
		},
	}

	if err := ValidateManifest(manifest); err != nil {
		t.Fatalf("NeoDesk Desktop capability contract rejected: %v", err)
	}
}

func TestNormalizeDesktopFpsMode(t *testing.T) {
	tests := map[string]string{
		"30":          "30",
		"60":          "60",
		"adaptive":    "adaptive",
		"unsupported": "30",
		"":            "30",
	}
	for input, expected := range tests {
		if got := normalizeDesktopFpsMode(input); got != expected {
			t.Errorf("normalizeDesktopFpsMode(%q) = %q, want %q", input, got, expected)
		}
	}
}
