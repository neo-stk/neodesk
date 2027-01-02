//go:build contract

package contract_test

import "github.com/neo-stk/neodesk/neodesk-server/console/contract"

// The signed-in account's own accessibility settings
// (console/routes/accessibility). These routes came with the Go console;
// their goldens were recorded from Go (CONTRACT_RECORD_NEW).
//
// Every role that may sign in reads and changes its own settings; signed
// out and pro get the sign-in refusal. Each role changes two settings,
// reads them back, sends a change the server refuses, and puts the
// defaults back, so the instance is left with every account at the
// defaults. The group's name sorts it after the groups that record the
// bootstrap (auth-basics, branding-saved-in-node, console): those find no
// saved settings, and their answers carry "accessibility": null.
func init() {
	defaults := map[string]any{
		"reduce_motion": "system", "more_contrast": "system", "underline_links": false,
		"readable_font": false, "no_single_key_shortcuts": false, "pause_live_updates": false,
	}
	contract.Group("user-accessibility",
		contract.Case{Name: "read", Path: "/api/accessibility"},
		contract.Case{Name: "change", Method: "PUT", Path: "/api/accessibility", Body: map[string]any{"more_contrast": "on", "pause_live_updates": true}},
		contract.Case{Name: "read-after-change", Path: "/api/accessibility"},
		contract.Case{Name: "refused", Method: "PUT", Path: "/api/accessibility", Body: map[string]any{"font_scale": 120}},
		contract.Case{Name: "change-without-token", Method: "PUT", Path: "/api/accessibility", Body: map[string]any{"readable_font": true}, NoCSRF: true},
		contract.Case{Name: "reset", Method: "PUT", Path: "/api/accessibility", Body: defaults},
	)
}
