package db

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

func TestTelemetrySnapshotsAndCommands(t *testing.T) {
	database := newTestDB(t)

	err := database.SaveTelemetrySnapshot(&TelemetrySnapshot{
		DeviceID:    "TEL123",
		Kind:        "metrics",
		SampleID:    "sample-1",
		Status:      "ok",
		Payload:     `{"cpu_percent":12.5}`,
		CollectedAt: httpx.TimeOf(time.Now()),
	})
	if err != nil {
		t.Fatalf("SaveTelemetrySnapshot: %v", err)
	}

	snapshot, err := database.GetTelemetrySnapshot("TEL123", "metrics")
	if err != nil {
		t.Fatalf("GetTelemetrySnapshot: %v", err)
	}
	if snapshot == nil || snapshot.SampleID != "sample-1" || snapshot.Status != "ok" {
		t.Fatalf("unexpected snapshot: %#v", snapshot)
	}

}

// TestCompleteTelemetryCommandOnlyForItsDevice: a result completes a command
// only when it names the device the command was queued for (RV168).
func TestCompleteTelemetryCommandOnlyForItsDevice(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		id, err := store.QueueTelemetryCommand(&TelemetryCommand{
			DeviceID:  "TELOWN01",
			Command:   "collect.metrics",
			Args:      `{}`,
			ExpiresAt: httpx.TimeOf(time.Now().Add(time.Minute)),
		})
		if err != nil {
			t.Fatal(err)
		}
		pending := func() int {
			t.Helper()
			commands, err := store.PendingTelemetryCommandsAfter("TELOWN01", 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			return len(commands)
		}
		if err := store.CompleteTelemetryCommand("TELOTHER", id, "ok", `{"status":"ok"}`); err != nil {
			t.Fatal(err)
		}
		if got := pending(); got != 1 {
			t.Fatalf("after another device's result: %d pending, want 1", got)
		}
		if err := store.CompleteTelemetryCommand("TELOWN01", id, "ok", `{"status":"ok"}`); err != nil {
			t.Fatal(err)
		}
		if got := pending(); got != 0 {
			t.Errorf("after its own device's result: %d pending, want 0", got)
		}
	})
}

// A stored time that is no time reads as unset: a snapshot whose
// collected_at holds what an old client sent still reads.
func TestTelemetrySnapshotWithAnUnreadableTimeReads(t *testing.T) {
	database := newTestDB(t)
	if err := database.SaveTelemetrySnapshot(&TelemetrySnapshot{
		DeviceID: "TEL124", Kind: "metrics", SampleID: "sample-1", Status: "ok", Payload: `{}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.db.Exec(`UPDATE device_telemetry_snapshots SET collected_at = 'last tuesday' WHERE device_id = 'TEL124'`); err != nil {
		t.Fatal(err)
	}
	snapshot, err := database.GetTelemetrySnapshot("TEL124", "metrics")
	if err != nil || snapshot == nil {
		t.Fatalf("GetTelemetrySnapshot: %v, %v", snapshot, err)
	}
	if !snapshot.CollectedAt.IsZero() || snapshot.ReceivedAt.IsZero() {
		t.Errorf("collected %v, received %v; want unset and set", snapshot.CollectedAt, snapshot.ReceivedAt)
	}
}
