package formatscan

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The rules. Each finding names one.
const (
	// A %.2f-style verb in a string that also holds a unit or a currency:
	// fmt.Sprintf("%.1f MB", n), fmt.Sprintf("%.2f EUR", amount).
	ruleFloatUnit = "float-unit"
	// Size, rate or percent text built by hand: n + " MB",
	// fmt.Sprintf("%d KB", n), fmt.Sprintf("%d%%", p).
	ruleUnitText = "unit-text"
	// strconv number formatting in a file that writes mail or PDF text.
	ruleItoaText = "itoa-text"
	// A time layout for people ("Jan 2, 2006", "15:04", "02.01.2006")
	// passed to Format outside package humanize.
	ruleTimeLayout = "time-layout"
	// A Go duration string for people: time.Since(t) or d.Round(time.Second)
	// handed to a fmt or log print ("1m30s").
	ruleDurationText = "duration-text"
	// A read of the zone of the process: time.Local or a .Local() call.
	// The server schedules and counts days in the server's time zone
	// (package serverzone) and keeps stored times in UTC.
	ruleTimeLocal = "time-local"
)

// textFiles write mail and PDF text for people, where a number must come
// from humanize. The mail layout (brandmail's render.go, pixel sizes in
// HTML) is not text. CSV writers are not listed: CSV values are data,
// written with "." and no grouping (STANDARD.md section 8).
var textFiles = []string{
	"billing/export.go",
	"console/brandmail/when.go",
	"console/integrations/channels/message.go",
	"console/mail/notify.go",
	"console/mail/summary.go",
	"console/onboard/mail.go",
	"console/passwordlinks/mail.go",
	"console/routes/chat/mail.go",
	"console/routes/impersonate/mail.go",
	"console/routes/internal/accountmail/accountmail.go",
	"console/routes/internal/emailchange/emailchange.go",
	"console/routes/reports/schedule_run.go",
	"console/routes/tickets/mail.go",
	"console/routes/users/expiry.go",
	"console/routes/users/inactive.go",
	"console/routes/users/sweep.go",
	"console/securityalerts/mail.go",
	"console/securitymail/notices.go",
	"console/securitymail/securitymail.go",
}

// skipped are directories the scan leaves out: the formatter itself,
// test data and this guard.
var skipped = map[string]bool{
	"humanize":            true,
	"internal/formatscan": true,
}

var (
	floatVerb = regexp.MustCompile(`%[-+# 0]*(\d+|\*)?\.(\d+|\*)?f`)
	unitWord  = `B|KB|kB|MB|GB|TB|KiB|MiB|GiB|TiB|bps|kbps|Kbps|Mbps|Gbps|kbit|Mbit|Gbit|kbit/s|Mbit/s|Gbit/s|B/s|kB/s|KB/s|MB/s|GB/s`
	currency  = `EUR|USD|GBP|CHF|PLN|JPY|CNY|CAD|AUD|NZD|SEK|NOK|DKK|CZK|HUF|RON|TRY|UAH|INR|BRL|MXN|ZAR|SGD|HKD|KRW|AED|SAR|ILS|THB|IDR|VND|RUB`
	// next to a float verb: a unit, a currency, ms, or a typed percent sign
	unitOrMoney = regexp.MustCompile(`%%|€|£|¥|₹|₺|\$|zł|\b(?:` + unitWord + `|ms|` + currency + `)\b`)
	// a number verb followed by a unit or a typed percent sign
	numberThenUnit = regexp.MustCompile(`%[-+# 0]*\d*[dvsgf] ?(?:(?:` + unitWord + `)\b|%%)`)
	// a string that starts with a unit, to be glued to a number
	unitSuffix = regexp.MustCompile(`^(?: B\b| ?(?:KB|kB|MB|GB|TB|KiB|MiB|GiB|TiB|bps|kbps|Kbps|Mbps|Gbps|kbit/s|Mbit/s|Gbit/s|B/s|kB/s|KB/s|MB/s|GB/s)\b)`)
	// a percent sign to be glued to a number written by strconv or fmt
	// (a "%" glued to other text is a LIKE pattern)
	percentSuffix = regexp.MustCompile(`^ ?%`)
)

