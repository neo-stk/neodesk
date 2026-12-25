//go:build linux

package servermgmt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"unicode/utf16"
)

// nodeFiles is testdata/node_files.json, recorded from the old console's
// serverManagement.js (testdata/README.md).
type nodeFiles struct {
	Tree      [][]any `json:"tree"`
	Scenarios []struct {
		Name  string            `json:"name"`
		Env   map[string]string `json:"env"`
		Cwd   string            `json:"cwd"`
		Steps []struct {
			Op     string `json:"op"`
			Args   []any  `json:"args"`
			Result any    `json:"result"`
			Error  string `json:"error"`
			Tree   any    `json:"tree"`
		} `json:"steps"`
	} `json:"scenarios"`
}

// buildTree makes the oracle's tree in base.
func buildTree(t *testing.T, base string, tree [][]any) {
	t.Helper()
	for _, entry := range tree {
		kind, rel := entry[0].(string), entry[1].(string)
		full := filepath.Join(base, rel)
		var err error
		switch kind {
		case "dir":
			err = os.Mkdir(full, 0o777)
		case "file":
			extra := entry[2].(map[string]any)
			var data []byte
			switch {
			case extra["text"] != nil:
				data = []byte(extra["text"].(string))
			case extra["hex"] != nil:
				data, err = hex.DecodeString(extra["hex"].(string))
			default:
				rep := extra["repeat"].([]any)
				n := int64(rep[1].(float64))
				data = []byte(strings.Repeat(rep[0].(string), int(decimalSize(n))))
				if decimalSize(n) != n {
					movedFiles["{B}/"+rel] = true
				}
				if tail, ok := extra["tail"].(string); ok {
					more, _ := hex.DecodeString(tail)
					data = append(data, more...)
				}
			}
			if err == nil {
				err = os.WriteFile(full, data, 0o666)
			}
			if mode, ok := extra["mode"].(float64); ok && err == nil {
				err = os.Chmod(full, fileMode(uint32(mode)))
			}
		case "link":
			err = os.Symlink(entry[2].(string), full)
		case "sparse":
			if err = os.WriteFile(full, nil, 0o666); err == nil {
				err = os.Truncate(full, decimalSize(int64(entry[2].(float64))))
				if n := int64(entry[2].(float64)); decimalSize(n) != n {
					movedFiles["{B}/"+rel] = true
				}
			}
		case "fifo":
			err = syscall.Mkfifo(full, 0o666)
		}
		if err != nil {
			t.Fatalf("build %s %s: %v", kind, rel, err)
		}
	}
}

// fileMode turns permission bits with setuid, setgid and sticky into an
// os.FileMode.
func fileMode(bits uint32) os.FileMode {
	m := os.FileMode(bits & 0o777)
	if bits&0o4000 != 0 {
		m |= os.ModeSetuid
	}
	if bits&0o2000 != 0 {
		m |= os.ModeSetgid
	}
	if bits&0o1000 != 0 {
		m |= os.ModeSticky
	}
	return m
}

// treeSnapshot is the oracle's snapshot(): every entry below base with
// its kind, and size, permission bits and content hash or link target.
func treeSnapshot(t *testing.T, base string) []any {
	t.Helper()
	out := []any{}
	var walk func(dir string)
	walk = func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		sort.Strings(names)
		for _, name := range names {
			full := filepath.Join(dir, name)
			rel, _ := filepath.Rel(base, full)
			info, err := os.Lstat(full)
			if err != nil {
				t.Fatalf("lstat %s: %v", full, err)
			}
			st := info.Sys().(*syscall.Stat_t)
			bits := float64(st.Mode & 0o7777)
			switch {
			case info.Mode()&os.ModeSymlink != 0:
				target, _ := os.Readlink(full)
				out = append(out, []any{rel, "link", target})
			case info.IsDir():
				out = append(out, []any{rel, "dir", bits})
				walk(full)
			case info.Mode()&os.ModeNamedPipe != 0:
				out = append(out, []any{rel, "fifo"})
			default:
				data, _ := os.ReadFile(full)
				sum := sha256.Sum256(data)
				out = append(out, []any{rel, "file", float64(info.Size()), bits, hex.EncodeToString(sum[:])[:16]})
			}
		}
	}
	if _, err := os.Stat(base); err == nil {
		walk(base)
	}
	return out
}

