package kit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

type logLine struct{ level, line string }

// capture makes l hand its lines to the returned list.
func captureLog(l *Logger) *[]logLine {
	var lines []logLine
	l.out = func(level, line string) { lines = append(lines, logLine{level, line}) }
	return &lines
}

// The vectors are a fixed recording of the Node console's lib/logger.js
// (console/auditlog/testdata/logger.json).
type loggerVectors struct {
	Parts []struct {
		In  string `json:"in"`
		Out string `json:"out"`
	} `json:"parts"`
}

func loadLoggerVectors(t *testing.T) loggerVectors {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "auditlog", "testdata", "logger.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file loggerVectors
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	return file
}

var logLevelNames = []string{"error", "warn", "info", "debug"}

func TestLoggerPartsAgainstNode(t *testing.T) {
	vectors := loadLoggerVectors(t).Parts
	if len(vectors) < 1000 {
		t.Fatalf("%d vectors, want at least 1000", len(vectors))
	}
	logger := NewLogger("debug", false)
	lines := captureLog(logger)
	changed := 0
	for _, v := range vectors {
		*lines = nil
		logger.Info(v.In)
		if len(*lines) != 1 {
			t.Fatalf("Info(%q) prints %q", v.In, *lines)
		}
		got := (*lines)[0].line
		// AL5: where the word before a quoted name holds the name, Node
		// shortened the word; the console shortens the quoted name and
		// prints the word as it is
		if kept := wordsBeforeShortenedNames(v.In); len(kept) > 0 {
			changed++
			for _, word := range kept {
				if !strings.Contains(got, word) {
					t.Errorf("Info(%q) prints %q without %q (Node prints %q)", v.In, got, word, v.Out)
				}
			}
			if got == v.Out {
				t.Errorf("Info(%q) prints %q as Node does", v.In, got)
			}
			continue
		}
		if got != v.Out {
			t.Errorf("Info(%q) prints %q, Node prints %q", v.In, got, v.Out)
		}
	}
	if changed == 0 {
		t.Error("no vector changes with AL5")
	}
}

// wordsBeforeShortenedNames lists, for each match of logNameAfterWord in a
// log text whose name shows up in the match before its quotes, the text
// from the word to the opening quote: what Node shortened in place of the
// name (BUGS.md AL5).
func wordsBeforeShortenedNames(text string) []string {
	s := auditlog.SanitizeLogValue(text)
	var words []string
	for _, m := range logNameAfterWord.FindAllStringSubmatchIndex(s, -1) {
		if strings.Index(s[m[0]:m[1]], s[m[2]:m[3]]) < m[2]-m[0] {
			words = append(words, s[m[0]:m[2]])
		}
	}
	return words
}

// TestLoggerMasksTheQuotedNameNotTheWordBeforeIt: the first pass shortens
// the quoted name between its quotes, also when the word before it holds
// the name (BUGS.md AL5).
func TestLoggerMasksTheQuotedNameNotTheWordBeforeIt(t *testing.T) {
	logger := NewLogger("debug", false)
	lines := captureLog(logger)
	for in, want := range map[string]string{
		"Login failed for 'or'":               "Login failed for '***'",
		"Login failed: user 'user' not found": "Login failed: user 'u***r' not found",
		"Login failed for ' '":                "Login failed for '(empty)'",
		"Login failed for 'alice'":            "Login failed for 'a***e'",
		"account 'count' and for 'fo'":        "account 'c***t' and for '***'",
	} {
		*lines = nil
		logger.Info(in)
		if len(*lines) != 1 || (*lines)[0].line != want {
			t.Errorf("Info(%q) prints %q, want %q", in, *lines, want)
		}
	}
}

func TestLoggerLevels(t *testing.T) {
	cases := []struct {
		raw        string
		production bool
		want       string
	}{
		{"", false, "info"},
		{"", true, "warn"},
		{"error", false, "error"},
		{"warn", false, "warn"},
		{"info", true, "info"},
		{"debug", true, "debug"},
		{" DEBUG\n", true, "debug"},
		{"\ufeffError\u00a0", false, "error"},
		{"warning", false, "info"},
		{"verbose", true, "warn"},
		// Only ASCII letters change case: U+0130 is no "i".
		{"\u0130NFO", true, "warn"},
		{"\u0085debug", false, "info"},
	}
	for _, c := range cases {
		if got := NewLogger(c.raw, c.production).Level(); got != c.want {
			t.Errorf("NewLogger(%q, %v).Level() = %q, want %q", c.raw, c.production, got, c.want)
		}
	}

	printed := map[string]string{"error": "error", "warn": "error,warn", "info": "error,warn,info", "debug": "error,warn,info,debug"}
	for level, want := range printed {
		root := NewLogger(level, false)
		for _, logger := range []*Logger{root, root.Child("P")} {
			lines := captureLog(logger)
			logger.Debug("m")
			logger.Info("m")
			logger.Warn("m")
			logger.Error("m")
			got := map[string]bool{}
			for _, line := range *lines {
				got[line.level] = true
			}
			var names []string
			for _, name := range logLevelNames {
				if got[name] {
					names = append(names, name)
				}
			}
			if strings.Join(names, ",") != want || len(*lines) != len(names) {
				t.Errorf("level %s, component %s prints %v, want %s", level, logger.component(), *lines, want)
			}
		}
	}
}

