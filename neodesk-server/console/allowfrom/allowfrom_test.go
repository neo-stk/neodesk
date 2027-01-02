package allowfrom

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

func TestParse(t *testing.T) {
	entries, nets, err := Parse(" 192.0.2.10, 198.51.100.0/24\n2001:db8::/32\r\n\n::1 ")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"192.0.2.10", "198.51.100.0/24", "2001:db8::/32", "::1"}
	if len(entries) != len(want) || len(nets) != len(want) {
		t.Fatalf("entries %q, %d ranges; want %q", entries, len(nets), want)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Fatalf("entry %d = %q, want %q", i, entries[i], want[i])
		}
	}
	if got := nets[0].String(); got != "192.0.2.10/32" {
		t.Errorf("a bare IPv4 address is %s, want a range of one", got)
	}
	for _, bad := range []string{"192.0.2.300", "example.com", "10.0.0.0/33", "1.2.3.4/"} {
		_, _, err := Parse("192.0.2.1, " + bad)
		var entryErr *EntryError
		if !errors.As(err, &entryErr) || entryErr.Entry != bad {
			t.Errorf("Parse(%q) = %v, want an EntryError naming it", bad, err)
		}
	}
	if entries, _, err := Parse(" ,\n "); err != nil || len(entries) != 0 {
		t.Errorf("only separators: %q, %v; want no entries", entries, err)
	}
}

func TestRuleAllows(t *testing.T) {
	_, nets, err := Parse("192.0.2.0/24, 2001:db8::/32")
	if err != nil {
		t.Fatal(err)
	}
	rule := Rule{Source: SourceSetting, nets: nets}
	for addr, want := range map[string]bool{
		"192.0.2.77":         true,
		"::ffff:192.0.2.77":  true,
		"[2001:db8::1]":      true,
		"2001:db8::1%eth0":   true,
		"198.51.100.1":       false,
		"127.0.0.1":          false,
		"2001:db9::1":        false,
		"":                   false,
		"not an address":     false,
		"192.0.2.77:443":     false,
		"203.0.113.5, 1.2.3": false,
	} {
		if got := rule.Allows(addr); got != want {
			t.Errorf("Allows(%q) = %v, want %v", addr, got, want)
		}
	}
	if !(Rule{Source: SourceNone}).Allows("198.51.100.1") {
		t.Error("no list must let everyone in")
	}
	broken := Rule{Source: SourceEnv, EnvError: "bad"}
	if !broken.Allows("127.0.0.1") || !broken.Allows("::1") || broken.Allows("192.0.2.1") {
		t.Error("a CONSOLE_ALLOW_FROM that can't be read must let only this machine in")
	}
}

func TestListAllows(t *testing.T) {
	for _, c := range []struct {
		list, addr string
		want       bool
	}{
		{"", "198.51.100.1", true},
		{"192.0.2.0/24", "192.0.2.9", true},
		{"192.0.2.0/24", "198.51.100.1", false},
		{"192.0.2.0/24", "", false},
	} {
		got, err := ListAllows(c.list, c.addr)
		if err != nil || got != c.want {
			t.Errorf("ListAllows(%q, %q) = %v, %v; want %v", c.list, c.addr, got, err, c.want)
		}
	}
}

// The environment decides over the saved list; without it the saved list
// counts, and a save takes effect at once.
func TestServiceRule(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		env := map[string]string{}
		s := New(db, func(k string) string { return env[k] })
		rule, err := s.Rule(ctx)
		if err != nil || rule.Source != SourceNone || !rule.Allows("198.51.100.1") {
			t.Fatalf("fresh database: %+v, %v; want no list", rule, err)
		}
		if err := s.Save(ctx, "192.0.2.0/24\n2001:db8::/32"); err != nil {
			t.Fatal(err)
		}
		rule, err = s.Rule(ctx)
		if err != nil || rule.Source != SourceSetting || rule.Allows("198.51.100.1") || !rule.Allows("192.0.2.1") {
			t.Fatalf("saved list: %+v, %v", rule, err)
		}
		env[EnvVar] = "198.51.100.0/24"
		rule, err = s.Rule(ctx)
		if err != nil || rule.Source != SourceEnv || !rule.Allows("198.51.100.1") || rule.Allows("192.0.2.1") {
			t.Fatalf("CONSOLE_ALLOW_FROM must decide over the saved list: %+v, %v", rule, err)
		}
		saved, stored, err := s.Saved(ctx)
		if err != nil || !stored || len(saved) != 2 {
			t.Fatalf("the saved list stays: %q %v %v", saved, stored, err)
		}
		delete(env, EnvVar)
		if err := s.Save(ctx, ""); err != nil {
			t.Fatal(err)
		}
		if rule, _ := s.Rule(ctx); rule.Source != SourceNone {
			t.Fatalf("an empty save must let everyone in: %+v", rule)
		}
		if err := s.Save(ctx, "192.0.2.0/24, nope"); err == nil {
			t.Fatal("a list with a bad entry must not be saved")
		}
	})
}

// Another writer (the command line, another instance) takes effect once
// the cached read is over.
func TestServiceRereadsTheSavedList(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	s := New(db, nil)
	s.now = func() time.Time { return now }
	if err := s.Save(ctx, "192.0.2.0/24"); err != nil {
		t.Fatal(err)
	}
	if rule, _ := s.Rule(ctx); rule.Source != SourceSetting {
		t.Fatalf("rule %+v", rule)
	}
	if _, err := db.Exec(ctx, `UPDATE server_config SET value = '' WHERE key = ?`, SettingKey); err != nil {
		t.Fatal(err)
	}
	if rule, _ := s.Rule(ctx); rule.Source != SourceSetting {
		t.Fatalf("within the cache time the list read before counts: %+v", rule)
	}
	now = now.Add(cacheFor)
	if rule, _ := s.Rule(ctx); rule.Source != SourceNone {
		t.Fatalf("after the cache time the cleared list must count: %+v", rule)
	}
}
