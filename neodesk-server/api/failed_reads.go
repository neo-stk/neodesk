package api

import (
	"log"
	"sync"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/internal/failures"
)

// failedReads is the log of the reads the server repeats by itself, one
// failures.Log for each: a read that keeps failing is said once an hour.
type failedReads struct {
	mu   sync.Mutex
	logs map[string]*failures.Log
}

// note takes the outcome of a read, nil for one that worked, and logs it
// after what when there is something to say.
func (f *failedReads) note(what string, err error) {
	f.mu.Lock()
	if f.logs == nil {
		f.logs = map[string]*failures.Log{}
	}
	l := f.logs[what]
	if l == nil {
		l = &failures.Log{}
		f.logs[what] = l
	}
	f.mu.Unlock()
	if line := l.Note(err, time.Now()); line != "" {
		log.Printf("%s: %s", what, line)
	}
}
