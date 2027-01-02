package scheduledbackup

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/serverzone"
)

// A schedule with a time of day runs at that time in the server's time
// zone, not counted from when it was saved: "every day at 02:00" saved at
// 10:00 runs at 02:00 the next night, and every night after.

func newClockedService(t *testing.T, loc *time.Location) (*Service, *fakeBackups, *clock) {
	t.Helper()
	s, fb, clk, _ := newTestService(t)
	t.Cleanup(serverzone.Swap(loc))
	return s, fb, clk
}

func at(t *testing.T, loc *time.Location, text string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", text, loc)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func setClock(clk *clock, t time.Time) {
	clk.mu.Lock()
	clk.t = t
	clk.mu.Unlock()
}

func mustSave(t *testing.T, s *Service, body string) Config {
	t.Helper()
	c, err := s.SaveConfig(context.Background(), mustParse(t, body))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func wantNext(t *testing.T, s *Service, want time.Time) {
	t.Helper()
	got, on, err := s.NextRun(context.Background())
	if err != nil || !on || !got.Equal(want) {
		t.Fatalf("next run %v (on %v, %v), want %v", got, on, err, want)
	}
}

func wantSkip(t *testing.T, s *Service, why string) {
	t.Helper()
	skip, res, err := s.RunIfDue(context.Background())
	if err != nil || res != nil || skip == nil || skip.Reason != why {
		t.Fatalf("want skip %q, got %+v %+v %v", why, skip, res, err)
	}
}

func wantRun(t *testing.T, s *Service) {
	t.Helper()
	skip, res, err := s.RunIfDue(context.Background())
	if err != nil || skip != nil || res == nil {
		t.Fatalf("want a run, got %+v %v", skip, err)
	}
}

func TestDailyAtATimeOfDay(t *testing.T) {
	loc := time.UTC
	s, fb, clk := newClockedService(t, loc)
	setClock(clk, at(t, loc, "2026-11-10 10:00"))
	c := mustSave(t, s, `{"enabled":true,"interval_hours":24,"time_of_day":"02:00","retention_count":14}`)
	if c.TimeOfDay != "02:00" || c.RetentionCount != 14 {
		t.Fatalf("saved %+v", c)
	}
	// Saved at 10:00: nothing runs now, the first backup is at 02:00 tonight
	wantSkip(t, s, "not_due")
	wantNext(t, s, at(t, loc, "2026-11-11 02:00"))
	setClock(clk, at(t, loc, "2026-11-11 01:59"))
	wantSkip(t, s, "not_due")
	setClock(clk, at(t, loc, "2026-11-11 02:00"))
	wantRun(t, s)
	clk.add(time.Minute)
	wantSkip(t, s, "not_due")
	wantNext(t, s, at(t, loc, "2026-11-12 02:00"))
	// The server was off at 02:00: the backup runs when it is back, and the
	// next one is at 02:00 again
	setClock(clk, at(t, loc, "2026-11-12 09:30"))
	wantRun(t, s)
	wantNext(t, s, at(t, loc, "2026-11-13 02:00"))
	if fb.made != 2 {
		t.Errorf("%d archives, want 2", fb.made)
	}
}

func TestTimeOfDayIsTheServersZone(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	s, _, clk := newClockedService(t, berlin)
	setClock(clk, at(t, time.UTC, "2026-11-10 10:00"))
	mustSave(t, s, `{"enabled":true,"interval_hours":24,"time_of_day":"02:00"}`)
	wantNext(t, s, at(t, time.UTC, "2026-11-11 01:00"))
	if got := s.TimeZone(); got != "Europe/Berlin" {
		t.Errorf("time zone %q, want Europe/Berlin", got)
	}
}

func TestWeeklyAtATimeOfDay(t *testing.T) {
	loc := time.UTC
	s, _, clk := newClockedService(t, loc)
	setClock(clk, at(t, loc, "2026-11-10 10:00"))
	mustSave(t, s, `{"enabled":true,"interval_hours":168,"time_of_day":"03:30"}`)
	wantNext(t, s, at(t, loc, "2026-11-11 03:30"))
	setClock(clk, at(t, loc, "2026-11-11 03:30"))
	wantRun(t, s)
	wantNext(t, s, at(t, loc, "2026-11-18 03:30"))
	setClock(clk, at(t, loc, "2026-11-17 03:30"))
	wantSkip(t, s, "not_due")
}

func TestWeeklyAcrossClockChanges(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	s, _, clk := newClockedService(t, berlin)
	// Autumn clock change (2026-10-25): Monday 19 Oct 03:30 CEST -> Monday 26 Oct 03:30 CET
	setClock(clk, at(t, berlin, "2026-10-18 10:00"))
	mustSave(t, s, `{"enabled":true,"interval_hours":168,"time_of_day":"03:30"}`)
	wantNext(t, s, at(t, berlin, "2026-10-19 03:30"))
	setClock(clk, at(t, berlin, "2026-10-19 03:30"))
	wantRun(t, s)
	wantNext(t, s, at(t, berlin, "2026-10-26 03:30"))
	setClock(clk, at(t, berlin, "2026-10-25 03:30"))
	wantSkip(t, s, "not_due")

	// Spring clock change (2026-03-29): Monday 23 Mar 03:30 CET -> Monday 30 Mar 03:30 CEST
	s2, _, clk2 := newClockedService(t, berlin)
	setClock(clk2, at(t, berlin, "2026-03-22 10:00"))
	mustSave(t, s2, `{"enabled":true,"interval_hours":168,"time_of_day":"03:30"}`)
	setClock(clk2, at(t, berlin, "2026-03-23 03:30"))
	wantRun(t, s2)
	wantNext(t, s2, at(t, berlin, "2026-03-30 03:30"))
}

func TestSavingOtherSettingsKeepsTheTime(t *testing.T) {
	loc := time.UTC
	s, _, clk := newClockedService(t, loc)
	setClock(clk, at(t, loc, "2026-11-10 10:00"))
	mustSave(t, s, `{"enabled":true,"interval_hours":24,"time_of_day":"02:00"}`)
	// A new number to keep at 01:00 does not move tonight's backup
	setClock(clk, at(t, loc, "2026-11-11 01:00"))
	mustSave(t, s, `{"enabled":true,"interval_hours":24,"time_of_day":"02:00","retention_count":14}`)
	wantNext(t, s, at(t, loc, "2026-11-11 02:00"))
	// A new time counts from the save
	mustSave(t, s, `{"enabled":true,"interval_hours":24,"time_of_day":"01:30"}`)
	wantNext(t, s, at(t, loc, "2026-11-11 01:30"))
	mustSave(t, s, `{"enabled":true,"interval_hours":24,"time_of_day":"00:30"}`)
	wantNext(t, s, at(t, loc, "2026-11-12 00:30"))
}

func TestIntervalWithoutATimeCountsFromTheLastBackup(t *testing.T) {
	loc := time.UTC
	s, _, clk := newClockedService(t, loc)
	setClock(clk, at(t, loc, "2026-11-10 10:00"))
	mustSave(t, s, `{"enabled":true,"interval_hours":24}`)
	// As before: the first backup within a minute, then 24 hours after it
	wantNext(t, s, at(t, loc, "2026-11-10 10:00"))
	wantRun(t, s)
	wantNext(t, s, at(t, loc, "2026-11-11 10:00"))
	mustSave(t, s, `{"enabled":false}`)
	if _, on, err := s.NextRun(context.Background()); on || err != nil {
		t.Errorf("a schedule that is off has a next run (%v)", err)
	}
}

func TestTimeOfDayValues(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{`{"interval_hours":24,"time_of_day":"02:00"}`, "02:00"},
		{`{"interval_hours":168,"time_of_day":"23:59"}`, "23:59"},
		{`{"interval_hours":48,"time_of_day":"00:00"}`, "00:00"},
		// only a whole number of days has a time of day
		{`{"interval_hours":6,"time_of_day":"02:00"}`, ""},
		{`{"interval_hours":24,"time_of_day":"2:00"}`, ""},
		{`{"interval_hours":24,"time_of_day":"24:00"}`, ""},
		{`{"interval_hours":24,"time_of_day":"02:60"}`, ""},
		{`{"interval_hours":24,"time_of_day":2}`, ""},
		{`{"interval_hours":24,"time_of_day":""}`, ""},
		{`{"interval_hours":24}`, ""},
	} {
		got, err := Normalize(mustParse(t, c.body))
		if err != nil || got.TimeOfDay != c.want {
			t.Errorf("%s: time of day %q (%v), want %q", c.body, got.TimeOfDay, err, c.want)
		}
	}
	// A schedule without a time of day is stored and answered as before
	if got := ConfigJSON(Config{IntervalHours: 24, RetentionCount: 7, DestinationType: "local"}); strings.Contains(got, "time_of_day") || strings.Contains(got, "changed_at") {
		t.Errorf("no time of day, but %s", got)
	}
	if got := ConfigJSON(Config{IntervalHours: 24, RetentionCount: 7, DestinationType: "local", TimeOfDay: "02:00"}); !strings.Contains(got, `"time_of_day":"02:00"`) {
		t.Errorf("time of day missing: %s", got)
	}
}

// Without a zone of its own the schedule reads its time of day in the
// server's time zone: 00:30 in Auckland is 11:30 UTC the day before, and
// the settings page names the zone.
func TestTimeOfDayFollowsTheServerZone(t *testing.T) {
	auckland, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(auckland))
	// The service as the console makes it, with no zone of its own
	s, _, clk, _ := newTestService(t)
	setClock(clk, at(t, time.UTC, "2026-03-14 10:00"))
	mustSave(t, s, `{"enabled":true,"interval_hours":24,"time_of_day":"00:30"}`)
	wantNext(t, s, at(t, time.UTC, "2026-03-14 11:30"))
	if got := s.TimeZone(); got != "Pacific/Auckland" {
		t.Errorf("time zone %q, want Pacific/Auckland", got)
	}
}
