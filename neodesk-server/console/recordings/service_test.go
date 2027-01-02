package recordings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }

// each runs fn with a fresh service on SQLite and PostgreSQL, the folder
// in a temporary directory and a key file beside it.
func each(t *testing.T, fn func(t *testing.T, s *Service, c *clock, dir string)) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if err := Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		if err := Ensure(ctx, db); err != nil {
			t.Fatalf("a second run: %v", err)
		}
		dir := t.TempDir()
		c := &clock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
		s := New(db, Options{KeyPath: filepath.Join(dir, KeyFileName), DefaultFolder: filepath.Join(dir, "recordings"), Now: c.now})
		fn(t, s, c, dir)
	})
}

func begin(t *testing.T, s *Service, in Start) *Recording {
	t.Helper()
	if in.Source == "" {
		in.Source = "browser"
	}
	if in.Format == "" {
		in.Format = "cast"
	}
	if in.Kind == "" {
		in.Kind = KindTerminal
	}
	r, err := s.Begin(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func readAll(t *testing.T, s *Service, id string) []byte {
	t.Helper()
	r, err := s.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	rd, err := s.Open(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rd)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(data)) != r.Size || rd.Size() != r.Size {
		t.Fatalf("read %d bytes, size %d, reader %d", len(data), r.Size, rd.Size())
	}
	return data
}

// TestPiecesMakeTheFile: pieces in order make the file, a piece sent again
// changes nothing, a piece out of order is refused, and the file reads
// back from any place.
func TestPiecesMakeTheFile(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		r := begin(t, s, Start{DeviceID: "123456789", Username: "anna"})
		parts := [][]byte{[]byte("{\"version\":2}\n"), []byte("[0.5,\"o\",\"ls\\r\\n\"]\n"), []byte("[1.25,\"o\",\"a b c\\r\\n\"]\n")}
		var pos int64
		for i, p := range parts {
			c.add(time.Second)
			got, err := s.AddPiece(ctx, r, pos, p, int64(i+1)*500)
			if err != nil {
				t.Fatalf("piece %d: %v", i, err)
			}
			pos += int64(len(p))
			if got.Size != pos {
				t.Fatalf("size %d after piece %d, want %d", got.Size, i, pos)
			}
		}
		if _, err := s.AddPiece(ctx, r, 0, parts[0], 500); err != nil {
			t.Fatalf("a piece sent again: %v", err)
		}
		if _, err := s.AddPiece(ctx, r, 3, []byte("xyz"), 0); !errors.Is(err, ErrPieceOrder) {
			t.Fatalf("a piece out of order: %v", err)
		}
		want := bytes.Join(parts, nil)
		if got := readAll(t, s, r.ID); !bytes.Equal(got, want) {
			t.Fatalf("file %q want %q", got, want)
		}
		cur, _ := s.Get(ctx, r.ID)
		rd, _ := s.Open(ctx, cur)
		buf := make([]byte, 6)
		if _, err := rd.ReadAt(buf, int64(len(parts[0]))+1); err != nil || string(buf) != string(want[len(parts[0])+1:len(parts[0])+7]) {
			t.Fatalf("read across pieces: %q %v", buf, err)
		}
		done, err := s.Finish(ctx, r, StateFinished, "closed", 0)
		if err != nil {
			t.Fatal(err)
		}
		if done.State != StateFinished || done.DurationMS != 1500 || done.EndedMS == nil {
			t.Fatalf("finished: %+v", done)
		}
		if _, err := s.AddPiece(ctx, r, done.Size, []byte("late"), 0); !errors.Is(err, ErrEnded) {
			t.Fatalf("a piece after the end: %v", err)
		}
	})
}

// TestPiecesAreSealedOnDisk: with encryption on (the default) the files
// in the folder don't hold the plain bytes; with it off they do.
func TestPiecesAreSealedOnDisk(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		secret := []byte("password typed in the terminal")
		sealed := begin(t, s, Start{DeviceID: "1"})
		if !sealed.Encrypted {
			t.Fatal("a new recording isn't encrypted by default")
		}
		if _, err := s.AddPiece(ctx, sealed, 0, secret, 0); err != nil {
			t.Fatal(err)
		}
		off := false
		if err := s.SaveSettings(ctx, SettingsChange{Encrypt: &off}); err != nil {
			t.Fatal(err)
		}
		open := begin(t, s, Start{DeviceID: "1"})
		if open.Encrypted {
			t.Fatal("encryption off still encrypts")
		}
		if _, err := s.AddPiece(ctx, open, 0, secret, 0); err != nil {
			t.Fatal(err)
		}
		find := func(id string) []byte {
			data, err := os.ReadFile(filepath.Join(dir, "recordings", id, "p", "000000000000000"))
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
		if bytes.Contains(find(sealed.ID), secret) {
			t.Fatal("the sealed piece on disk holds the plain bytes")
		}
		if !bytes.Equal(find(open.ID), secret) {
			t.Fatal("the unsealed piece on disk isn't the plain bytes")
		}
		if got := readAll(t, s, sealed.ID); !bytes.Equal(got, secret) {
			t.Fatalf("sealed reads back %q", got)
		}
	})
}

