package rustdeskapi

import (
	"math"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
)

func TestSanitize(t *testing.T) {
	for _, c := range []struct {
		in   any
		max  int
		want string
	}{
		{"plain", 32, "plain"},
		{"a\x00b\x07c\x1fd\te\nf\rg\x0bh\x0ci", 64, "abcd\te\nf\rghi"},
		{"abcdef", 3, "abc"},
		{"ab😀cd", 3, "ab�"},
		{"ab😀cd", 4, "ab😀"},
		{5.0, 32, ""},
		{nil, 32, ""},
		{[]any{"a"}, 32, ""},
	} {
		if got := sanitize(c.in, c.max); got != c.want {
			t.Errorf("sanitize(%#v, %d) = %q, want %q", c.in, c.max, got, c.want)
		}
	}
}

func TestStringOfAValue(t *testing.T) {
	obj := goapi.NewObject("a", 1.0)
	withToString := goapi.NewObject("toString", 1.0)
	for _, c := range []struct {
		in     any
		want   string
		throws bool
	}{
		{undefined{}, "undefined", false},
		{nil, "null", false},
		{true, "true", false},
		{1.5, "1.5", false},
		{1e21, "1e+21", false},
		{[]any{1.0, []any{2.0, 3.0}, nil}, "1,2,3,", false},
		{obj, "[object Object]", false},
		{withToString, "", true},
		{[]any{withToString}, "", true},
	} {
		got, err := str(c.in)
		if (err != nil) != c.throws || got != c.want {
			t.Errorf("str(%#v) = %q, %v; want %q, throws %t", c.in, got, err, c.want, c.throws)
		}
	}
}

func TestStringifyIsJSONStringify(t *testing.T) {
	v, err := goapi.Parse([]byte(`{"2":"two","1":"one","b":[-0,1e-7,1e21,0.1,123456789012345678901],"s":" é</script>\u0001\"\\"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"1\":\"one\",\"2\":\"two\",\"b\":[0,1e-7,1e+21,0.1,123456789012345680000],\"s\":\" é</script>\\u0001\\\"\\\\\"}"
	if got := stringify(v); got != want {
		t.Errorf("stringify = %s\n            want %s", got, want)
	}
}

func TestParseFloat(t *testing.T) {
	for _, c := range []struct {
		in   string
		want float64
	}{
		{"5.2", 5.2}, {"5.", 5}, {" .5x", 0.5}, {"1e3", 1000}, {"-Infinity", math.Inf(-1)}, {"x", math.NaN()},
	} {
		if got := parseFloatJS(c.in); !(got == c.want || math.IsNaN(got) && math.IsNaN(c.want)) {
			t.Errorf("parseFloat(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestParseCPU(t *testing.T) {
	for _, c := range []struct {
		raw        string
		name       string
		cores, ghz float64
	}{
		{"Intel Core i7-12700K, 5.2GHz, 24/16 cores", "Intel Core i7-12700K", 24, 5.2},
		{"AMD Ryzen 9, 4GHZ, 0/12 CORES", "AMD Ryzen 9", 12, 4},
		{", 5.GHz, 8 core", ", 5.GHz, 8 core", 8, 5},
		{"x, 12GHz, 4/ cores", "x", 4, 12},
		{"Apple M2", "Apple M2", 0, 0},
		{"", "", 0, 0},
	} {
		name, cores, ghz := parseCPU(c.raw)
		if name != c.name || cores != c.cores || ghz != c.ghz {
			t.Errorf("parseCPU(%q) = %q, %v, %v; want %q, %v, %v", c.raw, name, cores, ghz, c.name, c.cores, c.ghz)
		}
	}
}

func TestPendingSecondSteps(t *testing.T) {
	s := newTFASessions(nil)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	found := func(secret any, at time.Time) bool {
		t.Helper()
		_, ok, err := s.get(secret, at)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	_ = s.add("old", tfaSession{userID: 1, createdAt: start})
	if !found("old", start) {
		t.Fatal("a pending step is not kept")
	}
	if found(5.0, start) {
		t.Error("a secret that is no text matched")
	}
	// A step is good for five minutes, also when no other sign-in comes
	// in between (BUGS RD5)
	if !found("old", start.Add(5*time.Minute)) {
		t.Error("an entry of exactly five minutes was refused")
	}
	if found("old", start.Add(5*time.Minute+time.Millisecond)) {
		t.Error("an entry older than five minutes was found")
	}
	_ = s.add("newer", tfaSession{userID: 3, createdAt: start.Add(10 * time.Minute)})
	if used, _ := s.remove("newer"); !used {
		t.Error("the first use of a secret was refused")
	}
	if found("newer", start.Add(10*time.Minute)) {
		t.Error("a used secret works again")
	}
	if used, _ := s.remove("newer"); used {
		t.Error("a secret was used up twice")
	}
}

// Two instances that share one KV: a second step started on one is
// found and used up on the other, once.
func TestPendingSecondStepsShared(t *testing.T) {
	kv := cluster.NewMemKV()
	a, b := newTFASessions(kv), newTFASessions(kv)
	now := time.Now()
	if err := a.add("s", tfaSession{userID: 4, username: "alice", clientID: "D", createdAt: now}); err != nil {
		t.Fatal(err)
	}
	got, ok, err := b.get("s", now)
	if err != nil || !ok || got.userID != 4 || got.username != "alice" || got.clientID != "D" {
		t.Fatalf("the other instance got %+v %v %v", got, ok, err)
	}
	if used, _ := b.remove("s"); !used {
		t.Fatal("the other instance could not use the secret")
	}
	if used, _ := a.remove("s"); used {
		t.Error("a secret used on one instance was used again on the other")
	}
}

func TestDeviceIDs(t *testing.T) {
	for id, want := range map[string]bool{
		"900100001": true, "a_b-C": true, "": false, "bad id": false, "a/b": false,
		"12345678901234567890123456789012": true, "123456789012345678901234567890123": false, "é": false,
	} {
		if got := isValidDeviceID(id); got != want {
			t.Errorf("isValidDeviceID(%q) = %t", id, got)
		}
	}
}

func TestSysinfoLogThrottle(t *testing.T) {
	l := &logThrottle{}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if !l.allow("a", at) || l.allow("a", at.Add(5*time.Minute)) || !l.allow("a", at.Add(5*time.Minute+time.Millisecond)) {
		t.Error("a device is logged other than once in five minutes")
	}
}