func TestLoggerArguments(t *testing.T) {
	cases := []struct {
		name string
		args []any
		want string
	}{
		{"strings joined with a space", []any{"a", "b", "", "c"}, "a b  c"},
		{"no arguments", nil, ""},
		{"line breaks", []any{"one\r\ntwo\u2028three"}, `one\n\ntwo\nthree`},
		{"name after a word", []any{"Login successful for 'alice'"}, "Login successful for 'a***e'"},
		{"name alone", []any{"'alice' signed in"}, "'a***e' signed in"},
		{"short name", []any{"user 'al' and 'x'"}, "user '***' and 'x'"},
		{"the quoted name, not the word before it", []any{"for 'or'"}, "for '***'"},
		{"name with spaces around", []any{"for ' bob '"}, "for 'b***b'"},
		{"role and provider words stay", []any{"role 'Admin' provider 'local' hash 'bcrypt' and 'PBKDF2-SHA256'"}, "role 'Admin' provider 'l***l' hash 'bcrypt' and 'PBKDF2-SHA256'"},
		{"paths, addresses and settings stay", []any{"file '/etc/x' host 'a.b' at '10:30' env 'NEODESK_API_KEY' kind 'hash type'"}, "file '/etc/x' host 'a.b' at '10:30' env 'NEODESK_API_KEY' kind 'hash type'"},
		{"64 code units", []any{"'" + strings.Repeat("a", 64) + "' '" + strings.Repeat("b", 65) + "'"}, "'a***a' '" + strings.Repeat("b", 65) + "'"},
		{"an emoji is two code units", []any{"'\U0001F600'ab'cd'"}, "'\U0001F600'ab'***'"},
		{"the closing quote opens nothing", []any{"'alice'bob'carol'"}, "'a***e'bob'c***l'"},
		{"only ASCII letters fold", []any{"u\u017fer 'alice bob' '\u212a\u212a'"}, "u\u017fer 'alice bob' '\u212a\u212a'"},
		{"an error prints its message", []any{"sync failed:", errors.New("no row for 'alice'\nnext")}, `sync failed: no row for 'a***e'\nnext`},
		{"other values", []any{"user id", 12, ":", true, 1.5, nil}, "user id 12 : true 1.5 <nil>"},
		{"other values keep one line", []any{[]string{"a\nb"}}, `[a\nb]`},
		{"a percent sign is no format", []any{"100%s done", "x", "%d"}, "100%s done x %d"},
	}
	for _, c := range cases {
		logger := NewLogger("info", false)
		lines := captureLog(logger)
		logger.Info(c.args...)
		if len(*lines) != 1 || (*lines)[0].line != c.want {
			t.Errorf("%s: Info(%q) prints %q, want %q", c.name, c.args, *lines, c.want)
		}
	}
}

// Without the hook the lines go through the logging package, which reads
// the level of a line from its first word.
func TestLoggerWritesThroughLogging(t *testing.T) {
	var buf bytes.Buffer
	writer, flags := log.Writer(), log.Flags()
	log.SetOutput(logging.NewJSONWriter(&buf))
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(writer)
		log.SetFlags(flags)
	})

	root := NewLogger("debug", false)
	root.Error("database is gone")
	root.Warn("slow answer:", 1200, "ms")
	root.Info("listening for 'alice'")
	root.Debug("cache hit")
	root.Child("AUTH").Warn("lockout")
	root.Child("AUTH").Info("100% done")
	NewLogger("warn", false).Info("dropped")

	type entry struct {
		Level     string `json:"level"`
		Component string `json:"component"`
		Message   string `json:"message"`
	}
	var got []entry
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var e entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		got = append(got, e)
	}
	want := []entry{
		{"error", "console", "ERROR: database is gone"},
		{"warn", "console", "WARN: slow answer: 1200 ms"},
		{"info", "console", "listening for 'a***e'"},
		{"debug", "console", "DEBUG: cache hit"},
		{"warn", "AUTH", "WARN: lockout"},
		{"info", "AUTH", "100% done"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("logged\n%v\nwant\n%v", got, want)
	}
}

// A child logger's line that starts with its own prefix, as the sign-in
// code writes "[AUTH] ..." on the AUTH logger, goes out with it once
// (#635). Another prefix, or one later in the line, stays.
func TestChildLoggerPrintsItsPrefixOnce(t *testing.T) {
	logger := NewLogger("debug", false).Child("AUTH")
	lines := captureLog(logger)
	logger.Info("[AUTH] Default admin user created")
	logger.Info("[MAIL] queued")
	logger.Info("seen [AUTH] later")
	want := []logLine{{"info", "Default admin user created"}, {"info", "[MAIL] queued"}, {"info", "seen [AUTH] later"}}
	if len(*lines) != len(want) {
		t.Fatalf("lines %q", *lines)
	}
	for i := range want {
		if (*lines)[i] != want[i] {
			t.Errorf("line %d: %q, want %q", i, (*lines)[i], want[i])
		}
	}
}
