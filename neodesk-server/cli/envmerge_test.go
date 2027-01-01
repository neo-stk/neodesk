package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/managedconfig"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
)

type fileState struct {
	Base64 string `json:"base64"`
	Mode   int    `json:"mode"`
	Dir    bool   `json:"dir"`
}

type envMergeCase struct {
	Name       string                `json:"name"`
	Template   string                `json:"template"`
	Target     *string               `json:"target"`
	Files      map[string]string     `json:"files"`
	Args       []string              `json:"args"`
	Env        map[string]string     `json:"env"`
	SubstEnv   bool                  `json:"substEnv"`
	Status     int                   `json:"status"`
	Stdout     string                `json:"stdout"`
	Stderr     string                `json:"stderr"`
	StderrKind string                `json:"stderrKind"`
	After      map[string]*fileState `json:"after"`
}

// testEnv is an Env with the given variables and captured streams.
func testEnv(vars map[string]string) (Env, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return Env{
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
		Getenv: func(k string) string { return vars[k] }, GOOS: runtime.GOOS,
	}, &out, &errOut
}

func mustDecode(t *testing.T, s string) []byte {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// compareFiles checks the files a run left against what Node left.
func compareFiles(t *testing.T, name, dir string, want map[string]*fileState, root ...string) {
	t.Helper()
	for file, state := range want {
		full := filepath.Join(dir, file)
		info, err := os.Stat(full)
		if state == nil {
			if err == nil {
				t.Errorf("%s: %s exists, Node left none", name, file)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %s: %v", name, file, err)
			continue
		}
		if state.Dir != info.IsDir() {
			t.Errorf("%s: %s is a folder: %v, in Node %v", name, file, info.IsDir(), state.Dir)
			continue
		}
		if state.Dir {
			continue
		}
		got, _ := os.ReadFile(full)
		for _, r := range root {
			got = bytes.ReplaceAll(got, []byte(r), []byte("{ROOT}"))
		}
		if wantBytes := mustDecode(t, state.Base64); !bytes.Equal(got, wantBytes) {
			t.Errorf("%s: %s\n got %q\nwant %q", name, file, clipText(string(got)), clipText(string(wantBytes)))
		}
		if runtime.GOOS != "windows" && int(info.Mode().Perm()) != state.Mode {
			t.Errorf("%s: %s mode %o, Node %o", name, file, info.Mode().Perm(), state.Mode)
		}
	}
}

func clipText(s string) string {
	if len(s) > 300 {
		return s[:300] + "..."
	}
	return s
}

// Every recorded run of merge-env.js (and of write-installer-env-subst.js
// before it, replayed as --subst-env) gives the same exit status, the
// same JSON and the same files, byte for byte and with the same mode. A
// substitution file goes in as --subst arguments; a run whose file holds
// anything but texts is left out, no installer wrote one.
func TestEnvMergeLikeNode(t *testing.T) {
	var recorded struct {
		Templates map[string]string `json:"templates"`
		Cases     []envMergeCase    `json:"cases"`
	}
	readVectors(t, "envmerge", &recorded)
	if len(recorded.Cases) < 300 {
		t.Fatalf("only %d cases", len(recorded.Cases))
	}
	kinds, left := map[string]int{}, 0
	for _, c := range recorded.Cases {
		dir := t.TempDir()
		target := filepath.Join(dir, ".env")
		switch {
		case c.Target == nil:
		case *c.Target == "DIRECTORY":
			if err := os.Mkdir(target, 0o755); err != nil {
				t.Fatal(err)
			}
		default:
			if err := os.WriteFile(target, mustDecode(t, *c.Target), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for file, content := range c.Files {
			if err := os.WriteFile(filepath.Join(dir, file), mustDecode(t, content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		var args []string
		skip := false
		for i := 0; i < len(c.Args); i++ {
			if c.SubstEnv && c.Args[i] == "--subst-file" {
				args = append(args, "--subst-env")
				i++
				continue
			}
			if c.Args[i] == "--subst-file" && i+1 < len(c.Args) {
				i++
				texts, ok := substTexts(mustDecode(t, c.Files[strings.TrimPrefix(c.Args[i], "{DIR}/")]))
				args, skip = append(args, texts...), skip || !ok
				continue
			}
			args = append(args, strings.ReplaceAll(c.Args[i], "{DIR}", dir))
		}
		if skip {
			left++
			continue
		}
		env, out, errOut := testEnv(c.Env)
		status := envMerge(args, env, string(mustDecode(t, recorded.Templates[c.Template])), serverinfo.OSFS{})
		kinds[c.StderrKind]++

		commented, goAnswers := envMergeCommentedOut[c.Name]
		if goAnswers {
			c.Stdout = commented[0]
		}
		if status != c.Status {
			t.Errorf("%s: exit %d, Node %d (stderr %q)", c.Name, status, c.Status, errOut.String())
		}
		if got := strings.ReplaceAll(out.String(), dir, "{DIR}"); got != c.Stdout {
			t.Errorf("%s: stdout\n got %q\nwant %q", c.Name, got, c.Stdout)
		}
		gotErr := strings.ReplaceAll(errOut.String(), dir, "{DIR}")
		switch c.StderrKind {
		case "json", "":
			if gotErr != c.Stderr {
				t.Errorf("%s: stderr\n got %q\nwant %q", c.Name, gotErr, c.Stderr)
			}
		case "usage":
			if !strings.HasPrefix(gotErr, "Usage: neodesk-server env merge") {
				t.Errorf("%s: stderr %q, want the usage", c.Name, gotErr)
			}
		case "uncaught":
			// Node printed the stack of the exception
			if gotErr == "" || strings.HasPrefix(gotErr, "{") {
				t.Errorf("%s: stderr %q, want a message", c.Name, gotErr)
			}
		}
		after := c.After
		if sum, fixed := envMergeDifferences[c.Name]; fixed && !goAnswers {
			after = goEnvAfter(t, c, dir, sum)
		}
		if goAnswers {
			after = goEnvAfterCommentedOut(t, c, dir, commented[1])
		}
		compareFiles(t, c.Name, dir, after)
	}
	t.Logf("%d runs replayed (stderr: %v), %d left out", len(recorded.Cases)-left, kinds, left)
}

// substTexts are the members of a substitution file as --subst arguments.
// ok is false for a file that is no object of texts.
func substTexts(raw []byte) (args []string, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return nil, false
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, false
		}
		value, err := dec.Token()
		text, isText := value.(string)
		if err != nil || !isText || strings.Contains(key.(string), "=") || key == "__proto__" {
			return nil, false
		}
		args = append(args, "--subst", key.(string)+"="+text)
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	_, err := dec.Token()
	return args, err == io.EOF
}

// The command uses the built-in template, console/managedconfig/env.example.
func TestEnvMergeUsesTheBuiltInTemplate(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, ".env")
	env, out, errOut := testEnv(map[string]string{"ND_SUBST_RUSTDESK_DIR": "/srv/rd"})
	if status := EnvMerge([]string{"--target", target, "--fresh", "--subst-env"}, env); status != 0 {
		t.Fatalf("exit %d: %s", status, errOut)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	template := managedconfig.Template()
	if !strings.Contains(template, "__RUSTDESK_DIR__") || !strings.Contains(string(got), "/srv/rd") || strings.Contains(string(got), "__RUSTDESK_DIR__") {
		t.Errorf("the template was not filled: %s", clipText(string(got)))
	}
	if !strings.HasPrefix(out.String(), `{"success":true,"mode":"fresh","added":["`) {
		t.Errorf("stdout %q", out.String())
	}
}