// peopleTimeConsts are the time package's layouts for people.
var peopleTimeConsts = map[string]bool{
	"Kitchen": true, "Stamp": true, "StampMilli": true, "StampMicro": true, "StampNano": true,
	"ANSIC": true, "UnixDate": true, "RubyDate": true,
}

// anyDateLayout reports whether a Go time layout writes a date or a time
// of day at all; in a file that writes text for people even an ISO date
// is text for people.
func anyDateLayout(s string) bool {
	return strings.Contains(s, "2006") || strings.Contains(s, "15:04") || strings.Contains(s, "Jan")
}

// peopleLayout reports whether a Go time layout writes a date or time the
// way people read it. ISO dates ("2006-01-02", "20060102", RFC 3339)
// and file name stamps are machine layouts.
func peopleLayout(s string) bool {
	names := regexp.MustCompile(`Jan|Mon|PM|pm|_2`).MatchString(s)
	if names {
		return true
	}
	// An ISO date with hours and minutes but no seconds is a time shown to
	// people ("2006-01-02 15:04 UTC" in an audit sentence); with seconds it
	// is SQLite's text.
	if i := strings.Index(s, "2006-01-02 15:04"); i >= 0 && !strings.HasPrefix(s[i+len("2006-01-02 15:04"):], ":05") {
		return true
	}
	if strings.Contains(s, "2006-01-02") || strings.Contains(s, "01-02T") || strings.Contains(s, "20060102") || strings.Contains(s, "150405") {
		return false
	}
	for _, people := range []string{"02.01.2006", "2.1.2006", "01/02/2006", "02/01/2006", "1/2/2006", "2/1/2006", "01/02/06", "02.01.06", "15:04", "3:04", "03:04"} {
		if strings.Contains(s, people) {
			return true
		}
	}
	return false
}

type finding struct {
	path string
	line int
	rule string
	text string
}

