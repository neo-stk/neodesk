package maintenance

import (
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
)

func berlin(t *testing.T) *time.Location {
	t.Helper()
	z, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return z
}

// A window every Saturday from 22:00 for 8 hours runs from Saturday 22:00
// to Sunday 06:00 local time, across midnight, also in the nights the
// clocks go forward (29 March 2026) and back (25 October 2026).
func TestWeeklyWindowAcrossMidnightAndClockChanges(t *testing.T) {
	zone := berlin(t)
	w := &Window{Schedule: Weekly, Days: []string{"sat"}, StartTime: "22:00", DurationMin: 8 * 60}
	at := func(y int, m time.Month, d, h, min int) time.Time { return time.Date(y, m, d, h, min, 0, 0, zone) }
	cases := []struct {
		name string
		t    time.Time
		want bool
	}{
		{"an ordinary Saturday before the start", at(2026, 6, 13, 21, 59), false},
		{"an ordinary Saturday at the start", at(2026, 6, 13, 22, 0), true},
		{"after midnight", at(2026, 6, 14, 3, 0), true},
		{"just before the end", at(2026, 6, 14, 5, 59), true},
		{"at the end", at(2026, 6, 14, 6, 0), false},
		{"a Friday night", at(2026, 6, 12, 23, 0), false},
		// Spring: 02:00 becomes 03:00, the night is an hour shorter, the
		// window still ends at 06:00 local time
		{"spring night, after the change", at(2026, 3, 29, 4, 30), true},
		{"spring night, 05:59 local", at(2026, 3, 29, 5, 59), true},
		{"spring night, 06:00 local", at(2026, 3, 29, 6, 0), false},
		// Autumn: 03:00 becomes 02:00 again, the night is an hour longer
		{"autumn night, the second 02:30", time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC), true},
		{"autumn night, 05:59 local", at(2026, 10, 25, 5, 59), true},
		{"autumn night, 06:00 local", at(2026, 10, 25, 6, 0), false},
	}
	for _, c := range cases {
		_, got := RunningAt(w, zone, c.t)
		if got != c.want {
			t.Errorf("%s (%s): running %v, want %v", c.name, c.t.In(zone).Format("Mon 2006-01-02 15:04 MST"), got, c.want)
		}
	}
	// The spring run lasts 7 hours, the autumn one 9
	if r, _ := RunningAt(w, zone, at(2026, 3, 29, 1, 0)); r.End.Sub(r.Start) != 7*time.Hour {
		t.Errorf("spring run %s", r.End.Sub(r.Start))
	}
	if r, _ := RunningAt(w, zone, at(2026, 10, 25, 1, 0)); r.End.Sub(r.Start) != 9*time.Hour {
		t.Errorf("autumn run %s", r.End.Sub(r.Start))
	}
}

// The days of a weekly window are local days: Monday 00:30 in Berlin is
// Sunday in UTC.
func TestWeeklyWindowUsesLocalDays(t *testing.T) {
	zone := berlin(t)
	w := &Window{Schedule: Weekly, Days: []string{"mon"}, StartTime: "00:15", DurationMin: 30}
	if _, ok := RunningAt(w, zone, time.Date(2026, 7, 6, 0, 30, 0, 0, zone)); !ok {
		t.Error("Monday 00:30 local is not in the window")
	}
	if _, ok := RunningAt(w, time.UTC, time.Date(2026, 7, 6, 0, 30, 0, 0, zone)); ok {
		t.Error("in UTC the same moment is Sunday and must not be in it")
	}
}

// A cron window starts when the expression matches in its zone and runs
// its length on the wall clock.
func TestCronWindow(t *testing.T) {
	zone := berlin(t)
	w := &Window{Schedule: Cron, Cron: "0 1 * * sun", DurationMin: 180}
	if _, ok := RunningAt(w, zone, time.Date(2026, 3, 29, 3, 30, 0, 0, zone)); !ok {
		t.Error("Sunday 03:30 local after the spring change is not in the 01:00 + 3 h window")
	}
	if _, ok := RunningAt(w, zone, time.Date(2026, 3, 29, 4, 0, 0, 0, zone)); ok {
		t.Error("04:00 local is past its end")
	}
	if _, ok := RunningAt(w, zone, time.Date(2026, 3, 28, 2, 0, 0, 0, zone)); ok {
		t.Error("a Saturday is in a Sunday window")
	}
}

// A cron window whose start falls into the hour the clocks skip runs
// after the change, as a weekly window does (03:30 for 02:30).
func TestCronWindowInTheSkippedHour(t *testing.T) {
	zone := berlin(t)
	cron := &Window{Schedule: Cron, Cron: "30 2 * * *", DurationMin: 30}
	weekly := &Window{Schedule: Weekly, Days: []string{"sun"}, StartTime: "02:30", DurationMin: 30}
	at := time.Date(2026, 3, 29, 3, 45, 0, 0, zone)
	for name, w := range map[string]*Window{"cron": cron, "weekly": weekly} {
		run, ok := RunningAt(w, zone, at)
		if !ok {
			t.Errorf("%s: 03:45 on 29 March is not in the window", name)
			continue
		}
		if got := run.Start.In(zone).Format("15:04 MST"); got != "03:30 CEST" {
			t.Errorf("%s: the run starts at %s", name, got)
		}
	}
}