// TestHeadReplacesTheStart: the app's tail rewrites the header; the file
// reads with the new header in place of the old bytes.
func TestHeadReplacesTheStart(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		r := begin(t, s, Start{DeviceID: "1", Source: "client", Format: "webm", Kind: KindClient, ClientFile: "incoming_1_x.webm"})
		if _, err := s.AddPiece(ctx, r, 0, []byte("HEADER--body-1"), 0); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddPiece(ctx, r, 14, []byte("-body-2"), 0); err != nil {
			t.Fatal(err)
		}
		if err := s.SetHead(ctx, r, []byte("header++"), 8); err != nil {
			t.Fatal(err)
		}
		if got := string(readAll(t, s, r.ID)); got != "header++body-1-body-2" {
			t.Fatalf("file %q", got)
		}
		found, err := s.ByClientFile(ctx, "1", "incoming_1_x.webm")
		if err != nil || found.ID != r.ID {
			t.Fatalf("by file: %v %v", found, err)
		}
	})
}

// TestTheCapStopsNewRecordings: at the cap a new recording and a new
// piece are refused, and the usage says full; below it the warning shows
// from the warning percent on.
func TestTheCapStopsNewRecordings(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		off := false
		capBytes := int64(100)
		warn := 50
		if err := s.SaveSettings(ctx, SettingsChange{Encrypt: &off, CapBytes: &capBytes, WarnPercent: &warn}); err != nil {
			t.Fatal(err)
		}
		r := begin(t, s, Start{DeviceID: "1"})
		if _, err := s.AddPiece(ctx, r, 0, bytes.Repeat([]byte("a"), 60), 0); err != nil {
			t.Fatal(err)
		}
		u, err := s.Usage(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		if !u.Warning || u.Full || u.Percent != 60 {
			t.Fatalf("usage at 60%%: %+v", u)
		}
		if _, err := s.AddPiece(ctx, r, 60, bytes.Repeat([]byte("b"), 50), 0); !errors.Is(err, ErrStorageFull) {
			t.Fatalf("a piece past the cap: %v", err)
		}
		if _, err := s.AddPiece(ctx, r, 60, bytes.Repeat([]byte("b"), 40), 0); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Begin(ctx, Start{DeviceID: "1", Kind: KindTerminal, Source: "browser", Format: "cast"}); !errors.Is(err, ErrStorageFull) {
			t.Fatalf("a recording at the cap: %v", err)
		}
		if u, _ := s.Usage(ctx, false); !u.Full || u.Warning {
			t.Fatalf("usage at the cap: %+v", u)
		}
	})
}

// TestAnUnreachableStorageRefuses: a folder the server can't write to
// refuses a new recording with ErrStorageUnreachable.
func TestAnUnreachableStorageRefuses(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		blocker := filepath.Join(dir, "a-file")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		folder := filepath.Join(blocker, "recordings")
		if err := s.SaveSettings(ctx, SettingsChange{Folder: &folder}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Begin(ctx, Start{DeviceID: "1", Kind: KindTerminal, Source: "browser", Format: "cast"}); !errors.Is(err, ErrStorageUnreachable) {
			t.Fatalf("begin on a folder under a file: %v", err)
		}
		u, _ := s.Usage(ctx, true)
		if u.StorageOK == nil || *u.StorageOK || u.StorageError == "" {
			t.Fatalf("usage with probe: %+v", u)
		}
	})
}

// TestListFiltersAndDelete: the list finds by device, person, date and
// session, newest first; delete removes the row and the folder.
func TestListFiltersAndDelete(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		session := int64(42)
		a := begin(t, s, Start{DeviceID: "111", DeviceName: "Reception-01", Username: "anna", SessionID: &session})
		if _, err := s.AddPiece(ctx, a, 0, []byte("x"), 0); err != nil {
			t.Fatal(err)
		}
		c.add(24 * time.Hour)
		b := begin(t, s, Start{DeviceID: "222", DeviceName: "Lab_PC", Username: "ben"})
		cases := []struct {
			name string
			f    Filter
			want []string
		}{
			{"all", Filter{}, []string{b.ID, a.ID}},
			{"device name", Filter{Device: "recep"}, []string{a.ID}},
			{"device id", Filter{Device: "222"}, []string{b.ID}},
			{"underscore is no wildcard", Filter{Device: "l_b"}, nil},
			{"person", Filter{Person: "BEN"}, []string{b.ID}},
			{"session", Filter{SessionID: &session}, []string{a.ID}},
			{"from", Filter{FromMS: c.now().Add(-time.Hour).UnixMilli()}, []string{b.ID}},
			{"to", Filter{ToMS: c.now().Add(-time.Hour).UnixMilli()}, []string{a.ID}},
			{"devices", Filter{DeviceIDs: []string{"111"}}, []string{a.ID}},
			{"no devices", Filter{DeviceIDs: []string{}}, nil},
		}
		for _, tc := range cases {
			list, total, err := s.List(ctx, tc.f)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			var got []string
			for _, r := range list {
				got = append(got, r.ID)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") || total != len(tc.want) {
				t.Fatalf("%s: got %v (%d) want %v", tc.name, got, total, tc.want)
			}
		}
		if err := s.Delete(ctx, a); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(ctx, a.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deleted recording: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "recordings", a.ID)); !os.IsNotExist(err) {
			t.Fatalf("the folder of a deleted recording: %v", err)
		}
	})
}

