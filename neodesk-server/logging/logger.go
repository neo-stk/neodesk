// Package logging provides structured log formatting for NeoDesk server.
// Supports "text" (one line per entry, starting with its time) and "json"
// (structured JSON lines). JSON format outputs one JSON object per line
// with timestamp, level, and message fields. Times are UTC, RFC 3339 with
// milliseconds, in both.
package logging

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"
)

// Format represents the log output format.
type Format string

const (
	FormatText Format = "text"
	FormatJSON Format = "json"
)

// JSONWriter is an io.Writer that converts log lines to JSON format.
// It implements io.Writer so it can be used as log.SetOutput target.
type JSONWriter struct {
	mu  sync.Mutex
	out io.Writer
}

// jsonEntry represents a single structured log entry.
type jsonEntry struct {
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Component string `json:"component,omitempty"`
	Message   string `json:"message"`
}

// NewJSONWriter creates a new JSON log writer wrapping the given output.
func NewJSONWriter(out io.Writer) *JSONWriter {
	return &JSONWriter{out: out}
}

// Write implements io.Writer. Parses the log line and outputs JSON.
// Expected input format from log.Printf: "2026/02/22 10:30:45.123456 [component] message"
// The stdlib logger adds the timestamp prefix; we parse it and emit JSON.
func (w *JSONWriter) Write(p []byte) (n int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	line := strings.TrimSpace(string(p))
	if line == "" {
		return len(p), nil
	}

	entry := jsonEntry{
		Timestamp: Timestamp(time.Now()),
		Level:     "info",
	}

	// Strip stdlib timestamp prefix if present (e.g., "2026/02/22 10:30:45.123456 ")
	msg := stripTimestamp(line)

	// Extract component from [brackets]
	if idx := strings.Index(msg, "["); idx >= 0 {
		if end := strings.Index(msg[idx:], "]"); end >= 0 {
			entry.Component = msg[idx+1 : idx+end]
			msg = strings.TrimSpace(msg[idx+end+1:])
		}
	}

	// Detect log level from message content
	entry.Level = detectLevel(msg)
	entry.Message = msg

	data, err := json.Marshal(entry)
	if err != nil {
		// Fallback: write raw line
		return w.out.Write(p)
	}
	data = append(data, '\n')
	_, err = w.out.Write(data)
	return len(p), err
}

// stripTimestamp removes the stdlib log timestamp prefix.
// Handles formats: "2006/01/02 15:04:05 " and "2006/01/02 15:04:05.000000 "
func stripTimestamp(s string) string {
	// Look for date pattern at start: YYYY/MM/DD HH:MM:SS
	if len(s) < 20 {
		return s
	}
	// Check if starts with a date-like pattern
	if s[4] == '/' && s[7] == '/' && s[10] == ' ' && s[13] == ':' && s[16] == ':' {
		// Find end of timestamp (after seconds or microseconds)
		idx := 19 // "2006/01/02 15:04:05"
		if idx < len(s) && s[idx] == '.' {
			// Skip microseconds
			for idx < len(s) && s[idx] != ' ' {
				idx++
			}
		}
		if idx < len(s) && s[idx] == ' ' {
			return s[idx+1:]
		}
	}
	return s
}

// detectLevel infers the log level from message keywords.
func detectLevel(msg string) string {
	upper := strings.ToUpper(msg)
	switch {
	case strings.HasPrefix(upper, "FATAL"):
		return "fatal"
	case strings.HasPrefix(upper, "ERROR"), strings.Contains(upper, " ERROR:"), strings.Contains(upper, " ERROR "):
		return "error"
	case strings.HasPrefix(upper, "WARN"), strings.Contains(upper, " WARN:"), strings.Contains(upper, " WARN "):
		return "warn"
	case strings.HasPrefix(upper, "DEBUG"), strings.Contains(upper, " DEBUG:"):
		return "debug"
	default:
		return "info"
	}
}

// destination is where Setup sends the log: standard error, or the
// writer SetDestination gave (the Windows service's log file).
var (
	destinationMu sync.Mutex
	destination   io.Writer
)

// SetDestination makes Setup write the log to w instead of standard
// error; nil goes back to standard error. A process without standard
// error, such as a Windows service, sets it before Setup.
func SetDestination(w io.Writer) {
	destinationMu.Lock()
	defer destinationMu.Unlock()
	destination = w
}

func currentDestination() io.Writer {
	destinationMu.Lock()
	defer destinationMu.Unlock()
	if destination != nil {
		return destination
	}
	return os.Stderr
}

// Setup configures the global logger based on the format and minimum level strings.
// level: error | warn | info | debug (default info).
// Returns a cleanup function (currently a no-op, reserved for future use).
func Setup(format string, level string) func() {
	setupTo(currentDestination(), format, level)
	return func() {}
}

// setupTo is Setup with the log written to w. The level filter reads each
// line as the server wrote it, also in JSON, before it becomes JSON.
func setupTo(w io.Writer, format string, level string) {
	w = recentWriter{w}
	minLevel := ParseLevel(level)
	switch Format(strings.ToLower(format)) {
	case FormatJSON:
		log.SetOutput(&levelFilter{minLevel: minLevel, inner: NewJSONWriter(w)})
		log.SetFlags(0) // No stdlib prefix — JSONWriter handles timestamps
	default:
		// The standard logger's own prefix is the local time of the
		// process; the line gets a UTC time from stampWriter instead
		log.SetOutput(&levelFilter{minLevel: minLevel, inner: &stampWriter{out: w}})
		log.SetFlags(0)
	}
}

// TimestampLayout is the time of a log line: RFC 3339 in UTC with
// milliseconds, "2026-12-02T14:03:05.123Z", in text and JSON mode.
const TimestampLayout = "2006-01-02T15:04:05.000Z07:00"

// Timestamp is t as a log line writes it (TimestampLayout).
func Timestamp(t time.Time) string {
	return t.UTC().Format(TimestampLayout)
}

// stampWriter starts each line of the text log with its time.
type stampWriter struct {
	mu  sync.Mutex
	out io.Writer
}

func (w *stampWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := make([]byte, 0, len(TimestampLayout)+1+len(p))
	line = append(line, Timestamp(time.Now())...)
	line = append(line, ' ')
	line = append(line, p...)
	if _, err := w.out.Write(line); err != nil {
		return 0, err
	}
	return len(p), nil
}

// ParseLevel normalizes a log level string (error, warn, info, debug).
func ParseLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "error", "fatal":
		return "error"
	case "warn", "warning":
		return "warn"
	case "debug":
		return "debug"
	default:
		return "info"
	}
}

func levelRank(level string) int {
	switch strings.ToLower(level) {
	case "fatal", "error":
		return 0
	case "warn", "warning":
		return 1
	case "debug":
		return 3
	default:
		return 2
	}
}

func shouldEmit(msgLevel, minLevel string) bool {
	return levelRank(msgLevel) <= levelRank(minLevel)
}

// levelFilter drops log lines below the configured minimum level.
type levelFilter struct {
	minLevel string
	inner    io.Writer
}

func (f *levelFilter) Write(p []byte) (n int, err error) {
	line := strings.TrimSpace(string(p))
	if line == "" {
		return len(p), nil
	}
	msg := stripTimestamp(line)
	if !shouldEmit(detectLevel(msg), f.minLevel) {
		return len(p), nil
	}
	return f.inner.Write(p)
}

// Logf is a helper for structured logging with component prefix.
func Logf(component, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Printf("[%s] %s", component, msg)
}