// scanFile finds the rule breaks in one Go source file. path is relative
// to the server module, with slashes.
func scanFile(path string, src []byte) ([]finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	if ast.IsGenerated(file) {
		return nil, nil
	}
	ok := map[int]bool{}
	for _, group := range file.Comments {
		for _, c := range group.List {
			if strings.Contains(c.Text, "formatscan:ok") {
				line := fset.Position(c.Pos()).Line
				ok[line], ok[line+1] = true, true
			}
		}
	}
	var out []finding
	add := func(n ast.Node, rule string) {
		pos := fset.Position(n.Pos())
		if ok[pos.Line] {
			return
		}
		text := string(src[pos.Offset:fset.Position(n.End()).Offset])
		if len(text) > 80 {
			text = text[:80] + "..."
		}
		out = append(out, finding{path, pos.Line, rule, text})
	}

	strconvName := ""
	timeNames := map[string]bool{}
	for _, imp := range file.Imports {
		if imp.Path.Value == `"strconv"` {
			strconvName = "strconv"
			if imp.Name != nil {
				strconvName = imp.Name.Name
			}
		}
		if imp.Path.Value == `"time"` {
			name := "time"
			if imp.Name != nil {
				name = imp.Name.Name
			}
			timeNames[name] = true
		}
	}
	peopleText := false
	for _, f := range textFiles {
		if f == path {
			peopleText = true
		}
	}

	// String constants and variables by name, for layouts passed by name.
	named := map[string]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		spec, isSpec := n.(*ast.ValueSpec)
		if !isSpec {
			return true
		}
		for i, name := range spec.Names {
			if i < len(spec.Values) {
				if s, isString := stringLit(spec.Values[i]); isString {
					named[name.Name] = s
				}
			}
		}
		return true
	})

	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BasicLit:
			s, isString := stringLit(n)
			if !isString {
				return true
			}
			// verbs become a space, so "%.2fms" reads as " ms"
			if floatVerb.MatchString(s) && unitOrMoney.MatchString(floatVerb.ReplaceAllString(s, " ")) {
				add(n, ruleFloatUnit)
			} else if numberThenUnit.MatchString(s) {
				add(n, ruleUnitText)
			}
		case *ast.BinaryExpr:
			if n.Op != token.ADD {
				return true
			}
			_, leftLit := stringLit(n.X)
			right, rightLit := stringLit(n.Y)
			if rightLit && !leftLit && unitSuffix.MatchString(right) {
				add(n, ruleUnitText)
			} else if rightLit && percentSuffix.MatchString(right) && numberCall(n.X, strconvName) {
				add(n, ruleUnitText)
			}
		case *ast.SelectorExpr:
			if pkg, isIdent := n.X.(*ast.Ident); isIdent && timeNames[pkg.Name] && n.Sel.Name == "Local" {
				add(n, ruleTimeLocal)
			}
		case *ast.CallExpr:
			sel, isSel := n.Fun.(*ast.SelectorExpr)
			if !isSel {
				return true
			}
			if sel.Sel.Name == "Local" && len(n.Args) == 0 {
				add(n, ruleTimeLocal)
			}
			if pkg, isIdent := sel.X.(*ast.Ident); isIdent && durationText(path) && (pkg.Name == "fmt" || pkg.Name == "log") && (strings.Contains(sel.Sel.Name, "rint") || sel.Sel.Name == "Errorf") {
				for _, arg := range n.Args {
					if goDuration(arg, timeNames) {
						add(arg, ruleDurationText)
					}
				}
			}
			if pkg, isIdent := sel.X.(*ast.Ident); isIdent && peopleText && strconvName != "" && pkg.Name == strconvName {
				switch sel.Sel.Name {
				case "Itoa", "FormatInt", "FormatUint", "FormatFloat", "AppendInt", "AppendUint", "AppendFloat":
					add(n, ruleItoaText)
				}
			}
			var layout ast.Expr
			switch {
			case sel.Sel.Name == "Format" && len(n.Args) == 1:
				layout = n.Args[0]
			case sel.Sel.Name == "AppendFormat" && len(n.Args) == 2:
				layout = n.Args[1]
			default:
				return true
			}
			forPeople := peopleLayout
			if peopleText {
				forPeople = func(s string) bool { return peopleLayout(s) || anyDateLayout(s) }
			}
			switch l := layout.(type) {
			case *ast.BasicLit:
				if s, _ := stringLit(l); forPeople(s) {
					add(n, ruleTimeLayout)
				}
			case *ast.Ident:
				if s, has := named[l.Name]; has && forPeople(s) {
					add(n, ruleTimeLayout)
				}
			case *ast.SelectorExpr:
				if pkg, isIdent := l.X.(*ast.Ident); isIdent && pkg.Name == "time" && peopleTimeConsts[l.Sel.Name] {
					add(n, ruleTimeLayout)
				}
			}
		}
		return true
	})
	return out, nil
}

// durationText reports whether a file writes text for people where a Go
// duration string would show: mail and PDF text and the command lines.
func durationText(path string) bool {
	for _, f := range textFiles {
		if f == path {
			return true
		}
	}
	return strings.HasPrefix(path, "ndcli/") || strings.HasPrefix(path, "cli/")
}

// numberCall reports whether e writes a number as text: a strconv
// function or fmt.Sprint.
func numberCall(e ast.Expr, strconvName string) bool {
	call, isCall := e.(*ast.CallExpr)
	if !isCall {
		return false
	}
	sel, isSel := call.Fun.(*ast.SelectorExpr)
	if !isSel {
		return false
	}
	pkg, isIdent := sel.X.(*ast.Ident)
	return isIdent && (strconvName != "" && pkg.Name == strconvName || pkg.Name == "fmt" && strings.HasPrefix(sel.Sel.Name, "Sprint"))
}

// goDuration reports whether e is a time.Duration that prints as Go
// writes durations: time.Since(t), time.Until(t), or a .Round or
// .Truncate to a time unit.
func goDuration(e ast.Expr, timeNames map[string]bool) bool {
	call, isCall := e.(*ast.CallExpr)
	if !isCall {
		return false
	}
	sel, isSel := call.Fun.(*ast.SelectorExpr)
	if !isSel {
		return false
	}
	if pkg, isIdent := sel.X.(*ast.Ident); isIdent && timeNames[pkg.Name] && (sel.Sel.Name == "Since" || sel.Sel.Name == "Until") {
		return true
	}
	if (sel.Sel.Name == "Round" || sel.Sel.Name == "Truncate") && len(call.Args) == 1 {
		if unit, isSel := call.Args[0].(*ast.SelectorExpr); isSel {
			if pkg, isIdent := unit.X.(*ast.Ident); isIdent && timeNames[pkg.Name] {
				return true
			}
		}
	}
	return false
}

