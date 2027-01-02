package failures

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestAFailureIsSaidOnceAnHour(t *testing.T) {
	var l Log
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	note := func(want string, err error) {
		t.Helper()
		if got := l.Note(err, now); got != want {
			t.Errorf("%s: %q, want %q", now.Format("15:04:05"), got, want)
		}
	}
	locked, full := errors.New("database is locked"), errors.New("disk is full")
	note("", nil)
	note("database is locked", locked)
	// Every two seconds for an hour: nothing
	for range 1799 {
		now = now.Add(2 * time.Second)
		note("", locked)
	}
	now = now.Add(2 * time.Second)
	note("database is locked (1799 more since the last line)", locked)
	// Another error is said at once, and the two don't take turns in the log
	note("disk is full", full)
	note("", locked)
	note("", full)
	note("works again after 1804 failed tries", nil)
	note("", nil)
	// and the next failure is the first again
	note("database is locked", locked)
	note("works again after 1 failed try", nil)
}

// A connection has another port with each try, which is no other error.
func TestNumbersMakeNoOtherError(t *testing.T) {
	var l Log
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	for port := range 100 {
		err := fmt.Errorf("read tcp 10.0.0.1:%d->10.0.0.5:5432: connection reset by peer", 40000+port)
		if got := l.Note(err, now); (got != "") != (port == 0) {
			t.Fatalf("try %d: %q", port, got)
		}
	}
}