// TestSweepEndsStaleAndDeletesExpired: a browser recording without a
// piece for two minutes ends as interrupted (a closed tab keeps what came
// before), and recordings older than the organization's retention go;
// retention 0 keeps them.
func TestSweepEndsStaleAndDeletesExpired(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		days := int64(10)
		keep := int64(0)
		if err := s.SetRule(ctx, Rule{Scope: ScopeOrg, ScopeID: "acme", RetentionDays: &days}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetRule(ctx, Rule{Scope: ScopeOrg, ScopeID: "keep", RetentionDays: &keep}); err != nil {
			t.Fatal(err)
		}
		old := begin(t, s, Start{DeviceID: "1", OrgID: "acme"})
		kept := begin(t, s, Start{DeviceID: "2", OrgID: "keep"})
		if _, err := s.AddPiece(ctx, old, 0, []byte("x"), 0); err != nil {
			t.Fatal(err)
		}
		c.add(time.Minute)
		if res, _ := s.Sweep(ctx); len(res.Interrupted) != 0 {
			t.Fatalf("a recording a minute old ended: %v", res.Interrupted)
		}
		c.add(2 * time.Minute)
		res, err := s.Sweep(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Interrupted) != 2 {
			t.Fatalf("interrupted %d", len(res.Interrupted))
		}
		got, _ := s.Get(ctx, old.ID)
		if got.State != StateInterrupted || got.Size != 1 {
			t.Fatalf("a closed tab's recording: %+v", got)
		}
		c.add(11 * 24 * time.Hour)
		res, err = s.Sweep(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Expired) != 1 || res.Expired[0].ID != old.ID {
			t.Fatalf("expired %v", res.Expired)
		}
		if _, err := s.Get(ctx, kept.ID); err != nil {
			t.Fatalf("retention 0 deleted a recording: %v", err)
		}
	})
}

// TestResolveRules: device over group over organization over server; the
// strictest group wins; retention from the organization, else the server.
func TestResolveRules(t *testing.T) {
	rules := []Rule{
		{Scope: ScopeServer, Mode: ModeOff, RetentionDays: new(int64(30))},
		{Scope: ScopeOrg, ScopeID: "acme", Mode: ModeOnRequest, RetentionDays: new(int64(0))},
		{Scope: ScopeOrg, ScopeID: "strict", Mode: ModeAlways},
		{Scope: ScopeGroup, ScopeID: "g1", Mode: ModeOff},
		{Scope: ScopeGroup, ScopeID: "g2", Mode: ModeAlways},
		{Scope: ScopeDevice, ScopeID: "dev", Mode: ModeOff},
	}
	cases := []struct {
		t    Target
		want Resolved
	}{
		{Target{DeviceID: "x"}, Resolved{Mode: ModeOff, Source: ScopeServer, RetentionDays: 30}},
		{Target{DeviceID: "x", OrgIDs: []string{"acme"}}, Resolved{Mode: ModeOnRequest, Source: ScopeOrg, SourceID: "acme", RetentionDays: 0}},
		{Target{DeviceID: "x", OrgIDs: []string{"acme", "strict"}}, Resolved{Mode: ModeAlways, Source: ScopeOrg, SourceID: "strict", RetentionDays: 0}},
		{Target{DeviceID: "x", OrgIDs: []string{"acme"}, Groups: []string{"g1", "g2"}}, Resolved{Mode: ModeAlways, Source: ScopeGroup, SourceID: "g2", RetentionDays: 0}},
		{Target{DeviceID: "dev", OrgIDs: []string{"acme"}, Groups: []string{"g2"}}, Resolved{Mode: ModeOff, Source: ScopeDevice, SourceID: "dev", RetentionDays: 0}},
	}
	for _, tc := range cases {
		if got := ResolveRules(rules, tc.t); got != tc.want {
			t.Fatalf("%+v: got %+v want %+v", tc.t, got, tc.want)
		}
	}
	if got := ResolveRules(nil, Target{DeviceID: "x"}); got.Mode != DefaultMode || got.RetentionDays != DefaultRetentionDays || got.Source != "default" {
		t.Fatalf("no rules: %+v", got)
	}
}

// TestRuleChecks: bad scopes, modes and retentions are refused; a rule
// with neither mode nor retention is removed.
func TestRuleChecks(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		days := int64(5)
		bad := []Rule{
			{Scope: "planet", ScopeID: "x", Mode: ModeOff},
			{Scope: ScopeOrg, Mode: ModeOff},
			{Scope: ScopeOrg, ScopeID: "a", Mode: "sometimes"},
			{Scope: ScopeDevice, ScopeID: "a", RetentionDays: &days},
		}
		for _, r := range bad {
			var p *SettingsProblem
			if err := s.SetRule(ctx, r); !errors.As(err, &p) {
				t.Fatalf("%+v: %v", r, err)
			}
		}
		if err := s.SetRule(ctx, Rule{Scope: ScopeDevice, ScopeID: "a", Mode: ModeAlways, UpdatedBy: "anna"}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetRule(ctx, Rule{Scope: ScopeDevice, ScopeID: "a", Mode: ModeOff}); err != nil {
			t.Fatal(err)
		}
		rules, _ := s.Rules(ctx)
		if len(rules) != 1 || rules[0].Mode != ModeOff {
			t.Fatalf("rules %+v", rules)
		}
		if err := s.SetRule(ctx, Rule{Scope: ScopeDevice, ScopeID: "a"}); err != nil {
			t.Fatal(err)
		}
		if rules, _ := s.Rules(ctx); len(rules) != 0 {
			t.Fatalf("an empty rule stayed: %+v", rules)
		}
	})
}

