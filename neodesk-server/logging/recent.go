package logging

import (
	"bytes"
	"io"
	"slices"
	"sync"
)

// recentLines is how many lines of the log Recent keeps.
const recentLines = 200

var (
	recentMu sync.Mutex
	recent   []string
)

// Recent is the last n lines this process wrote to its log, at most
// recentLines, as they were written. It serves where the log can't be read
// back, such as a container's output.
func Recent(n int) []string {
	recentMu.Lock()
	defer recentMu.Unlock()
	return slices.Clone(recent[max(0, len(recent)-n):])
}

// recentWriter keeps the lines that go to out for Recent.
type recentWriter struct{ out io.Writer }

func (w recentWriter) Write(p []byte) (int, error) {
	recentMu.Lock()
	for line := range bytes.Lines(p) {
		if len(recent) == recentLines {
			recent = slices.Delete(recent, 0, 1)
		}
		recent = append(recent, string(bytes.TrimRight(line, "\r\n")))
	}
	recentMu.Unlock()
	return w.out.Write(p)
}
