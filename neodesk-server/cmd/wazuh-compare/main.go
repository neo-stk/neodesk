// Command wazuh-compare holds the catalogue's ledger of rule ids and its
// field table to the ones on main: an offset may not move or vanish, a
// field may not change its type (catalogue.CompareLedgers and
// catalogue.CompareFields). contrib/wazuh/check.sh runs it with main's
// catalogue folder:
//
//	go run ./cmd/wazuh-compare -main /tmp/main/neodesk-server/console/wazuh/catalogue
//
// The field table is Go code, so main's is read by building main's
// catalogue sources in a scratch module (they import only the standard
// library) and printing its Fields as JSON.
//
// With -vectors it also checks the pack's vector file against the
// catalogue: every catalogue vector is in it exactly once as a row vector
// with its offset, level and groups, sent both as a JSON line and as a
// syslog line, and there are no others, so the check that sends the file
// to Wazuh can't get shorter with the generator.
//
// Exit status 0 when nothing breaks, 1 when something does, 2 when the
// comparison couldn't run.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

func main() {
	mainDir := flag.String("main", "", "main's console/wazuh/catalogue folder")
	ledger := flag.String("ledger", "console/wazuh/catalogue/testdata/rule-ids.tsv", "this change's ledger")
	vectors := flag.String("vectors", "", "the pack's vector file to hold to the catalogue")
	flag.Parse()
	if *mainDir == "" || flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: wazuh-compare -main DIR [-ledger FILE]")
		os.Exit(2)
	}
	problems, summary, err := compare(*mainDir, *ledger)
	if err != nil {
		fmt.Fprintln(os.Stderr, "wazuh-compare:", err)
		os.Exit(2)
	}
	if *vectors != "" {
		more, line, err := compareVectors(*vectors)
		if err != nil {
			fmt.Fprintln(os.Stderr, "wazuh-compare:", err)
			os.Exit(2)
		}
		problems = append(problems, more...)
		summary += "\n" + line
	}
	for _, p := range problems {
		fmt.Println("FAIL", p)
	}
	fmt.Println(summary)
	if len(problems) > 0 {
		os.Exit(1)
	}
}

func compare(mainDir, ledgerPath string) ([]string, string, error) {
	older, err := readLedger(filepath.Join(mainDir, "testdata", "rule-ids.tsv"))
	if err != nil {
		return nil, "", fmt.Errorf("main's ledger: %w", err)
	}
	newer, err := readLedger(ledgerPath)
	if err != nil {
		return nil, "", fmt.Errorf("this change's ledger: %w", err)
	}
	oldFields, err := mainFields(mainDir)
	if err != nil {
		return nil, "", fmt.Errorf("main's field table: %w", err)
	}
	var problems []string
	for _, p := range catalogue.CompareLedgers(older, newer) {
		problems = append(problems, "ledger: "+p)
	}
	for _, p := range catalogue.CompareFields(oldFields, catalogue.Fields()) {
		problems = append(problems, "field table: "+p)
	}
	summary := fmt.Sprintf("compared with main: ledger %d lines on main, %d now; field table %d fields on main, %d now; %d problems",
		len(older), len(newer), len(oldFields), len(catalogue.Fields()), len(problems))
	return problems, summary, nil
}

func readLedger(path string) ([]catalogue.LedgerEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return catalogue.ParseLedger(f)
}

