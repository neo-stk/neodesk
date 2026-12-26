package fleet_test

import (
	"github.com/neodeskapp/neodesk/neodesk-server/internal/noderoles"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/rolegrant"
	"path/filepath"
	"slices"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath/proxytest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/fleet"
)

// register mounts the group the way console/routes.go does.
func register(d *kit.Deps) {
	fleet.Register(d)
	fleet.Register(d.At("/api/nd"))
}

// fixes are the vectors of vectors.json whose answer a bug fix of
// BUGS.md changed on purpose (proxytest.Replay).
var fixes = slices.Concat(proxytest.Fixes("FL4",
	// An id with two dots in it is refused with 400 before any call, also
	// the device filter of the task list.
	921, 940, 960, 961, 998, 999, 1035, 1054, 1073, 1092, 1111, 1130, 1149, 1168,
	1187, 1206, 1225, 1244, 1263, 1344,
), proxytest.Fixes("FL2",
	// A filter of the lists that is no single text is refused with 400
	// before any call.
	1306, 1307, 1310, 1311, 1312, 1313, 1316, 1317, 1318, 1319, 1322, 1324, 1326, 1328,
	1342, 1368, 1369, 1370, 1450, 1570, 1571, 1680, 1722, 1723, 1774, 1996, 2030, 2256,
	2316, 2370, 2371, 2632, 2726,
), proxytest.Fixes("FL6",
	// The body goes to the API server with every member, also __proto__,
	// constructor and prototype.
	2796, 2797, 2798, 2799,
), proxytest.Fixes("#383",
	// The resources of an organization the operator is not a member of
	// are refused with 403 before any call.
	18, 25, 32, 39, 46, 53, 60, 67, 348, 349, 350, 351, 352, 353, 354, 355, 356, 357, 358,
	359, 360, 361, 362, 363, 364, 365, 366, 367, 368, 369, 370, 371, 372, 373, 374, 375,
	376, 377, 378, 379, 380, 381, 382, 383, 384, 385, 386, 387, 388, 389, 390, 391, 392,
	393, 394, 395, 396, 397, 398, 399, 400, 401, 402, 403, 404, 405, 406, 407, 408, 409,
	410, 411, 412, 413, 414, 415, 416, 417, 418, 419, 420, 421, 422, 423, 424, 425, 426,
	427, 428, 429, 430, 431, 432, 433, 434, 435, 436, 437, 438, 439, 440, 441, 442, 443,
	444, 445, 446, 447, 448, 449, 450, 451,
), proxytest.Fixes("4.0.0",
	// The lists' filters are org_id and device_id, which Node ignored;
	// orgId, also written [orgId], is refused with 400 and the new name.
	1320, 1321, 1360, 1361,
))

// TestVectors replays what routes/fleet.routes.js of the Node console
// answered and asked the API server (testdata/vectors.json).
func TestVectors(t *testing.T) {
	// Node's role table (internal/noderoles): the operator and viewer here
	// have the rights they had before the technician role was narrowed
	noderoles.Use(t)
	// The recording sends the lists' filters under their names before 4.0.0
	proxytest.ReplayRenamed(t, filepath.Join("testdata", "vectors.json"), register,
		map[string]string{"orgId": "org_id", "deviceId": "device_id"}, fixes...)
}

// TestListFiltersThatAreNoText: a filter of the task and compliance lists
// is taken only as one text; a list or an object is refused with 400
// "Invalid <param>" before any call (BUGS.md FL2).
func TestListFiltersThatAreNoText(t *testing.T) {
	// The operator here stands for an account that runs fleet tasks, which the role
	// lacks by default since the technician role got the support pages only
	rolegrant.Grant(t, "operator", "org.manage_devices")
	w := proxytest.NewWorld(t, register)
	operator := &proxytest.Account{UserID: 5}
	operator.User.Username, operator.User.Role = "e2e_operator", "operator"
	empty := &proxytest.Answer{Status: 200, Type: "application/json", Body: `{"ok":true,"items":[]}`}
	for target, want := range map[string]string{
		"/api/panel/fleet/tasks?org_id[toString]=x":             "Invalid org_id",
		"/api/panel/fleet/tasks?org_id[]=acme":                  "Invalid org_id",
		"/api/panel/fleet/tasks?org_id=a&org_id=b":              "Invalid org_id",
		"/api/panel/fleet/tasks?status[toString]=x":             "Invalid status",
		"/api/panel/fleet/tasks?status[]=a&status[]=b":          "Invalid status",
		"/api/panel/fleet/tasks?device_id[toString]=x":          "Invalid device_id",
		"/api/panel/fleet/tasks?device_id[x]=d1":                "Invalid device_id",
		"/api/panel/fleet/tasks?org_id=acme&status[x]=1":        "Invalid status",
		"/api/panel/fleet/compliance?org_id[toString]=x":        "Invalid org_id",
		"/api/panel/fleet/compliance?org_id[]=acme":             "Invalid org_id",
		"/api/nd/api/panel/fleet/compliance?org_id[][]=acme":    "Invalid org_id",
		"/api/nd/api/panel/fleet/tasks?status=x&org_id[x]=acme": "Invalid org_id",
	} {
		rec, calls := w.Do(proxytest.Request{Path: target, Session: operator}, empty)
		if rec.Code != 400 || rec.Body.String() != `{"error":"`+want+`"}` || len(calls) != 0 {
			t.Errorf("GET %s: %d %s after %+v, want 400 %s", target, rec.Code, rec.Body, calls, want)
		}
	}
	for target, sent := range map[string]string{
		"/api/panel/fleet/tasks?org_id=acme&status=done&device_id=d1": "/api/fleet/tasks?org_id=acme&status=done&device_id=d1",
		"/api/panel/fleet/tasks?org_id=&status=":                      "/api/fleet/tasks",
		"/api/panel/fleet/compliance?org_id=acme&status[]=x":          "/api/fleet/compliance?org_id=acme",
	} {
		rec, calls := w.Do(proxytest.Request{Path: target, Session: operator}, empty)
		if rec.Code != 200 || len(calls) != 1 || calls[0].URL != sent {
			t.Errorf("GET %s: %d after %+v, want a call to %s", target, rec.Code, calls, sent)
		}
	}
}

// TestListFiltersRefuseTheNamesFromBefore400: orgId and deviceId, the
// lists' filters before 4.0.0, are refused with 400 and their new name
// before any call.
func TestListFiltersRefuseTheNamesFromBefore400(t *testing.T) {
	rolegrant.Grant(t, "operator", "org.manage_devices")
	w := proxytest.NewWorld(t, register)
	operator := &proxytest.Account{UserID: 5}
	operator.User.Username, operator.User.Role = "e2e_operator", "operator"
	empty := &proxytest.Answer{Status: 200, Type: "application/json", Body: `{"ok":true,"items":[]}`}
	for target, want := range map[string]string{
		"/api/panel/fleet/tasks?orgId=acme":              "orgId is now named org_id; send org_id",
		"/api/panel/fleet/tasks?status=done&deviceId=d1": "deviceId is now named device_id; send device_id",
		"/api/panel/fleet/compliance?orgId=acme":         "orgId is now named org_id; send org_id",
	} {
		rec, calls := w.Do(proxytest.Request{Path: target, Session: operator}, empty)
		if rec.Code != 400 || rec.Body.String() != `{"success":false,"error":"`+want+`"}` || len(calls) != 0 {
			t.Errorf("GET %s: %d %s after %+v, want 400 %s", target, rec.Code, rec.Body, calls, want)
		}
	}
}