func stringLit(e ast.Expr) (string, bool) {
	lit, isLit := e.(*ast.BasicLit)
	if !isLit || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return s, true
}

// moduleRoot is the neodesk-server directory.
func moduleRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("no go.mod in %s", root)
	}
	return root
}

// scanTree scans every non-test Go file of the server.
func scanTree(t *testing.T, root string) []finding {
	t.Helper()
	var all []finding
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(strings.TrimPrefix(p, root), string(filepath.Separator)))
		if d.IsDir() {
			if skipped[rel] || d.Name() == "testdata" || d.Name() == "node_modules" || d.Name() == "vendor" || (strings.HasPrefix(d.Name(), ".") && rel != "") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		found, err := scanFile(rel, src)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		all = append(all, found...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// TestNoNewOffenders scans the server: it has no finding.
func TestNoNewOffenders(t *testing.T) {
	for _, f := range scanTree(t, moduleRoot(t)) {
		fix := "format it with package humanize (or mark a machine value with a formatscan:ok comment)"
		if f.rule == ruleTimeLocal {
			fix = "use serverzone.Location() for the server's days and schedules, time.UTC for stored times"
		}
		t.Errorf("%s:%d: %s: %s\n\t%s", f.path, f.line, f.rule, f.text, fix)
	}
}

// Every listed text file exists, so a rename doesn't drop it from the
// itoa-text rule unnoticed.
func TestTextFilesExist(t *testing.T) {
	root := moduleRoot(t)
	for _, f := range textFiles {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(f))); err != nil {
			t.Errorf("text file %s: %v", f, err)
		}
	}
}

