package db

import (
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
)

// TestBillingSessionsOfADeviceByText: a part of a device's ID or name finds
// its sessions in any case and script, on both databases.
func TestBillingSessionsOfADeviceByText(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		for id, name := range map[string]string{"DEVOLD01": "BÜRO 100%", "DEVNEW02": "Reception"} {
			if err := store.CreateBillingSession(&BillingSession{ID: "s-" + id, DeviceID: id, DeviceName: name, OperatorID: "op", Transport: "rustdesk",
				Status: "closed", BillingPhase: "included", StartedAt: httpx.TimeOf(time.Date(2026, 3, 14, 10, 0, 0, 0, time.UTC)), Currency: "EUR"}); err != nil {
				t.Fatal(err)
			}
		}
		for text, want := range map[string]string{"old01": "DEVOLD01", "büro": "DEVOLD01", "0%": "DEVOLD01", "RECEP": "DEVNEW02", "_": "", "nosuch": ""} {
			got := ""
			list, err := store.ListBillingSessions(BillingSessionFilter{Device: text, Status: "closed"})
			for _, sess := range list {
				got += sess.DeviceID
			}
			if err != nil || got != want {
				t.Errorf("%q: %q %v, want %q", text, got, err, want)
			}
		}
	})
}
