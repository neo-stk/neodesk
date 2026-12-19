package api

import (
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestOnboardRedeemReturnsDatabaseBusyWhenLocked verifies that redeeming a
// multi-use code while SQLite stays locked returns 503 database_busy instead
// of a generic 500 store_failed (#1128).
func TestOnboardRedeemReturnsDatabaseBusyWhenLocked(t *testing.T) {
	sdb := storetest.Migrated(t)
	srv := onboardServer(storetest.GoServer(t, sdb))
	created := makeOnboardCode(t, srv, map[string]any{
		"kind": "support", "ttl_seconds": 3600, "max_uses": 2,
	})

	release := storetest.HoldFile(t, sdb)
	defer release()

	status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
		"code": created.Code, "kind": "support",
	})
	if status != http.StatusServiceUnavailable || out.Error != "database_busy" {
		t.Fatalf("redeem under lock: status=%d error=%q, want 503 database_busy", status, out.Error)
	}
}