var isoFormat = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`)

// normalize makes a result comparable with the recording: {B} for the
// base, the fixed folders by their real names, a file's time by its
// format, a folder's size and the test's own user and group ids as the
// recording's root, and a long content by its length, hash and start.
func normalize(v any, base, sys string, uid, gid float64) any {
	switch x := v.(type) {
	case string:
		x = strings.ReplaceAll(x, sys, "")
		return strings.ReplaceAll(x, base, "{B}")
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normalize(e, base, sys, uid, gid)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[k] = normalize(e, base, sys, uid, gid)
		}
		if m, ok := out["mtime"].(string); ok && isoFormat.MatchString(m) {
			out["mtime"] = "<time>"
		}
		// Node named the size without its unit (the formats standard) and
		// the flags in camelCase (docs/api-renames-4.0.0.md)
		for old, name := range map[string]string{"size": "size_bytes", "isDirectory": "is_directory", "isFile": "is_file", "isSymlink": "is_symlink", "isBinary": "is_binary"} {
			if v, ok := out[old]; ok {
				out[name] = v
				delete(out, old)
			}
		}
		if dir, _ := out["is_directory"].(bool); dir {
			if _, ok := out["size_bytes"].(float64); ok {
				out["size_bytes"] = "<size>"
			}
		}
		for _, key := range []string{"uid", "gid"} {
			if n, ok := out[key].(float64); ok && (key == "uid" && n == uid || key == "gid" && n == gid) {
				out[key] = 0.0
			}
		}
		if c, ok := out["content"].(string); ok {
			units := utf16.Encode([]rune(c))
			if len(units) > 2000 {
				sum := sha256.Sum256([]byte(c))
				out["content"] = map[string]any{
					"length": float64(len(units)), "sha256": hex.EncodeToString(sum[:]), "head": string(utf16.Decode(units[:100])),
				}
			}
		}
		return out
	}
	return v
}

// fileChange is a step of the recording that the Go file browser answers
// otherwise on purpose, fixing the bug it names.
type fileChange struct {
	bug string
	// err is the error the step gives now; result makes the answer it
	// gives now from the recorded one, in the recording's form ({B} for
	// the base)
	err    string
	result func(recorded any) any
}

// fileChanges are the steps of the recording where the Go file browser
// differs on purpose, by scenario and step:
//
//   - SM13: without NEODESK_PATH, RUSTDESK_DIR and RUSTDESK_PATH the
//     server's folder is /opt/neodesk, as for the update and management
//     routes, not /opt/rustdesk.
//   - dangling: a link whose missing target lies outside the folders is
//     treated like any other link out of them: not listed, not read.
var fileChanges = map[string]map[int]fileChange{
	"standard reads": {
		1:  {bug: "dangling", result: withoutDanglingOut},
		2:  {bug: "dangling", result: withoutDanglingOut},
		3:  {bug: "dangling", result: withoutDanglingOut},
		14: {bug: "dangling", err: "Path outside allowed directory roots"},
		41: {bug: "dangling", result: withoutDanglingOut},
		81: {bug: "dangling", err: "Path outside allowed directory roots"},
	},
	"roots by default": {
		0: {bug: "SM13", result: serverDefault},
		3: {bug: "SM13", err: "Path outside allowed directory roots"},
	},
	"roots, empty values":          {0: {bug: "SM13", result: serverDefault}},
	"roots, temp folder from TMP":  {0: {bug: "SM13", result: serverDefault}},
	"roots, temp folder from TEMP": {0: {bug: "SM13", result: serverDefault}},
	"roots, temp folder /":         {0: {bug: "SM13", result: serverDefault}},
}

// answer is a change's answer that does not depend on the recorded one.
func answer(v any) func(any) any { return func(any) any { return v } }

// withoutDanglingOut is a recorded folder without its link dangling-out.
func withoutDanglingOut(recorded any) any {
	out := maps.Clone(recorded.(map[string]any))
	out["items"] = slices.DeleteFunc(slices.Clone(out["items"].([]any)), func(item any) bool {
		return item.(map[string]any)["name"] == "dangling-out"
	})
	return out
}

// serverDefault is a recorded pair of folder lists with /opt/neodesk as
// the server's default folder.
func serverDefault(recorded any) any {
	out := map[string]any{}
	for key, list := range recorded.(map[string]any) {
		var dirs []any
		for _, dir := range list.([]any) {
			if dir == "/opt/rustdesk" {
				dir = "/opt/neodesk"
			}
			dirs = append(dirs, dir)
		}
		out[key] = dirs
	}
	return out
}

// changeOps are the calls of the recording that changed files. The file
// browser only lists and reads (A194), so they are not replayed, and the
// folder lists hold only the folders it may read. The scenarios in
// changeScenarios were about changes, and their lists and reads look at
// what the changes made, so none of their steps is replayed.
var (
	changeOps       = map[string]bool{"write": true, "mkdir": true, "rename": true, "delete": true}
	changeScenarios = map[string]bool{"writes": true, "folders": true, "renames": true, "deletes": true, "the filesystem root writable": true}
)

// TestNodeFileVectors replays every call the oracle made of the old
// serverManagement.js on the same tree and the same environment but the
// changes (changeOps): folder lists, list and read must answer the same
// values and errors and leave the tree as it was, except where fileChanges
// says otherwise.
func TestNodeFileVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/node_files.json")
	if err != nil {
		t.Fatal(err)
	}
	var rec nodeFiles
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	uid, gid := float64(os.Getuid()), float64(os.Getgid())
	steps := 0
	for _, sc := range rec.Scenarios {
		if changeScenarios[sc.Name] {
			continue
		}
		t.Run(sc.Name, func(t *testing.T) {
			// The tree in b, the folders every install may read in sys. The
			// folder's name must not hold a comma, which separates folders
			// in the environment.
			root, err := os.MkdirTemp("", "smfiles")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(root) })
			base, sys := filepath.Join(root, "b"), filepath.Join(root, "sys")
			if err := os.Mkdir(base, 0o777); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{"var/log", "tmp", "var/tmp"} {
				if err := os.MkdirAll(filepath.Join(sys, dir), 0o777); err != nil {
					t.Fatal(err)
				}
			}
			buildTree(t, base, rec.Tree)
			real := func(a any) string {
				if m, ok := a.(map[string]any); ok {
					rep := m["repeat"].([]any)
					return strings.Repeat(rep[0].(string), int(decimalSize(int64(rep[1].(float64)))))
				}
				return strings.ReplaceAll(a.(string), "{B}", base)
			}
			env := map[string]string{}
			for k, v := range sc.Env {
				env[k] = real(v)
			}
			s := New(Options{
				Getenv: func(k string) string { return env[k] }, WorkDir: real(sc.Cwd), GOOS: "linux",
				LogDir: sys + "/var/log", TempDirs: []string{sys + "/tmp", sys + "/var/tmp"},
			})
			start := normalize(treeSnapshot(t, base), base, sys, uid, gid)
			for i, step := range sc.Steps {
				if changeOps[step.Op] {
					continue
				}
				steps++
				change, changed := fileChanges[sc.Name][i]
				wantErr, wantResult := step.Error, step.Result
				if changed {
					if change.err != "" {
						wantErr, wantResult = change.err, nil
					}
					if change.result != nil {
						wantErr, wantResult = "", change.result(step.Result)
					}
				}
				if step.Op == "roots" {
					wantResult = map[string]any{"read": wantResult.(map[string]any)["read"]}
				}
				args := make([]string, len(step.Args))
				for j, a := range step.Args {
					args[j] = real(a)
				}
				var result any
				switch step.Op {
				case "roots":
					result = map[string]any{"read": s.ReadRoots()}
					err = nil
				case "list":
					result, err = s.ListDirectory(args[0])
				case "read":
					result, err = s.ReadFilePreview(args[0])
				default:
					t.Fatalf("unknown op %s", step.Op)
				}
				where := fmt.Sprintf("step %d: %s %q", i, step.Op, step.Args)
				if changed {
					where += " (changed by " + change.bug + ")"
				}
				if wantErr != "" || err != nil {
					got := ""
					if err != nil {
						got = normalize(err.Error(), base, sys, uid, gid).(string)
					}
					if got != wantErr {
						t.Errorf("%s: error %q, want %q", where, got, wantErr)
					}
				} else {
					b, _ := json.Marshal(result)
					var got any
					_ = json.Unmarshal(b, &got)
					got = normalize(got, base, sys, uid, gid)
					want := withMovedFiles(normalize(wantResult, "\x00", "\x01", -1, -1), got)
					if !reflect.DeepEqual(got, want) {
						gb, _ := json.Marshal(got)
						wb, _ := json.Marshal(want)
						t.Errorf("%s:\n got %.1500s\nwant %.1500s", where, gb, wb)
					}
				}
			}
			if got := normalize(treeSnapshot(t, base), base, sys, uid, gid); !reflect.DeepEqual(got, start) {
				gb, _ := json.Marshal(got)
				wb, _ := json.Marshal(start)
				t.Errorf("the tree changed\n got %.3000s\nwant %.3000s", gb, wb)
			}
		})
	}
	if steps < 140 {
		t.Errorf("only %d steps replayed", steps)
	}
}

// decimalSize moves a recorded file size next to one of Node's binary
// limits (8 MiB to edit a file, 256 KiB of a preview) to the same
// distance from the decimal limit of today (FileMaxBytes, 8 MB;
// ReadPreviewBytes, 256 kB), so the steps at a limit keep testing it.
func decimalSize(n int64) int64 {
	for _, l := range [][2]int64{{8 << 20, FileMaxBytes}, {256 << 10, ReadPreviewBytes}} {
		if n >= l[0]-16 && n <= l[0]+16 {
			return n - l[0] + l[1]
		}
	}
	return n
}

// movedFiles are the files decimalSize moved to a decimal limit, by their
// path as the results write it.
var movedFiles = map[string]bool{}

// withMovedFiles is Node's result with what it says of a file decimalSize
// moved taken from this run's result: its size in a listing, its content
// in a read. Node's numbers are of the file at the binary limit, which
// this run does not hold.
func withMovedFiles(want, got any) any {
	gotOf := map[string]map[string]any{}
	var collect func(v any)
	collect = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if path, ok := x["path"].(string); ok && movedFiles[path] {
				gotOf[path] = x
			}
			for _, item := range x {
				collect(item)
			}
		case []any:
			for _, item := range x {
				collect(item)
			}
		}
	}
	collect(got)
	var fix func(v any) any
	fix = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			out := map[string]any{}
			for k, item := range x {
				out[k] = fix(item)
			}
			if path, ok := x["path"].(string); ok && movedFiles[path] {
				if g, ok := gotOf[path]; ok {
					for _, k := range []string{"size_bytes", "size", "content", "truncated"} {
						if _, has := x[k]; has {
							out[k] = g[k]
						}
					}
				}
			}
			return out
		case []any:
			out := make([]any, len(x))
			for i, item := range x {
				out[i] = fix(item)
			}
			return out
		}
		return v
	}
	return fix(want)
}
