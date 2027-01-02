// Package failures thins out the log of something that is tried again and
// again: a feed that runs every two seconds says what is wrong, without
// filling the disk with it.
package failures

import (
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Every is the shortest time between two lines about the same error.
const Every = time.Hour

// mostKnown is how many errors a Log tells apart. More than that are
// forgotten together, and said again.
const mostKnown = 32

// Log is the log of one thing that is tried again and again. The zero
// value is ready to use.
type Log struct {
	mu    sync.Mutex
	known map[string]*known
	tries int
}

// known is an error that was said since the last try that worked.
type known struct {
	said time.Time
	left int
}

// Note takes the outcome of a try and returns the line to log, "" for
// none: an error the first time it comes, then once every Every with the
// number of tries left out since, and a line when it works again after an
// error. Errors that differ only in their numbers, such as the port of a
// connection, are one error.
func (l *Log) Note(err error, now time.Time) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil {
		if l.tries == 0 {
			return ""
		}
		line := fmt.Sprintf("works again after %d failed tries", l.tries)
		if l.tries == 1 {
			line = "works again after 1 failed try"
		}
		l.known, l.tries = nil, 0
		return line
	}
	l.tries++
	key := strings.Map(func(r rune) rune {
		if unicode.IsDigit(r) {
			return -1
		}
		return r
	}, err.Error())
	k := l.known[key]
	if k != nil && now.Sub(k.said) < Every {
		k.left++
		return ""
	}
	if k == nil {
		if l.known == nil || len(l.known) >= mostKnown {
			l.known = map[string]*known{}
		}
		k = &known{}
		l.known[key] = k
	}
	line := err.Error()
	if k.left > 0 {
		line = fmt.Sprintf("%s (%d more since the last line)", line, k.left)
	}
	k.said, k.left = now, 0
	return line
}
