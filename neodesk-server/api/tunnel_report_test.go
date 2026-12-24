package api

import "testing"

func TestOnlyASealedReportSaysWhereATunnelLeads(t *testing.T) {
	for _, c := range []struct {
		name        string
		sealed      bool
		kind        int
		body        map[string]any
		target      string
		connections int64 // -1 for none
	}{
		{"let in", true, 2, map[string]any{"target": "127.0.0.1:3389"}, "127.0.0.1:3389", -1},
		{"closed", true, 0, map[string]any{"action": "close", "connections": 12.0}, "", 12},
		{"closed unused", true, 0, map[string]any{"action": "close", "connections": 0.0}, "", 0},
		{"unsealed", false, 2, map[string]any{"target": "127.0.0.1:3389", "connections": 12.0}, "", -1},
		{"another kind", true, 1, map[string]any{"target": "127.0.0.1:3389"}, "", -1},
		{"an older app", true, 2, map[string]any{}, "", -1},
		{"no number", true, 0, map[string]any{"connections": "12"}, "", -1},
		{"not whole", true, 0, map[string]any{"connections": 1.5}, "", -1},
		{"negative", true, 0, map[string]any{"connections": -1.0}, "", -1},
	} {
		target, connections := tunnelReport(c.sealed, c.kind, c.body)
		got := int64(-1)
		if connections != nil {
			got = *connections
		}
		if target != c.target || got != c.connections {
			t.Errorf("%s: %q and %d, want %q and %d", c.name, target, got, c.target, c.connections)
		}
	}
}
