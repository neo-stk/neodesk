package alerts

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestWazuhAlertInCooldownLeavesTheWriterAlone verifies that a Wazuh alert
// held back by its rule's cooldown is detected on a read connection before
// taking the console's SQLite write lock (#1128).
func TestWazuhAlertInCooldownLeavesTheWriterAlone(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	db = storetest.Prepare(t, db, storetest.GoServerFirst)
	ruleID := addRule(t, db, RuleTypeWazuh, "gte", 5, map[string]any{"cooldown_secs": 600})
	if err := SetWazuhRule(ctx, db, ruleID, WazuhRule{MinLevel: 5, Unlinked: true, BrakePerHour: DefaultBrakePerHour}); err != nil {
		t.Fatal(err)
	}
	engine := New(Options{DB: db, Logger: &logLines{}})
	first := WazuhAlert{
		RowID: 1, Feed: 1, ConnectionID: "wzc_1", Manager: "m1", AlertID: "a1",
		AgentID: "001", DeviceID: "100000001", Level: 8, RuleID: "5710", Description: "first",
	}
	if n, _, err := engine.RaiseWazuhHeld(ctx, []WazuhAlert{first}); err != nil || n != 1 {
		t.Fatalf("first raise: n=%d err=%v, want 1", n, err)
	}

	second := first
	second.RowID = 2
	second.AlertID = "a2"
	release := storetest.HoldFile(t, db)
	defer release()
	storetest.AtOnce(t, "a Wazuh alert in its cooldown", func() error {
		n, held, err := engine.RaiseWazuhHeld(ctx, []WazuhAlert{second})
		if err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("raised %d under cooldown, want 0", n)
		}
		h, ok := held[2]
		if !ok || h.RuleName == "" || h.AfterMS < 0 {
			t.Fatalf("held = %+v (ok=%v), want rule name and non-negative AfterMS", h, ok)
		}
		return nil
	})
}
