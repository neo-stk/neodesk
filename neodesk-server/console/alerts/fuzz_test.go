package alerts

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
)

// FuzzDeviceList runs the offline sweep over any device list the API
// could hand out.
func FuzzDeviceList(f *testing.F) {
	for _, seed := range []string{
		`[{"id":"dev-1","online":false,"last_online":"2026-11-09T10:00:00Z"}]`,
		`[{"id":"a","online":true,"last_online":"2026-11-09T10:00:00Z"},{"id":"b","banned":1,"last_online":"2026-11-09T10:00:00Z"},{"id":"c","soft_deleted":"x","last_online":"2026-11-09"}]`,
		`[null,0,"x",[],{},{"id":""},{"id":0},{"id":123,"last_online":1700000000000},{"id":true,"last_online":"Nov 9 2026"}]`,
		`[{"id":"t","remote_target":true,"last_online":"2026-11-09T10:00:00Z"},{"id":"z","last_online":"0001-01-01T00:00:00Z"}]`,
		`[{"id":["a"],"last_online":"2026-11-09T10:00:00Z"},{"id":{"toString":1},"last_online":"2026-11-09T10:00:00Z"},{"id":"o","last_online":{"toString":1}}]`,
		`[{"id":"n","online":null,"banned":0,"soft_deleted":"","remote_target":[],"last_online":["2026-11-09T10:00:00Z"]}]`,
		`{"not":"a list"}`, `[{"id":"f","last_online":"2026-11-09T12:00:01Z"}]`, `[{"id":"e","last_online":"2026-11-09T11:59:59.001Z"}]`,
	} {
		f.Add(seed, int64(1794225600000))
	}
	f.Fuzz(func(t *testing.T, list string, nowMs int64) {
		parsed, err := goapi.Parse([]byte(list))
		if err != nil {
			return
		}
		items, isList := parsed.([]any)
		if !isList {
			return
		}
		if nowMs > 8.64e15 || nowMs < -8.64e15 {
			return
		}
		devices := make([]*goapi.Object, len(items))
		for i, item := range items {
			devices[i], _ = item.(*goapi.Object)
		}
		mem := &memStore{t: t, c: &memCase{Rules: []map[string]string{{"id": "1", "name": `"Rule"`, "condition_op": `"gte"`, "condition_value": "0", "notify_emails": `""`}}}}
		logs := &logLines{}
		engine := New(Options{Logger: logs, Location: time.UTC, Devices: listOf(devices)})
		engine.store = mem
		err = engine.PeriodicCheckAt(context.Background(), time.UnixMilli(nowMs))
		engine.Wait()
		if err != nil {
			t.Fatalf("%s: %v", list, err)
		}

		// What the sweep has to have looked at, read off the list again
		var want [][3]string
		for _, d := range devices {
			if d == nil {
				continue
			}
			flagged := false
			for _, flag := range []string{"online", "banned", "soft_deleted", "remote_target"} {
				switch v := d.Get(flag).(type) {
				case nil:
				case bool:
					flagged = flagged || v
				case float64:
					flagged = flagged || (v != 0 && !math.IsNaN(v))
				case string:
					flagged = flagged || v != ""
				default:
					flagged = true
				}
			}
			var id jsbind.Value
			switch v := d.Get("id").(type) {
			case string:
				id = jsbind.String(v)
			case float64:
				id = jsbind.Number(v)
			case bool:
				id = jsbind.Bool(v)
			case nil:
				continue
			default:
				id = jsbind.Undefined // a list or an object
			}
			if flagged || (!id.IsUndefined() && !id.Truthy()) {
				continue
			}
			last, ok := httpx.ParseStoredTime(d.Str("last_online"))
			// A time before 1970 is never seen (BUGS AE1)
			if !ok || last.UnixMilli() < 0 {
				continue
			}
			secs := math.Floor(float64(nowMs-last.UnixMilli()) / 1000)
			if secs <= 0 || id.IsUndefined() {
				continue
			}
			want = append(want, [3]string{"1", dumpBind(id), dumpBind(jsbind.Number(math.Max(secs, DefaultCooldownSecs)))})
		}
		if len(mem.recent) != len(want) {
			t.Fatalf("%s at %d: checked %q, want %q", list, nowMs, mem.recent, want)
		}
		for i := range want {
			if mem.recent[i] != want[i] {
				t.Fatalf("%s at %d: checked %q, want %q", list, nowMs, mem.recent, want)
			}
		}
		if len(mem.created) != len(want) {
			t.Fatalf("%s: %d alerts for %d devices", list, len(mem.created), len(want))
		}
	})
}