// mainFields builds main's catalogue in a scratch module and reads its
// field table.
func mainFields(dir string) ([]catalogue.Field, error) {
	work, err := os.MkdirTemp("", "wazuh-compare-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	pkg := filepath.Join(work, "catalogue")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	copied := 0
	for _, e := range entries {
		name := e.Name()
		// The Go sources and the files they embed (device-events.json);
		// no tests, no folders
		if e.IsDir() || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if err := copyFile(filepath.Join(dir, name), filepath.Join(pkg, name)); err != nil {
			return nil, err
		}
		if strings.HasSuffix(name, ".go") {
			copied++
		}
	}
	if copied == 0 {
		return nil, fmt.Errorf("no Go files in %s", dir)
	}
	files := map[string]string{
		"go.mod": "module maincatalogue\n\ngo 1.26.0\n",
		"dump/main.go": `package main

import (
	"encoding/json"
	"os"

	"maincatalogue/catalogue"
)

func main() {
	if err := json.NewEncoder(os.Stdout).Encode(catalogue.Fields()); err != nil {
		panic(err)
	}
}
`,
	}
	for name, body := range files {
		p := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return nil, err
		}
	}
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	if _, err := os.Stat(gobin); err != nil {
		gobin = "go"
	}
	cmd := exec.Command(gobin, "run", "./dump")
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("building main's catalogue: %v: %s", err, stderr.String())
	}
	var fields []catalogue.Field
	if err := json.Unmarshal(out.Bytes(), &fields); err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		return nil, fmt.Errorf("main's catalogue has no fields")
	}
	return fields, nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// compareVectors holds the row vectors of a vector file to the catalogue.
func compareVectors(path string) ([]string, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	type vector struct {
		Name   string   `json:"name"`
		Case   string   `json:"case"`
		Offset int      `json:"offset"`
		Level  int      `json:"level"`
		Groups []string `json:"groups"`
		Modes  []string `json:"modes"`
		// Location is the file a device row's line comes from: the device
		// audit file, read only as JSON
		Location string `json:"location"`
	}
	inFile := map[string]vector{}
	rows := 0
	var problems []string
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var v vector
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			return nil, "", fmt.Errorf("%s line %d: %v", path, i+1, err)
		}
		if v.Case != "row" {
			continue
		}
		rows++
		if _, dup := inFile[v.Name]; dup {
			problems = append(problems, fmt.Sprintf("vectors: %s is in %s twice", v.Name, filepath.Base(path)))
		}
		switch {
		case v.Location != "":
			if v.Location != catalogue.DeviceAuditPath || len(v.Modes) != 1 || v.Modes[0] != "json" {
				problems = append(problems, fmt.Sprintf("vectors: %s comes from %s as %v; a device row's vector is a JSON line of %s",
					v.Name, v.Location, v.Modes, catalogue.DeviceAuditPath))
			}
		case len(v.Modes) > 0 && !(slices.Contains(v.Modes, "json") && slices.Contains(v.Modes, "syslog")):
			problems = append(problems, fmt.Sprintf("vectors: %s runs only as %v; a catalogue vector runs as a JSON line and as a syslog line",
				v.Name, v.Modes))
		}
		inFile[v.Name] = v
	}
	want := catalogue.Vectors()
	seen := map[string]bool{}
	for _, cv := range want {
		name := string(cv.Kind) + " " + cv.Key
		seen[name] = true
		v, ok := inFile[name]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("vectors: %s is in the catalogue but not in %s", name, filepath.Base(path)))
		case v.Offset != cv.Offset || v.Level != cv.Level || strings.Join(v.Groups, ",") != strings.Join(cv.Groups, ","):
			problems = append(problems, fmt.Sprintf("vectors: %s expects offset %d level %d groups %v, the catalogue %d %d %v",
				name, v.Offset, v.Level, v.Groups, cv.Offset, cv.Level, cv.Groups))
		}
	}
	for name := range inFile {
		if !seen[name] {
			problems = append(problems, fmt.Sprintf("vectors: %s is in %s but not in the catalogue", name, filepath.Base(path)))
		}
	}
	if rows != len(want) {
		problems = append(problems, fmt.Sprintf("vectors: %d catalogue vectors in %s, %d in the catalogue", rows, filepath.Base(path), len(want)))
	}
	return problems, fmt.Sprintf("vectors: %d catalogue vectors in the file, %d in the catalogue", rows, len(want)), nil
}