// TestResolveWatermark: the watermark is resolved on its own, like the
// mode: the device's, else its groups' (on wins over off), else the
// organization's, else the server's, else off. A rule without a
// watermark leaves it to the wider rule, whatever its mode says.
func TestResolveWatermark(t *testing.T) {
	rules := []Rule{
		{Scope: ScopeServer, Watermark: WatermarkOn},
		{Scope: ScopeOrg, ScopeID: "acme", Mode: ModeAlways, Watermark: WatermarkOff},
		{Scope: ScopeOrg, ScopeID: "plain", Mode: ModeAlways},
		{Scope: ScopeGroup, ScopeID: "g-off", Watermark: WatermarkOff},
		{Scope: ScopeGroup, ScopeID: "g-on", Watermark: WatermarkOn},
		{Scope: ScopeGroup, ScopeID: "g-mode", Mode: ModeOff},
		{Scope: ScopeDevice, ScopeID: "dev-off", Watermark: WatermarkOff},
		{Scope: ScopeDevice, ScopeID: "dev-mode", Mode: ModeAlways},
	}
	cases := []struct {
		name string
		t    Target
		want bool
	}{
		{"the server's", Target{DeviceID: "x"}, true},
		{"the organization's over the server's", Target{DeviceID: "x", OrgIDs: []string{"acme"}}, false},
		{"an organization rule without one leaves the server's", Target{DeviceID: "x", OrgIDs: []string{"plain"}}, true},
		{"a group's over the organization's", Target{DeviceID: "x", OrgIDs: []string{"acme"}, Groups: []string{"g-on"}}, true},
		{"on wins over off among groups", Target{DeviceID: "x", OrgIDs: []string{"acme"}, Groups: []string{"g-off", "g-on"}}, true},
		{"on wins over off in either order", Target{DeviceID: "x", Groups: []string{"g-on", "g-off"}}, true},
		{"a group off alone", Target{DeviceID: "x", Groups: []string{"g-off"}}, false},
		{"a group rule without one leaves the wider", Target{DeviceID: "x", OrgIDs: []string{"acme"}, Groups: []string{"g-mode"}}, false},
		{"the device's over its groups'", Target{DeviceID: "dev-off", Groups: []string{"g-on"}}, false},
		{"a device rule without one leaves its groups'", Target{DeviceID: "dev-mode", OrgIDs: []string{"acme"}, Groups: []string{"g-on"}}, true},
	}
	for _, tc := range cases {
		if got := ResolveRules(rules, tc.t).Watermark; got != tc.want {
			t.Errorf("%s: watermark %v, want %v", tc.name, got, tc.want)
		}
	}
	if ResolveRules(nil, Target{DeviceID: "x"}).Watermark {
		t.Error("the watermark is on without any rule")
	}
	if got := ResolveRules(rules, Target{DeviceID: "dev-mode"}); got.Mode != ModeAlways || got.Source != ScopeDevice {
		t.Errorf("the watermark changed the mode: %+v", got)
	}
}

// TestWatermarkRuleSaved: a rule keeps its watermark, a rule with only a
// watermark is kept (any scope), a bad value is refused, and the value
// goes when the rule is saved without it.
func TestWatermarkRuleSaved(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		var p *SettingsProblem
		if err := s.SetRule(ctx, Rule{Scope: ScopeDevice, ScopeID: "a", Watermark: "yes"}); !errors.As(err, &p) || p.Field != "watermark" {
			t.Fatalf("a bad watermark: %v", err)
		}
		if err := s.SetRule(ctx, Rule{Scope: ScopeGroup, ScopeID: "g", Watermark: WatermarkOn}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetRule(ctx, Rule{Scope: ScopeServer, Mode: ModeAlways, Watermark: WatermarkOff}); err != nil {
			t.Fatal(err)
		}
		rules, err := s.Rules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rules) != 2 || rules[0].Watermark != WatermarkOff || rules[1].Scope != ScopeGroup || rules[1].Watermark != WatermarkOn || rules[1].Mode != "" {
			t.Fatalf("rules %+v", rules)
		}
		res, err := s.Resolve(ctx, Target{DeviceID: "d", Groups: []string{"g"}})
		if err != nil || !res.Watermark || res.Mode != ModeAlways {
			t.Fatalf("resolved %+v %v", res, err)
		}
		if err := s.SetRule(ctx, Rule{Scope: ScopeServer, Mode: ModeAlways}); err != nil {
			t.Fatal(err)
		}
		rules, _ = s.Rules(ctx)
		if rules[0].Watermark != "" {
			t.Fatalf("the watermark stayed after a save without it: %+v", rules[0])
		}
		if err := s.SetRule(ctx, Rule{Scope: ScopeGroup, ScopeID: "g"}); err != nil {
			t.Fatal(err)
		}
		if rules, _ := s.Rules(ctx); len(rules) != 1 {
			t.Fatalf("an empty group rule stayed: %+v", rules)
		}
	})
}