// TestRules plants each kind of bypass in a file and checks the scan
// finds it, and that machine formats pass.
func TestRules(t *testing.T) {
	cases := []struct {
		name, path, body string
		want             []string
	}{
		{"money with %.2f", "billing/new.go", `x := fmt.Sprintf("%.2f EUR", amount)`, []string{ruleFloatUnit}},
		{"size with %.1f", "x/new.go", `x := fmt.Sprintf("%.1f MB", n)`, []string{ruleFloatUnit}},
		{"typed percent", "x/new.go", `x := fmt.Sprintf("%.0f%%", p)`, []string{ruleFloatUnit}},
		{"milliseconds", "x/new.go", `x := fmt.Sprintf("took %6.2fms", d)`, []string{ruleFloatUnit}},
		{"dollar", "x/new.go", `x := fmt.Sprintf("$%.2f", d)`, []string{ruleFloatUnit}},
		{"KB with %d", "x/new.go", `x := fmt.Sprintf("%d KB", n)`, []string{ruleUnitText}},
		{"percent with %d", "x/new.go", `x := fmt.Sprintf("%d%%", n)`, []string{ruleUnitText}},
		{"glued unit", "x/new.go", `x := strconv.Itoa(n) + " MB"`, []string{ruleUnitText}},
		{"glued rate", "x/new.go", `x := s + "Mbps"`, []string{ruleUnitText}},
		{"glued bytes", "x/new.go", `x := s + " B"`, []string{ruleUnitText}},
		{"Itoa in a mail", "console/mail/notify.go", `x := strconv.Itoa(n)`, []string{ruleItoaText}},
		{"FormatFloat in the PDF", "billing/export.go", `x := strconv.FormatFloat(f, 'f', 2, 64)`, []string{ruleItoaText}},
		{"US date", "x/new.go", `x := t.Format("Jan 2, 2006")`, []string{ruleTimeLayout}},
		{"clock", "x/new.go", `x := t.Format("15:04")`, []string{ruleTimeLayout}},
		{"German date", "x/new.go", `x := t.Format("02.01.2006 15:04")`, []string{ruleTimeLayout}},
		{"layout by name", "x/new.go", "const layout = \"3:04 PM\"\n\tx := t.Format(layout)", []string{ruleTimeLayout}},
		{"Kitchen", "x/new.go", `x := t.Format(time.Kitchen)`, []string{ruleTimeLayout}},
		{"AppendFormat", "x/new.go", `x := t.AppendFormat(nil, "2 Jan 2006")`, []string{ruleTimeLayout}},
		{"marked machine value", "x/new.go", `x := t.Format("15:04") // formatscan:ok stored as HH:MM`, nil},
		{"Itoa outside text files", "x/new.go", `x := strconv.Itoa(n)`, nil},
		{"RFC 3339", "x/new.go", `x := t.Format(time.RFC3339)`, nil},
		{"ISO date", "x/new.go", `x := t.Format("2006-01-02")`, nil},
		{"ISO without the year", "x/new.go", `x := t.Format("-01-02T15:04:05.000Z")`, nil},
		{"byte counts in a log", "x/new.go", `x := fmt.Sprintf("got %d bytes", n)`, nil},
		{"file name stamp", "x/new.go", `x := t.Format("20060102-150405")`, nil},
		{"SQLite time", "x/new.go", `x := t.Format("2006-01-02 15:04:05")`, nil},
		{"ISO date and clock for people", "x/new.go", `x := t.Format("2006-01-02 15:04")`, []string{ruleTimeLayout}},
		{"float without unit", "x/new.go", `x := fmt.Sprintf("%.3f", f)`, nil},
		{"unit without number", "x/new.go", `x := "max 25 MB"`, nil},
		{"two literals", "x/new.go", `x := "25" + " MB"`, nil},
		{"Parse is input", "x/new.go", `x, _ := time.Parse("15:04", s)`, nil},
		{"the process zone", "x/new.go", `x := time.Local`, []string{ruleTimeLocal}},
		{"a time in the process zone", "x/new.go", `x := t.Local()`, []string{ruleTimeLocal}},
		{"a clock in the process zone", "x/new.go", `x := time.Date(2026, 1, 2, 3, 4, 0, 0, time.Local)`, []string{ruleTimeLocal}},
		{"the server zone", "x/new.go", `x := t.In(serverzone.Location())`, nil},
		{"another package's Local", "x/new.go", `x := other.Local`, nil},
		{"a Local with arguments", "x/new.go", `x := other.Local(1)`, nil},
		{"Local in a comment", "x/new.go", `x := 1 // time.Local is never read`, nil},
		{"glued percent", "x/new.go", `x := strconv.Itoa(n) + "%"`, []string{ruleUnitText}},
		{"glued spaced percent", "x/new.go", `x := fmt.Sprint(n) + " %"`, []string{ruleUnitText}},
		{"LIKE pattern", "x/new.go", `x := "%" + s + "%"`, nil},
		{"ISO date in a mail", "console/mail/notify.go", `x := t.Format("2006-01-02")`, []string{ruleTimeLayout}},
		{"RFC 3339 in a mail", "console/mail/notify.go", `x := t.Format(time.RFC3339)`, nil},
		{"Go duration since", "ndcli/new.go", `x := fmt.Sprintf("took %s", time.Since(t))`, []string{ruleDurationText}},
		{"rounded Go duration", "cli/new.go", `fmt.Printf("ready after %v", d.Round(time.Second))`, []string{ruleDurationText}},
		{"Go duration in a mail", "console/mail/notify.go", `x := fmt.Sprintf("for %s", time.Until(t))`, []string{ruleDurationText}},
		{"Go duration in a log line", "x/new.go", `log.Printf("ready after %s", time.Since(t))`, nil},
		{"duration in milliseconds", "ndcli/new.go", `x := fmt.Sprintf("took %d ms", time.Since(t).Milliseconds())`, nil},
	}
	for _, c := range cases {
		src := "package x\n\nimport (\n\t\"fmt\"\n\t\"strconv\"\n\t\"time\"\n)\n\nfunc f() {\n\t" + c.body + "\n\t_ = x\n}\n"
		found, err := scanFile(c.path, []byte(src))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got []string
		for _, f := range found {
			got = append(got, f.rule)
		}
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: found %v, want %v", c.name, got, c.want)
		}
	}
}
