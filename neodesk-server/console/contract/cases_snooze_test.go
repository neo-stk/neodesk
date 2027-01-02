//go:build contract

package contract_test

import "github.com/neo-stk/neodesk/neodesk-server/console/contract"

// Paused and muted alert rules (console/routes/automation, snooze.go).
// These routes came with the Go console; their goldens were recorded from
// Go (CONTRACT_RECORD_NEW).
//
// Admin makes a rule first; in each role's turn the role pauses it for an
// hour, lists the snoozes, resumes it, mutes it for device 900100001 and
// unmutes it again, sets the rule's quiet hours, reads and removes them,
// as far as its permissions go. The refusals: a pause
// that ends now, a rule that doesn't exist, a mute without a device.
func init() {
	snooze := []string{"~snooze.id", "%snooze.ends_at", "%snooze.created_at", "~snooze.created_by", "~snooze.rule_id"}
	contract.Group("snooze",
		contract.Case{
			Name: "rule", Method: "POST", Path: "/api/automation/rules", As: "admin",
			Body:     map[string]any{"name": "Contract snooze rule", "condition_type": "cpu_usage", "condition_value": 95},
			Capture:  map[string]string{"rule": "rule.id"},
			Volatile: []string{"~rule.id", "%rule.created_at", "%rule.updated_at"},
		},
		contract.Case{Name: "pause", Method: "POST", Path: "/api/automation/rules/{rule}/pause", Body: map[string]any{"minutes": 60}, Volatile: snooze},
		contract.Case{Name: "pause-now", Method: "POST", Path: "/api/automation/rules/{rule}/pause", Body: map[string]any{"minutes": 0}},
		contract.Case{Name: "pause-unknown", Method: "POST", Path: "/api/automation/rules/2147483647/pause", Body: map[string]any{"minutes": 60}},
		contract.Case{Name: "list", Path: "/api/automation/snoozes",
			Volatile: []string{"~snoozes[*].id", "%snoozes[*].ends_at", "%snoozes[*].created_at", "~snoozes[*].created_by", "~snoozes[*].rule_id", "~total"}},
		contract.Case{Name: "resume", Method: "DELETE", Path: "/api/automation/rules/{rule}/pause"},
		contract.Case{Name: "resume-again", Method: "DELETE", Path: "/api/automation/rules/{rule}/pause"},
		contract.Case{Name: "mute", Method: "POST", Path: "/api/automation/rules/{rule}/mute", Body: map[string]any{"device_id": "900100001", "minutes": 60}, Volatile: snooze},
		contract.Case{Name: "mute-no-device", Method: "POST", Path: "/api/automation/rules/{rule}/mute", Body: map[string]any{"minutes": 60}},
		contract.Case{Name: "unmute", Method: "DELETE", Path: "/api/automation/rules/{rule}/mute", Query: map[string][]string{"device_id": {"900100001"}}},
		contract.Case{Name: "quiet-hours-set", Method: "PUT", Path: "/api/automation/rules/{rule}/quiet-hours",
			Body:     map[string]any{"days": []string{"fri", "sat"}, "start_time": "20:00", "end_time": "07:00", "bypass_severity": "critical"},
			Volatile: []string{"~quiet_hours.rule_id", "%quiet_hours.updated_at", "~quiet_hours.updated_by"}},
		contract.Case{Name: "quiet-hours-bad", Method: "PUT", Path: "/api/automation/rules/{rule}/quiet-hours", Body: map[string]any{"days": []string{"fri"}, "start_time": "20:00", "end_time": "20:00"}},
		contract.Case{Name: "quiet-hours", Path: "/api/automation/rules/{rule}/quiet-hours", Volatile: []string{"~quiet_hours.rule_id", "%quiet_hours.updated_at", "~quiet_hours.updated_by"}},
		contract.Case{Name: "quiet-hours-remove", Method: "DELETE", Path: "/api/automation/rules/{rule}/quiet-hours"},
		contract.Case{Name: "cleanup", Method: "DELETE", Path: "/api/automation/rules/{rule}", As: "admin"},
	)
}
