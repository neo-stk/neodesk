package cron

import (
	"testing"
	"time"
)

func TestNext(t *testing.T) {
	from := time.Date(2026, 11, 27, 10, 7, 30, 0, time.UTC) // a Friday
	for _, c := range []struct{ expr, want string }{
		{"* * * * *", "2026-11-27 10:08"},
		{"*/5 * * * *", "2026-11-27 10:10"},
		{"0 * * * *", "2026-11-27 11:00"},
		{"30 2 * * *", "2026-11-28 02:30"},
		{"0 9 * * mon-fri", "2026-11-30 09:00"},
		{"0 9 * * 1-5", "2026-11-30 09:00"},
		{"0 0 * * 0", "2026-11-29 00:00"},
		{"0 0 * * 7", "2026-11-29 00:00"},
		{"0 0 1 * *", "2026-12-01 00:00"},
		{"15 10 27 11 *", "2026-11-27 10:15"},
		{"5 10 27 11 *", "2027-11-27 10:05"},
		{"0 0 29 2 *", "2028-02-29 00:00"},
		{"10/20 * * * *", "2026-11-27 10:10"},
		{"0 8-18/4 * * *", "2026-11-27 12:00"},
		{"0 0 1,15 jan,jul *", "2027-01-01 00:00"},
		// Day of month or day of week when both are set
		{"0 0 13 * fri", "2026-12-04 00:00"},
	} {
		s, err := Parse(c.expr)
		if err != nil {
			t.Errorf("%s: %v", c.expr, err)
			continue
		}
		if got := s.Next(from).Format("2006-01-02 15:04"); got != c.want {
			t.Errorf("%s: next %s, want %s", c.expr, got, c.want)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for _, expr := range []string{
		"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8",
		"*/0 * * * *", "5-1 * * * *", "a * * * *", "1,,2 * * * *", "0 0 30 2 *", "0 0 31 4 *",
	} {
		if _, err := Parse(expr); err == nil {
			t.Errorf("%q was accepted", expr)
		}
	}
}

func TestMatches(t *testing.T) {
	s, err := Parse("30 14 * * *")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Matches(time.Date(2026, 1, 2, 14, 30, 59, 0, time.UTC)) || s.Matches(time.Date(2026, 1, 2, 14, 31, 0, 0, time.UTC)) {
		t.Error("Matches is off")
	}
}

func TestNextKeepsTheLocation(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	s, _ := Parse("0 3 * * *")
	// 2026-03-29: the clocks go from 02:00 to 03:00 in Berlin
	got := s.Next(time.Date(2026, 3, 28, 12, 0, 0, 0, berlin))
	if got.Format("2006-01-02 15:04 MST") != "2026-03-29 03:00 CEST" {
		t.Errorf("next %s", got.Format("2006-01-02 15:04 MST"))
	}
}

// A time the clocks skip runs after the change, as far into the new hour
// as it lay in the skipped one; the other days stay as they are.
func TestNextRunsSkippedTimesAfterTheChange(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	const layout = "2006-01-02 15:04 MST"
	cases := []struct {
		expr  string
		after time.Time
		want  []string
	}{
		// 2026-03-29: the clocks go from 02:00 to 03:00 in Berlin
		{"30 2 * * *", time.Date(2026, 3, 28, 12, 0, 0, 0, berlin),
			[]string{"2026-03-29 03:30 CEST", "2026-03-30 02:30 CEST"}},
		{"0 2 * * sun", time.Date(2026, 3, 28, 12, 0, 0, 0, berlin),
			[]string{"2026-03-29 03:00 CEST", "2026-04-05 02:00 CEST"}},
		// a time in the skipped hour and one after it on the same night
		{"30 2,3 * * *", time.Date(2026, 3, 29, 1, 0, 0, 0, berlin),
			[]string{"2026-03-29 03:30 CEST", "2026-03-30 02:30 CEST"}},
		{"*/30 * * * *", time.Date(2026, 3, 29, 1, 15, 0, 0, berlin),
			[]string{"2026-03-29 01:30 CET", "2026-03-29 03:00 CEST", "2026-03-29 03:30 CEST", "2026-03-29 04:00 CEST"}},
		// the clocks going back repeat 02:00 to 03:00, which runs once
		{"30 2 * * *", time.Date(2026, 10, 24, 12, 0, 0, 0, berlin),
			[]string{"2026-10-25 02:30 CET", "2026-10-26 02:30 CET"}},
	}
	for _, c := range cases {
		s, err := Parse(c.expr)
		if err != nil {
			t.Fatal(err)
		}
		at := c.after
		for i, want := range c.want {
			at = s.Next(at)
			if got := at.Format(layout); got != want {
				t.Errorf("%q after %s: run %d at %s, want %s", c.expr, c.after.Format(layout), i+1, got, want)
				break
			}
		}
	}
}

// Due is true in the minute a run starts, also when a clock change moved it.
func TestDue(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	s, _ := Parse("30 2 * * *")
	for _, c := range []struct {
		at   time.Time
		want bool
	}{
		{time.Date(2026, 3, 28, 2, 30, 20, 0, berlin), true},
		{time.Date(2026, 3, 28, 3, 30, 0, 0, berlin), false},
		{time.Date(2026, 3, 29, 3, 30, 40, 0, berlin), true},
		{time.Date(2026, 3, 29, 3, 31, 0, 0, berlin), false},
		{time.Date(2026, 3, 30, 3, 30, 0, 0, berlin), false},
		{time.Date(2026, 3, 30, 2, 30, 0, 0, berlin), true},
	} {
		if got := s.Due(c.at); got != c.want {
			t.Errorf("Due(%s) = %v, want %v", c.at.Format("2006-01-02 15:04:05 MST"), got, c.want)
		}
	}
}

// Jumping to midnight of the next day or month must still move forward when
// a clock change skips 00:00 (for example in America/Santiago).
func TestNextAdvancesAcrossSkippedMidnight(t *testing.T) {
	santiago, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Skip(err)
	}
	for _, tc := range []struct {
		expr  string
		after time.Time
		want  string
	}{
		// 2026-09-06 00:00 is skipped in America/Santiago (clocks jump to 01:00).
		{"0 9 * * sun", time.Date(2026, 8, 30, 9, 1, 0, 0, santiago), "2026-09-06 09:00"},
		{"0 0 * * sun", time.Date(2026, 8, 30, 9, 1, 0, 0, santiago), "2026-09-06 01:00"},
	} {
		s, err := Parse(tc.expr)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan time.Time, 1)
		go func() { done <- s.Next(tc.after) }()
		select {
		case got := <-done:
			if got.Format("2006-01-02 15:04") != tc.want {
				t.Errorf("%q: next = %s, want %s", tc.expr, got.Format("2006-01-02 15:04 MST"), tc.want)
			}
		case <-time.After(time.Second):
			t.Fatalf("%q: Next stalled on a skipped midnight", tc.expr)
		}
	}
}
