//go:build contract

package contract_test

import "github.com/neo-stk/neodesk/neodesk-server/console/contract"

// Maintenance windows (console/routes/maintenance). These routes came with
// the Go console; their goldens were recorded from Go (CONTRACT_RECORD_NEW).
//
// In each role's turn the role starts a window for device 900100001 for an
// hour, reads it, lists the windows and the held devices, changes its
// note, extends it, ends it and deletes it, as far as its permissions go;
// admin deletes what is left. The refusals: no name, a device nobody
// knows, a window for the whole server without server.config, a window
// that doesn't exist.
func init() {
	window := []string{"~data.window.id", "%data.window.starts_at", "%data.window.ends_at", "%data.window.created_at",
		"%data.window.updated_at", "%data.window.run_starts_at", "%data.window.run_ends_at", "~data.window.zone"}
	list := []string{"~data.windows[*].id", "%data.windows[*].starts_at", "%data.windows[*].ends_at", "%data.windows[*].created_at",
		"%data.windows[*].updated_at", "%data.windows[*].run_starts_at", "%data.windows[*].run_ends_at", "~data.windows[*].zone",
		"~data.windows[*].created_by", "~data.windows[*].can_edit", "~data.total", "~data.server_zone"}

	contract.Group("maintenance",
		contract.Case{
			Name: "create", Method: "POST", Path: "/api/maintenance/windows",
			Body:     map[string]any{"name": "Contract patch night", "scope": "900100001", "minutes": 60, "note": "Windows updates"},
			Capture:  map[string]string{"mw": "data.window.id"},
			Volatile: append(window, "~data.window.created_by"),
		},
		contract.Case{Name: "create-no-name", Method: "POST", Path: "/api/maintenance/windows", Body: map[string]any{"scope": "900100001", "minutes": 60}},
		contract.Case{Name: "create-unknown-device", Method: "POST", Path: "/api/maintenance/windows", Body: map[string]any{"name": "Typo", "scope": "contract-no-such-device", "minutes": 60}},
		contract.Case{Name: "create-whole-server", Method: "POST", Path: "/api/maintenance/windows", Body: map[string]any{"name": "Everything", "scope": "all", "minutes": 5},
			Volatile: append(window, "~data.window.created_by"), Capture: map[string]string{"mwall": "data.window.id"}},
		contract.Case{Name: "create-weekly-bad-time", Method: "POST", Path: "/api/maintenance/windows",
			Body: map[string]any{"name": "Weekly", "scope": "900100001", "schedule": "weekly", "days": []string{"sat"}, "start_time": "25:00", "duration_minutes": 60}},
		contract.Case{Name: "get", Path: "/api/maintenance/windows/{mw}", Volatile: append(window, "~data.window.created_by", "~data.window.can_edit")},
		contract.Case{Name: "list", Path: "/api/maintenance/windows", Query: map[string][]string{"state": {"running"}}, Volatile: list},
		contract.Case{Name: "devices", Path: "/api/maintenance/devices", Query: map[string][]string{"device_id": {"900100001"}},
			Volatile: []string{"~data.devices[*].window_id", "%data.devices[*].ends_at", "~data.devices[*].window_name", "~data.all"}},
		contract.Case{Name: "update", Method: "PATCH", Path: "/api/maintenance/windows/{mw}", Body: map[string]any{"note": "Windows and driver updates"},
			Volatile: append(window, "~data.window.created_by")},
		contract.Case{Name: "extend", Method: "POST", Path: "/api/maintenance/windows/{mw}/extend", Body: map[string]any{"minutes": 30},
			Volatile: append(window, "~data.window.created_by")},
		contract.Case{Name: "end", Method: "POST", Path: "/api/maintenance/windows/{mw}/end", Body: map[string]any{},
			Volatile: append(window, "~data.window.created_by")},
		contract.Case{Name: "end-again", Method: "POST", Path: "/api/maintenance/windows/{mw}/end", Body: map[string]any{}},
		contract.Case{Name: "delete", Method: "DELETE", Path: "/api/maintenance/windows/{mw}"},
		contract.Case{Name: "cleanup", Method: "DELETE", Path: "/api/maintenance/windows/{mw}", As: "admin"},
		contract.Case{Name: "cleanup-whole-server", Method: "DELETE", Path: "/api/maintenance/windows/{mwall}", As: "admin"},
		contract.Case{Name: "unknown", Path: "/api/maintenance/windows/mw_0000000000000000"},
	)
}
