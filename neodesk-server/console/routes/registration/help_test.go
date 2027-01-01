package registration

import (
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
)

// The list maps only the API server's "acknowledged" to "accepted" and
// shows every other status as it is, also one named like a member every
// JavaScript object has; the id is the API server's when it is text or a
// number (BUGS RG10).
func TestNormalizeHelpRequest(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`{"id":21,"status":"acknowledged"}`, `{"id":"21","status":"accepted"}`},
		{`{"id":"a-1","status":"resolved"}`, `{"id":"a-1","status":"resolved"}`},
		{`{"id":22,"status":"constructor"}`, `{"id":"22","status":"constructor"}`},
		{`{"id":23,"status":"__proto__"}`, `{"id":"23","status":"__proto__"}`},
		{`{"id":24}`, `{"id":"24","status":"pending"}`},
		{`{"id":{"toString":"x"},"status":"pending"}`, `{"id":"","status":"pending"}`},
		{`{"status":{"toString":1}}`, `{"id":"","status":{"toString":1}}`},
	} {
		v, err := goapi.Parse([]byte(c.in))
		if err != nil {
			t.Fatal(err)
		}
		item, err := normalizeHelpRequest(v, 0)
		if err != nil {
			t.Errorf("%s: %v", c.in, err)
			continue
		}
		got, _ := httpx.Marshal(goapi.NewObject("id", item.obj.Get("id"), "status", item.obj.Get("status")))
		if string(got) != c.want {
			t.Errorf("%s: %s, want %s", c.in, got, c.want)
		}
	}
}

// The memory of who accepted or resolved a help request keeps the newest
// names only (BUGS RG11); the audit log answers for the others.
func TestHelpActorsAreBounded(t *testing.T) {
	a := newHelpActors()
	for i := 0; i <= maxHelpActors; i++ {
		a.set("help_request_accepted:"+jsbind.NumberString(float64(i)), "op")
	}
	if _, ok := a.get("help_request_accepted:0"); ok {
		t.Error("the oldest name is still kept")
	}
	if name, ok := a.get("help_request_accepted:" + jsbind.NumberString(maxHelpActors)); !ok || name != "op" {
		t.Error("the newest name is gone")
	}
	a.set("help_request_accepted:1", "other")
	if name, _ := a.get("help_request_accepted:1"); name != "other" || len(a.names) != maxHelpActors {
		t.Errorf("a known key set again: %q, %d names", name, len(a.names))
	}
}