// The grace time follows the end of a run; a cut ends a run early or
// extends it.
func TestGraceAndCut(t *testing.T) {
	start := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	w := &Window{Schedule: Once, StartMS: httpx.MilliTime(start.UnixMilli()), EndMS: httpx.MilliTime(start.Add(time.Hour).UnixMilli()), GraceMin: 15}
	if _, ok := HoldRun(w, time.UTC, start.Add(70*time.Minute)); !ok {
		t.Error("10 minutes after the end is in the grace time")
	}
	if _, ok := HoldRun(w, time.UTC, start.Add(75*time.Minute)); ok {
		t.Error("15 minutes after the end is past the grace time")
	}
	if _, ok := RunningAt(w, time.UTC, start.Add(70*time.Minute)); ok {
		t.Error("the grace time is no run")
	}
	weekly := &Window{Schedule: Weekly, Days: []string{"sat"}, StartTime: "10:00", DurationMin: 60}
	weekly.CutFromMS, weekly.CutToMS = start.UnixMilli(), start.Add(20*time.Minute).UnixMilli()
	if _, ok := RunningAt(weekly, time.UTC, start.Add(30*time.Minute)); ok {
		t.Error("a run ended at 10:20 still runs at 10:30")
	}
	if _, ok := RunningAt(weekly, time.UTC, start.Add(7*24*time.Hour+30*time.Minute)); !ok {
		t.Error("the end applies to the next week's run too")
	}
}

func TestScheduleCheck(t *testing.T) {
	for _, s := range []Schedule{
		{Kind: Once},
		{Kind: Once, StartMS: 10, EndMS: 5},
		{Kind: Weekly, StartTime: "22:00", DurationMin: 60},
		{Kind: Weekly, Days: []string{"mon"}, StartTime: "25:00", DurationMin: 60},
		{Kind: Weekly, Days: []string{"mon"}, StartTime: "22:00", DurationMin: 0},
		{Kind: Cron, Cron: "61 * * * *", DurationMin: 60},
		{Kind: "sometimes"},
	} {
		if s.Check() == nil {
			t.Errorf("%+v passes", s)
		}
	}
	if days, err := ParseDays("Sunday, mon,tue"); err != nil || len(days) != 3 || days[0] != "mon" || days[2] != "sun" {
		t.Errorf("days %v %v", days, err)
	}
}

// A repeating window's run that was extended runs, holds and is listed
// until its new end, also once its own end and grace time are past.
func TestAnExtendedRepeatingRunLastsUntilItsNewEnd(t *testing.T) {
	start := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC) // a Saturday
	for _, w := range []*Window{
		{Schedule: Weekly, Days: []string{"sat"}, StartTime: "10:00", DurationMin: 60, GraceMin: 5},
		{Schedule: Cron, Cron: "0 10 * * 6", DurationMin: 60, GraceMin: 5},
	} {
		// Extended at 10:50 by two hours: until 12:50
		w.CutFromMS, w.CutToMS = start.UnixMilli(), start.Add(170*time.Minute).UnixMilli()
		at := start.Add(150 * time.Minute) // 12:30
		if r, ok := RunningAt(w, time.UTC, at); !ok || r.End.UnixMilli() != w.CutToMS {
			t.Errorf("%s: the run extended to 12:50 runs at 12:30: %v %v", w.Schedule, r, ok)
		}
		if _, ok := HoldRun(w, time.UTC, at); !ok {
			t.Errorf("%s: the run extended to 12:50 holds at 12:30", w.Schedule)
		}
		if _, ok := HoldRun(w, time.UTC, start.Add(172*time.Minute)); !ok {
			t.Errorf("%s: 12:52 is in the grace time after 12:50", w.Schedule)
		}
		if _, ok := HoldRun(w, time.UTC, start.Add(176*time.Minute)); ok {
			t.Errorf("%s: 12:56 is past the grace time", w.Schedule)
		}
		if r, ok := NextRun(w, time.UTC, at); !ok || !r.Start.Equal(start) {
			t.Errorf("%s: the next run at 12:30 is the one that runs: %v %v", w.Schedule, r, ok)
		}
	}
}

// Quiet hours need an end other than their start, also when the two are
// written differently ("8:00" and "08:00" are the same time): otherwise
// they ran a whole day.
func TestQuietHoursEndOtherThanStart(t *testing.T) {
	for _, c := range []struct {
		start, end string
		ok         bool
	}{
		{"08:00", "08:00", false},
		{"8:00", "08:00", false},
		{"08:00", "8:00", false},
		{"8:00", "08:30", true},
		{"22:00", "07:00", true},
	} {
		q := &QuietHours{Days: []string{"mon"}, StartTime: c.start, EndTime: c.end, Summary: SummarySend}
		if err := q.Check(); (err == nil) != c.ok {
			t.Errorf("%s to %s: %v, want ok %v", c.start, c.end, err, c.ok)
		}
	}
}