// TestWatermarkColumnAdded: a rules table from a build before the
// watermark gets the column, and its rules read as "the wider rule's".
func TestWatermarkColumnAdded(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if _, err := db.Exec(ctx, `DROP TABLE IF EXISTS recording_rules`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `CREATE TABLE recording_rules (
			scope TEXT NOT NULL,
			scope_id TEXT NOT NULL,
			mode TEXT NOT NULL DEFAULT '',
			retention_days BIGINT,
			updated_ms BIGINT NOT NULL,
			updated_by TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (scope, scope_id)
		)`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO recording_rules (scope, scope_id, mode, updated_ms) VALUES ('org', 'acme', 'always', 1)`); err != nil {
			t.Fatal(err)
		}
		if err := Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		s := New(db, Options{KeyPath: filepath.Join(dir, KeyFileName), DefaultFolder: filepath.Join(dir, "recordings")})
		rules, err := s.Rules(ctx)
		if err != nil || len(rules) != 1 || rules[0].Mode != ModeAlways || rules[0].Watermark != "" {
			t.Fatalf("rules %+v %v", rules, err)
		}
		if err := s.SetRule(ctx, Rule{Scope: ScopeOrg, ScopeID: "acme", Mode: ModeAlways, Watermark: WatermarkOn}); err != nil {
			t.Fatal(err)
		}
	})
}

// ── WebM ──────────────────────────────────────────────────────────────

func ebml(id []byte, data ...[]byte) []byte {
	body := bytes.Join(data, nil)
	out := append([]byte{}, id...)
	size := make([]byte, 8)
	binary.BigEndian.PutUint64(size, uint64(len(body)))
	size[0] = 0x01
	return append(append(out, size...), body...)
}

// mediaRecorderStart is the start of a file as MediaRecorder writes it:
// the EBML header, a segment of unknown size, Info without a Duration,
// Tracks and the first Cluster.
func mediaRecorderStart(withSeekHead bool) []byte {
	header := ebml([]byte{0x1A, 0x45, 0xDF, 0xA3}, ebml([]byte{0x42, 0x82}, []byte("webm")))
	segment := []byte{0x18, 0x53, 0x80, 0x67, 0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}
	var seek []byte
	if withSeekHead {
		seek = ebml([]byte{0x11, 0x4D, 0x9B, 0x74})
	}
	info := ebml([]byte{0x15, 0x49, 0xA9, 0x66},
		ebml([]byte{0x2A, 0xD7, 0xB1}, []byte{0x0F, 0x42, 0x40}),
		ebml([]byte{0x4D, 0x80}, []byte("Chrome")))
	tracks := ebml([]byte{0x16, 0x54, 0xAE, 0x6B}, []byte{1, 2, 3})
	cluster := ebml([]byte{0x1F, 0x43, 0xB6, 0x75}, []byte{9, 9, 9})
	return bytes.Join([][]byte{header, segment, seek, info, tracks, cluster}, nil)
}

func findDuration(t *testing.T, file []byte) float64 {
	t.Helper()
	i := bytes.Index(file, []byte{0x44, 0x89, 0x88})
	if i < 0 {
		t.Fatal("no Duration in the file")
	}
	return math.Float64frombits(binary.BigEndian.Uint64(file[i+3 : i+11]))
}

// TestWebMGetsItsLength: the patch adds Duration to Info, keeps every
// other byte, and refuses files where moving bytes would break offsets.
func TestWebMGetsItsLength(t *testing.T) {
	first := mediaRecorderStart(false)
	head, replaces, ok := webmWithDuration(first, 61500)
	if !ok {
		t.Fatal("the patch refused a MediaRecorder file")
	}
	file := append(append([]byte{}, head...), first[replaces:]...)
	if got := findDuration(t, file); got != 61500 {
		t.Fatalf("duration %v", got)
	}
	if !bytes.HasSuffix(file, first[replaces:]) || !bytes.Contains(file, []byte("Chrome")) {
		t.Fatal("the patch lost bytes")
	}
	if _, _, ok := webmWithDuration(head, 1); ok {
		t.Fatal("a file with a Duration was patched again")
	}
	if _, _, ok := webmWithDuration(mediaRecorderStart(true), 1); ok {
		t.Fatal("a file with a SeekHead was patched")
	}
	if _, _, ok := webmWithDuration([]byte("not webm at all"), 1); ok {
		t.Fatal("not a WebM file was patched")
	}
}

// TestFinishWritesTheLengthOfABrowserWebM: the length goes into a
// browser recording's header when it ends.
func TestFinishWritesTheLengthOfABrowserWebM(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		r := begin(t, s, Start{DeviceID: "1", Kind: KindScreen, Format: "webm"})
		first := mediaRecorderStart(false)
		if _, err := s.AddPiece(ctx, r, 0, first, 5000); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddPiece(ctx, r, int64(len(first)), []byte{0x1F, 0x43, 0xB6, 0x75, 0x81, 0}, 10000); err != nil {
			t.Fatal(err)
		}
		done, err := s.Finish(ctx, r, StateFinished, "closed", 0)
		if err != nil {
			t.Fatal(err)
		}
		file := readAll(t, s, r.ID)
		if got := findDuration(t, file); got != 10000 {
			t.Fatalf("duration %v", got)
		}
		if done.Size != int64(len(file)) || done.Size != int64(len(first))+6+11 {
			t.Fatalf("size %d, file %d", done.Size, len(file))
		}
	})
}

// ── S3 ────────────────────────────────────────────────────────────────

// fakeS3 is a bucket in memory that checks each request is signed and
// that the signed payload hash is the body's.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	down    bool
	// keeps answers a delete with 200 and an Error for every object
	keeps bool
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	body, _ := io.ReadAll(r.Body)
	sum := sha256.Sum256(body)
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AK/") ||
		r.Header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(sum[:]) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<Error><Code>SignatureDoesNotMatch</Code><Message>bad</Message></Error>`))
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/bucket")
	key := strings.TrimPrefix(path, "/")
	switch {
	case r.Method == http.MethodPut:
		f.objects[key] = body
	case r.Method == http.MethodGet && key == "":
		prefix := r.URL.Query().Get("prefix")
		var keys []string
		for k := range f.objects {
			if strings.HasPrefix(k, prefix) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		_, _ = w.Write([]byte("<ListBucketResult>"))
		for _, k := range keys {
			_, _ = w.Write([]byte("<Contents><Key>" + k + "</Key></Contents>"))
		}
		_, _ = w.Write([]byte("<IsTruncated>false</IsTruncated></ListBucketResult>"))
	case r.Method == http.MethodGet:
		data, ok := f.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(data)
	case r.Method == http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
		var req struct {
			Objects []struct {
				Key string `xml:"Key"`
			} `xml:"Object"`
		}
		if r.Header.Get("Content-MD5") == "" || xml.Unmarshal(body, &req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if f.keeps {
			_, _ = w.Write([]byte("<DeleteResult>"))
			for _, o := range req.Objects {
				_, _ = w.Write([]byte("<Error><Key>" + o.Key + "</Key><Code>AccessDenied</Code><Message>Access Denied</Message></Error>"))
			}
			_, _ = w.Write([]byte("</DeleteResult>"))
			return
		}
		for _, o := range req.Objects {
			delete(f.objects, o.Key)
		}
		_, _ = w.Write([]byte("<DeleteResult/>"))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// TestS3KeepsTheRecording: with S3 storage the pieces go to the bucket
// under the prefix, sealed, read back, and a delete empties the
// recording's prefix; a bucket that's down refuses new recordings.
func TestS3KeepsTheRecording(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		fake := &fakeS3{objects: map[string][]byte{}}
		srv := httptest.NewServer(fake)
		defer srv.Close()
		storage, secret := "s3", "SECRET"
		cfg := S3Config{Endpoint: srv.URL, Bucket: "bucket", Prefix: "nd", PathStyle: true, AccessKey: "AK"}
		if err := s.SaveSettings(ctx, SettingsChange{Storage: &storage, S3: &cfg, S3Secret: &secret}); err != nil {
			t.Fatal(err)
		}
		set, _ := s.Settings(ctx)
		if !set.S3SecretSet || set.S3.SecretKey != "" {
			t.Fatalf("settings answer the secret or lost it: %+v", set)
		}
		raw, _, _ := s.setting(ctx, keyS3Secret)
		if strings.Contains(raw, secret) {
			t.Fatal("the S3 secret is saved in the clear")
		}
		r := begin(t, s, Start{DeviceID: "1"})
		if r.Storage != "s3" {
			t.Fatalf("storage %s", r.Storage)
		}
		if _, err := s.AddPiece(ctx, r, 0, []byte("hello s3"), 0); err != nil {
			t.Fatal(err)
		}
		stored, ok := fake.objects["nd/"+r.ID+"/p/000000000000000"]
		if !ok || bytes.Contains(stored, []byte("hello s3")) {
			t.Fatalf("object in the bucket: %v %q", ok, stored)
		}
		if got := readAll(t, s, r.ID); string(got) != "hello s3" {
			t.Fatalf("read %q", got)
		}
		if err := s.Delete(ctx, r); err != nil {
			t.Fatal(err)
		}
		for k := range fake.objects {
			if strings.HasPrefix(k, "nd/"+r.ID) {
				t.Fatalf("left in the bucket: %s", k)
			}
		}
		fake.mu.Lock()
		fake.down = true
		fake.mu.Unlock()
		s.forgetProbe()
		if _, err := s.Begin(ctx, Start{DeviceID: "1", Kind: KindTerminal, Source: "browser", Format: "cast"}); !errors.Is(err, ErrStorageUnreachable) {
			t.Fatalf("begin with the bucket down: %v", err)
		}
	})
}

// TestFilesTheBucketKeepsAreTriedAgain: a bucket that answers a delete
// with 200 and keeps the files is logged; the recording is gone for
// everyone, takes no room, and a later sweep removes its files.
func TestFilesTheBucketKeepsAreTriedAgain(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		fake := &fakeS3{objects: map[string][]byte{}, keeps: true}
		srv := httptest.NewServer(fake)
		defer srv.Close()
		var warned []string
		s.warn = func(args ...any) { warned = append(warned, fmt.Sprint(args...)) }
		storage, secret := "s3", "SECRET"
		cfg := S3Config{Endpoint: srv.URL, Bucket: "bucket", Prefix: "nd", PathStyle: true, AccessKey: "AK"}
		if err := s.SaveSettings(ctx, SettingsChange{Storage: &storage, S3: &cfg, S3Secret: &secret}); err != nil {
			t.Fatal(err)
		}
		r := finished(t, s, "1", "acme")
		if err := s.Delete(ctx, r); err != nil {
			t.Fatal(err)
		}
		if len(warned) != 1 || !strings.Contains(warned[0], "AccessDenied") {
			t.Fatalf("logged: %q", warned)
		}
		if _, err := s.Get(ctx, r.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a deleted recording reads: %v", err)
		}
		if list, total, err := s.List(ctx, Filter{}); err != nil || total != 0 || len(list) != 0 {
			t.Fatalf("a deleted recording is listed: %v %d %v", list, total, err)
		}
		if u, err := s.Usage(ctx, false); err != nil || u.Bytes != 0 || u.Count != 0 {
			t.Fatalf("usage: %+v %v", u, err)
		}
		name := "nd/" + r.ID + "/p/000000000000000"
		c.add(deleteAgainAfter + time.Second)
		if _, err := s.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
		if _, ok := fake.objects[name]; !ok || len(warned) != 2 {
			t.Fatalf("second try: file there %v, logged %q", ok, warned)
		}
		fake.mu.Lock()
		fake.keeps = false
		fake.mu.Unlock()
		c.add(deleteAgainAfter + time.Second)
		if _, err := s.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
		if _, ok := fake.objects[name]; ok {
			t.Fatal("the file is still in the bucket")
		}
		var rows int
		if err := s.db.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM recording_recordings) + (SELECT COUNT(*) FROM recording_pieces)`).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("rows left: %d %v", rows, err)
		}
	})
}

// TestTheStartStaysAfterTheEnd: a recording that has ended takes only the
// start it already has, also when Finish wrote the length into it; one
// that broke off takes the start the app closes its file with once, and
// none under a hold.
func TestTheStartStaysAfterTheEnd(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		running := func(first []byte) *Recording {
			r := begin(t, s, Start{DeviceID: "1", Kind: KindClient, Source: "client", Format: "webm"})
			if _, err := s.AddPiece(ctx, r, 0, first, 0); err != nil {
				t.Fatal(err)
			}
			return r
		}
		start := appWebMStart(1000)
		other := bytes.Repeat([]byte("x"), len(start))

		r := running(start)
		if err := s.SetHead(ctx, r, start, int64(len(start))); err != nil {
			t.Fatal(err)
		}
		c.add(time.Minute)
		if _, err := s.Finish(ctx, r, StateFinished, "closed", 60_000); err != nil {
			t.Fatal(err)
		}
		want := readAll(t, s, r.ID)
		if bytes.Equal(want, start) {
			t.Fatal("the end didn't write the length, so this proves nothing")
		}
		if err := s.SetHead(ctx, r, start, int64(len(start))); err != nil {
			t.Fatalf("the same start again: %v", err)
		}
		if err := s.SetHead(ctx, r, other, int64(len(other))); !errors.Is(err, ErrEnded) {
			t.Fatalf("another start after the end: %v", err)
		}
		if got := readAll(t, s, r.ID); !bytes.Equal(got, want) {
			t.Fatal("the finished recording changed")
		}

		for _, held := range []bool{false, true} {
			r := running(start)
			if _, err := s.Finish(ctx, r, StateInterrupted, "no_pieces", 0); err != nil {
				t.Fatal(err)
			}
			if held {
				hold(t, s, r, "case")
				if err := s.SetHead(ctx, r, other, int64(len(other))); !errors.Is(err, ErrEnded) {
					t.Fatalf("the start of a held recording: %v", err)
				}
				continue
			}
			if err := s.SetHead(ctx, r, start, int64(len(start))); err != nil {
				t.Fatalf("the app's own start of one that broke off: %v", err)
			}
			if err := s.SetHead(ctx, r, other, int64(len(other))); !errors.Is(err, ErrEnded) {
				t.Fatalf("a second start: %v", err)
			}
		}

		r = running(start)
		if err := s.SetHead(ctx, r, make([]byte, 1025), 1025); !errors.Is(err, ErrPieceSize) {
			t.Fatalf("a start longer than the apps send: %v", err)
		}
		if _, err := s.Finish(ctx, r, StateInterrupted, "no_pieces", 0); err != nil {
			t.Fatal(err)
		}
		c.add(25 * time.Hour)
		if err := s.SetHead(ctx, r, start, int64(len(start))); !errors.Is(err, ErrEnded) {
			t.Fatalf("a start long after the last piece: %v", err)
		}
	})
}

// TestSettingsChecks: wrong settings are refused with the setting's name;
// S3 needs its endpoint, bucket, access key and secret before it can be
// chosen.
func TestSettingsChecks(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		neg := int64(-1)
		bad := []struct {
			c     SettingsChange
			field string
		}{
			{SettingsChange{Storage: new("ftp")}, "storage"},
			{SettingsChange{Folder: new("relative/path")}, "folder"},
			{SettingsChange{CapBytes: &neg}, "cap_bytes"},
			{SettingsChange{WarnPercent: new(100)}, "warn_percent"},
			{SettingsChange{Storage: new("s3")}, "s3.endpoint"},
			{SettingsChange{Storage: new("s3"), S3: &S3Config{Endpoint: "https://s3.example", Bucket: "b", AccessKey: "a"}}, "s3.secret_key"},
		}
		for _, b := range bad {
			var p *SettingsProblem
			if err := s.SaveSettings(ctx, b.c); !errors.As(err, &p) || p.Field != b.field {
				t.Fatalf("%+v: %v", b.c, err)
			}
		}
		set, _ := s.Settings(ctx)
		if set.Storage != "folder" || !set.Encrypt || set.WarnPercent != DefaultWarnPercent || set.CapBytes != 0 || set.KeyID == "" {
			t.Fatalf("defaults: %+v", set)
		}
	})
}

// TestSettingsThatCantBeRead: a read that fails is an error, not the
// default folder without a size cap.
func TestSettingsThatCantBeRead(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if set, err := s.Settings(ctx); err == nil {
			t.Fatalf("no error, storage %q", set.Storage)
		}
	})
}

// TestSettingsKeepTheBucketInUseComplete: while S3 is the storage, a
// change of only the bucket or only its secret is checked like choosing
// S3; while the folder is, an unfinished bucket may be saved.
func TestSettingsKeepTheBucketInUseComplete(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		if err := s.SaveSettings(ctx, SettingsChange{S3: &S3Config{Endpoint: "https://s3.example"}}); err != nil {
			t.Fatalf("an unfinished bucket while the folder is in use: %v", err)
		}
		full := S3Config{Endpoint: "https://s3.example", Bucket: "b", AccessKey: "a"}
		if err := s.SaveSettings(ctx, SettingsChange{Storage: new("s3"), S3: &full, S3Secret: new("SECRET")}); err != nil {
			t.Fatal(err)
		}
		for _, b := range []struct {
			c     SettingsChange
			field string
		}{
			{SettingsChange{S3: &S3Config{Endpoint: "https://s3.example", AccessKey: "a"}}, "s3.bucket"},
			{SettingsChange{S3Secret: new("")}, "s3.secret_key"},
		} {
			var p *SettingsProblem
			if err := s.SaveSettings(ctx, b.c); !errors.As(err, &p) || p.Field != b.field {
				t.Fatalf("%+v: %v", b.c, err)
			}
		}
		if set, _ := s.Settings(ctx); set.Storage != "s3" || set.S3.Bucket != "b" || !set.S3SecretSet {
			t.Fatalf("a refused change was saved: %+v", set)
		}
		if err := s.SaveSettings(ctx, SettingsChange{S3: &S3Config{Endpoint: "https://s3.example", Bucket: "c", AccessKey: "a"}}); err != nil {
			t.Fatalf("a complete bucket with the saved secret: %v", err)
		}
	})
}

// TestOpenRefusesWhatCantBeRead: a recording sealed with another server's
// key, or whose pieces are gone from the storage, is refused when it is
// opened, before any byte is answered, not halfway through (#666).
func TestOpenRefusesWhatCantBeRead(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		r := begin(t, s, Start{DeviceID: "123456789", Username: "anna"})
		if _, err := s.AddPiece(ctx, r, 0, []byte("{\"version\":2}\n"), 500); err != nil {
			t.Fatal(err)
		}
		cur, err := s.Get(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cur.KeyID == "" {
			t.Fatal("the recording is not encrypted")
		}
		other := New(s.db, Options{KeyPath: filepath.Join(t.TempDir(), KeyFileName), DefaultFolder: filepath.Join(dir, "recordings")})
		if _, err := other.Open(ctx, cur); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("another server's key: %v, want ErrUnreadable", err)
		}
		if _, err := s.Open(ctx, cur); err != nil {
			t.Fatalf("its own key: %v", err)
		}
		if err := os.RemoveAll(filepath.Join(dir, "recordings")); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Open(ctx, cur); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("pieces gone: %v, want ErrUnreadable", err)
		}
	})
}

// A long reason and a long account name end at a character: PostgreSQL
// refuses half of one, and the recording would not end.
func TestLongTextsEndAtACharacter(t *testing.T) {
	each(t, func(t *testing.T, s *Service, c *clock, dir string) {
		ctx := context.Background()
		long := strings.Repeat("x", 199) + "é"
		r, err := s.Finish(ctx, begin(t, s, Start{DeviceID: "111", OrgID: "acme"}), StateFinished, long, 0)
		if err != nil || r.EndReason != long[:199] {
			t.Fatalf("the reason: %+v, %v", r, err)
		}
		if r, _, err = s.Hold(ctx, r, "Case", HoldBy{Name: long, ID: 7}); err != nil || r.HoldBy != long[:199] {
			t.Errorf("the account of the hold: %+v, %v", r, err)
		}
	})
}
