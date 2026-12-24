package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// Anyone who reaches the server can ask to be admitted, so the queue has an
// end. A computer that finds it full isn't rejected and asks again, and one
// that waits already keeps its place.
func TestTheQueueOfWaitingComputersHasAnEnd(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	cfg := config.DefaultConfig()
	cfg.EnrollmentMode = config.EnrollmentModeManaged
	srv := New(cfg, database, peer.NewMap(), nil, "test")
	srv.maxWaitingDevices = 2
	register := func(id string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.handleDeviceRegister(rec, httptest.NewRequest(http.MethodPost, "/api/devices/register",
			strings.NewReader(`{"device_id":"`+id+`","uuid":"uuid-`+id+`","hostname":"h","device_type":"neodesk"}`)))
		return rec
	}
	for _, c := range []struct {
		id   string
		want int
	}{{"100000001", http.StatusAccepted}, {"100000002", http.StatusAccepted}, {"100000003", http.StatusServiceUnavailable}, {"100000001", http.StatusAccepted}} {
		if got := register(c.id); got.Code != c.want || (c.want == http.StatusServiceUnavailable && strings.Contains(got.Body.String(), "rejected")) {
			t.Fatalf("%s: %d %s, want %d", c.id, got.Code, got.Body, c.want)
		}
	}
	if err := database.DeleteConfig(pendingDevicePrefix + "100000002"); err != nil {
		t.Fatal(err)
	}
	if got := register("100000003"); got.Code != http.StatusAccepted {
		t.Fatalf("with room again: %d %s", got.Code, got.Body)
	}
}
