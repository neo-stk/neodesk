package maintenance

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/cron"
)

// The kinds of schedule a window has.
const (
	// Once runs from StartMS to EndMS. An EndMS of 0 is open: the window
	// of a fleet task runs until the task's last device reported.
	Once = "once"
	// Weekly runs on Days, from StartTime for DurationMin minutes.
	Weekly = "weekly"
	// Cron starts whenever Cron matches and runs DurationMin minutes.
	Cron = "cron"
)

// DefaultGraceMin is the grace time of a window that sets none: how long
// after its end a device in scope may still be offline (or above a
// rule's value) before it raises its alert.
const DefaultGraceMin = 15

// Limits of a window's times.
const (
	// MaxDurationMin is the longest a repeating window runs: one week.
	MaxDurationMin = 7 * 24 * 60
	// MaxGraceMin is the longest grace time: one day.
	MaxGraceMin = 24 * 60
	// MaxOnce is the longest a window that runs once may last.
	MaxOnce = 31 * 24 * time.Hour
	// openTaskLimit ends the window of a fleet task whose devices never
	// all reported.
	openTaskLimit = 24 * time.Hour
)

// weekdays are the names Days takes, Sunday first as time.Weekday counts.
var weekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// Schedule is when a window runs. The times of day are wall-clock times
// in Zone: a window from 22:00 for 8 hours ends at 06:00 local time, also
// in the night the clocks change.
type Schedule struct {
	Kind    string
	StartMS int64
	EndMS   int64
	// Days are weekday names (mon, tue, ...), for Weekly.
	Days []string
	// StartTime is HH:MM, for Weekly.
	StartTime string
	// DurationMin is the length of each run, for Weekly and Cron.
	DurationMin int
	// Cron is a five-field expression, for Cron.
	Cron string
	// Zone is where the times of day are read.
	Zone *time.Location
}

// Run is one time a window runs: from Start to End.
type Run struct {
	Start, End time.Time
}

// Contains reports whether t is in the run.
func (r Run) Contains(t time.Time) bool { return !t.Before(r.Start) && t.Before(r.End) }

// ErrSchedule is returned by Check for a schedule that can't run.
var ErrSchedule = errors.New("invalid schedule")

func scheduleError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrSchedule, fmt.Sprintf(format, args...))
}

// ParseDays reads a list of weekday names (mon,tue or "mon tue"), each
// once, in week order from Monday. Full names and any case are taken.
func ParseDays(text string) ([]string, error) {
	seen := map[int]bool{}
	for _, part := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		found := false
		for i, name := range weekdays {
			if part == name || (len(part) > 3 && strings.HasPrefix(time.Weekday(i).String(), strings.ToUpper(part[:1])+part[1:])) {
				seen[i], found = true, true
			}
		}
		if !found {
			return nil, scheduleError("%q is no day of the week", part)
		}
	}
	var out []string
	for _, i := range []int{1, 2, 3, 4, 5, 6, 0} {
		if seen[i] {
			out = append(out, weekdays[i])
		}
	}
	return out, nil
}

// ParseClock reads HH:MM (24 hours) into hours and minutes.
func ParseClock(text string) (h, m int, err error) {
	hs, ms, ok := strings.Cut(strings.TrimSpace(text), ":")
	if !ok || len(ms) != 2 || len(hs) < 1 || len(hs) > 2 {
		return 0, 0, scheduleError("%q is no time like 22:30", text)
	}
	h, err1 := strconv.Atoi(hs)
	m, err2 := strconv.Atoi(ms)
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, scheduleError("%q is no time like 22:30", text)
	}
	return h, m, nil
}

// Check reports what is wrong with the schedule, nil when it can run.
func (s Schedule) Check() error {
	switch s.Kind {
	case Once:
		if s.StartMS <= 0 {
			return scheduleError("a window needs a start")
		}
		if s.EndMS != 0 && s.EndMS <= s.StartMS {
			return scheduleError("the end has to be after the start")
		}
		if s.EndMS != 0 && time.Duration(s.EndMS-s.StartMS)*time.Millisecond > MaxOnce {
			return scheduleError("a window can last at most 31 days")
		}
	case Weekly:
		if len(s.Days) == 0 {
			return scheduleError("pick at least one day")
		}
		if _, _, err := ParseClock(s.StartTime); err != nil {
			return err
		}
		if err := checkDuration(s.DurationMin); err != nil {
			return err
		}
	case Cron:
		if _, err := cron.Parse(s.Cron); err != nil {
			return scheduleError("%s", err.Error())
		}
		if err := checkDuration(s.DurationMin); err != nil {
			return err
		}
	default:
		return scheduleError("the schedule is once, weekly or cron")
	}
	return nil
}

func checkDuration(min int) error {
	if min < 1 || min > MaxDurationMin {
		return scheduleError("the length is 1 minute to 7 days")
	}
	return nil
}

func (s Schedule) zone() *time.Location {
	if s.Zone == nil {
		return time.UTC
	}
	return s.Zone
}

// addWall adds minutes to t as a clock on the wall would: the date and
// time of day in t's zone move on, and the result is that local time.
func addWall(t time.Time, min int) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute()+min, t.Second(), 0, t.Location())
}

// RunAt is the run that contains t, if any. An open Once window counts
// as running from its start.
func (s Schedule) RunAt(t time.Time) (Run, bool) {
	if s.Kind == Cron {
		// The run that holds t started at most its length (and an hour
		// for a clock change) before t; look at the starts from there on
		sched, err := cron.Parse(s.Cron)
		if err != nil || checkDuration(s.DurationMin) != nil {
			return Run{}, false
		}
		at := t.In(s.zone()).Add(-time.Duration(s.DurationMin+61) * time.Minute)
		for i := 0; i < 200; i++ {
			next := sched.Next(at)
			if next.IsZero() || next.After(t) {
				break
			}
			if r := (Run{next, addWall(next, s.DurationMin)}); r.Contains(t) {
				return r, true
			}
			at = next
		}
		return Run{}, false
	}
	for _, r := range s.Runs(t.Add(-time.Duration(MaxDurationMin+1)*time.Minute), t.Add(time.Minute)) {
		if r.Contains(t) {
			return r, true
		}
	}
	return Run{}, false
}

// Runs are the runs that overlap from..to, in the order they start. An
// open Once window runs until openTaskLimit after its start.
func (s Schedule) Runs(from, to time.Time) []Run {
	var out []Run
	switch s.Kind {
	case Once:
		start := time.UnixMilli(s.StartMS)
		end := time.UnixMilli(s.EndMS)
		if s.EndMS == 0 {
			end = start.Add(openTaskLimit)
		}
		if start.Before(to) && end.After(from) {
			out = append(out, Run{start, end})
		}
	case Weekly:
		h, m, err := ParseClock(s.StartTime)
		if err != nil || checkDuration(s.DurationMin) != nil {
			return nil
		}
		days := map[time.Weekday]bool{}
		for _, d := range s.Days {
			for i, name := range weekdays {
				if d == name {
					days[time.Weekday(i)] = true
				}
			}
		}
		zone := s.zone()
		// Every day whose run can reach into from..to: runs last up to a
		// week, so start a week and a day before from
		day := from.In(zone).AddDate(0, 0, -8)
		day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, zone)
		for !day.After(to) {
			if days[day.Weekday()] {
				start := time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, zone)
				end := addWall(start, s.DurationMin)
				if start.Before(to) && end.After(from) {
					out = append(out, Run{start, end})
				}
			}
			day = time.Date(day.Year(), day.Month(), day.Day()+1, 0, 0, 0, 0, zone)
		}
	case Cron:
		sched, err := cron.Parse(s.Cron)
		if err != nil || checkDuration(s.DurationMin) != nil {
			return nil
		}
		zone := s.zone()
		at := from.In(zone).Add(-time.Duration(s.DurationMin+61) * time.Minute)
		for i := 0; i < 20000; i++ {
			next := sched.Next(at)
			if next.IsZero() || !next.Before(to) {
				break
			}
			end := addWall(next, s.DurationMin)
			if end.After(from) {
				out = append(out, Run{next, end})
			}
			at = next
		}
	}
	return out
}
