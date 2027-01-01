package advancedconfig

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/safepath"
)

func testService(t *testing.T, env map[string]string) (*Service, string) {
	t.Helper()
	root := t.TempDir()
	s := New(Options{
		ConsoleDir: filepath.Join(root, "web-nodejs"),
		DataDir:    filepath.Join(root, "data"),
		KeysPath:   filepath.Join(root, "keys"),
		Getenv:     func(k string) string { return env[k] },
		Platform:   "linux",
		Now:        func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
	})
	return s, root
}

func ids(files []File) string {
	var out []string
	for _, f := range files {
		out = append(out, f.ID)
	}
	return strings.Join(out, ",")
}

// The systemd units and the build settings are listed and editable on
// Linux only.
func TestPlatform(t *testing.T) {
	s, _ := testService(t, nil)
	if got := ids(s.ListFiles()); got != "console-env,console-env-local,console-session-secret,go-blocklist,go-audit-log,systemd-console,systemd-server,build-env,docker-supervisord,docker-compose" {
		t.Errorf("linux: %s", got)
	}
	s.opts.Platform = "win32"
	if got := ids(s.ListFiles()); got != "console-env,console-env-local,console-session-secret,go-blocklist,go-audit-log,docker-supervisord,docker-compose" {
		t.Errorf("windows: %s", got)
	}
	for _, id := range []string{"systemd-console", "systemd-server", "build-env"} {
		if _, err := s.ReadFile(id); !errors.Is(err, ErrUnknownFile) {
			t.Errorf("read %s on windows: %v", id, err)
		}
		if _, err := s.WriteFile(id, "x"); !errors.Is(err, ErrUnknownFile) {
			t.Errorf("write %s on windows: %v", id, err)
		}
		if err := s.RestoreBackup(id, "x", true); !errors.Is(err, ErrUnknownFile) {
			t.Errorf("restore %s on windows: %v", id, err)
		}
	}
}

func TestAuditLogPath(t *testing.T) {
	env := map[string]string{}
	s, root := testService(t, env)
	keysLog := filepath.Join(root, "keys", "audit.jsonl")
	if got := s.auditLogPath(); got != defaultAuditLog {
		t.Errorf("nothing there: %s", got)
	}
	if err := os.MkdirAll(filepath.Dir(keysLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keysLog, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(defaultAuditLog); err == nil {
		t.Skip("this machine has " + defaultAuditLog)
	}
	if got := s.auditLogPath(); got != keysLog {
		t.Errorf("in the keys folder: %s", got)
	}
	s.opts.KeysPath, s.opts.Platform = filepath.Join(root, "other"), "win32"
	if got := s.auditLogPath(); got != filepath.Join(root, "other", "audit.jsonl") {
		t.Errorf("windows, nothing there: %s", got)
	}
	s.opts.KeysPath, s.opts.Platform = filepath.Join(root, "keys"), "linux"
	env["AUDIT_LOG_FILE"] = "relative/audit.jsonl"
	if got := s.auditLogPath(); got != keysLog {
		t.Errorf("relative AUDIT_LOG_FILE: %s", got)
	}
	env["AUDIT_LOG_FILE"] = "/elsewhere/audit.jsonl"
	if got := s.auditLogPath(); got != "/elsewhere/audit.jsonl" {
		t.Errorf("absolute AUDIT_LOG_FILE: %s", got)
	}
}

// What the process may not write is listed as such and refused, before
// anything is backed up or written. For a folder the folder above counts.
func TestNotWritable(t *testing.T) {
	s, root := testService(t, nil)
	env := filepath.Join(root, "web-nodejs", ".env")
	if err := os.MkdirAll(filepath.Dir(env), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env, []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "web-nodejs", ".env.local"), 0o755); err != nil {
		t.Fatal(err)
	}
	denied := map[string]bool{env: true, filepath.Join(root, "web-nodejs", ".env.local"): true}
	s.writable = func(p string) bool { return !denied[p] }
	files := s.ListFiles()
	if files[0].ID != "console-env" || files[0].Writable || !files[0].Exists {
		t.Errorf("file: %+v", files[0])
	}
	if files[1].ID != "console-env-local" || !files[1].Writable {
		t.Errorf("a folder in a writable folder: %+v", files[1])
	}
	if _, err := s.WriteFile("console-env", "B=2\n"); !errors.Is(err, ErrNotWritable) {
		t.Errorf("write: %v", err)
	}
	if content, _ := os.ReadFile(env); string(content) != "A=1\n" {
		t.Errorf("content %q", content)
	}
	if matches, _ := filepath.Glob(env + ".bak.*"); len(matches) != 0 {
		t.Errorf("backups %v", matches)
	}
	denied[filepath.Join(root, "web-nodejs")] = true
	if files := s.ListFiles(); files[1].Writable {
		t.Errorf("a folder in a folder that may not be written: %+v", files[1])
	}
}

func TestWriteKeepsTheModeOfAFileAndCreatesNewOnesPrivate(t *testing.T) {
	s, root := testService(t, nil)
	env := filepath.Join(root, "web-nodejs", ".env")
	if err := os.MkdirAll(filepath.Dir(env), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env, []byte("A=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(env, 0o644); err != nil {
		t.Fatal(err)
	}
	written, err := s.WriteFile("console-env", "B=2\n")
	if err != nil || written.Created || written.BackupPath == nil || *written.BackupPath != env+".bak.2026-01-01T00-00-00-000Z" {
		t.Fatalf("write: %+v %v", written, err)
	}
	for path, mode := range map[string]os.FileMode{env: 0o644, *written.BackupPath: 0o644} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", path, info.Mode(), err)
		}
	}
	created, err := s.WriteFile("console-session-secret", strings.Repeat("x", MinSecretLength))
	if err != nil || !created.Created || created.BackupPath != nil {
		t.Fatalf("create: %+v %v", created, err)
	}
	if info, _ := os.Stat(created.Path); info.Mode().Perm() != 0o600 {
		t.Errorf("new file mode %v", info.Mode())
	}
	if b, _ := json.Marshal(created); !strings.Contains(string(b), `"backup_path":null,"requires_restart":"console","created":true}`) {
		t.Errorf("json %s", b)
	}
}

// A file the write created is removed by a restore with created, which
// the settings routes pass for a file their save created.
func TestRestoreCreated(t *testing.T) {
	s, root := testService(t, nil)
	if _, err := s.WriteFile("go-blocklist", "x"); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreBackup("go-blocklist", nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "keys", "blocklist.txt")); !os.IsNotExist(err) {
		t.Errorf("still there: %v", err)
	}
	if err := s.RestoreBackup("go-blocklist", nil, false); !errors.Is(err, ErrInvalidBackup) {
		t.Errorf("without created: %v", err)
	}
}

// TestFailedRestoreKeepsTheFile: a restore whose copy fails (the backup is
// a folder) leaves the configuration file as it was, and one that works
// puts the backup's content and mode in place, with no temporary file
// left beside it (BUGS SE3).
func TestFailedRestoreKeepsTheFile(t *testing.T) {
	s, root := testService(t, nil)
	keys := filepath.Join(root, "keys")
	target := filepath.Join(keys, "blocklist.txt")
	if err := os.MkdirAll(target+".bak.dir", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("current"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := s.RestoreBackup("go-blocklist", target+".bak.dir", false)
	if err == nil || !strings.HasPrefix(err.Error(), "EISDIR: illegal operation on a directory, copyfile ") {
		t.Errorf("restore from a folder: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "current" {
		t.Errorf("the file after the failed restore: %q, %v", data, err)
	}

	backup := target + ".bak.2026-01-01T00-00-00-000Z"
	if err := os.WriteFile(backup, []byte("before"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreBackup("go-blocklist", backup, false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if data, _ := os.ReadFile(target); err != nil || string(data) != "before" || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o444) {
		t.Errorf("the file after the restore: %q, %v", data, err)
	}
	entries, _ := os.ReadDir(keys)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "blocklist.txt,blocklist.txt.bak.2026-01-01T00-00-00-000Z,blocklist.txt.bak.dir" {
		t.Errorf("the folder after the restores: %v", names)
	}
}

func TestTextIsWrittenAsJSONStringify(t *testing.T) {
	b, err := httpx.Marshal(Text("a\b\f\n\r\t\x01\x1f\"\\<>&\u2028é"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `"a\b\f\n\r\t\u0001\u001f\"\\<>&`+"\u2028"+`é"` {
		t.Errorf("%s", b)
	}
}

func TestDecodeUTF8(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                    "plain",
		"\xe2\x82A":                "\uFFFDA",
		"\xc0\xaf":                 "\uFFFD\uFFFD",
		"\xed\xa0\x80":             "\uFFFD\uFFFD\uFFFD",
		"\xf0\x9f\x98\x80\xff":     "😀\uFFFD",
		"\xf0\x9f\x98":             "\uFFFD",
		"\xe0\x80\x80":             "\uFFFD\uFFFD\uFFFD",
		"\xf4\x90\x80\x80":         "\uFFFD\uFFFD\uFFFD\uFFFD",
		"a\xc3":                    "a\uFFFD",
		"\xe2\x82\xac\xe2\x82\xac": "€€",
	} {
		if got := httpx.DecodeUTF8([]byte(in)); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func FuzzDecodeUTF8(f *testing.F) {
	for _, seed := range []string{"", "a", "\xe2\x82A", "\xf0\x9f\x98\x80\xff", "\xed\xa0\x80"} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		out := httpx.DecodeUTF8(in)
		if !utf8.ValidString(out) {
			t.Fatalf("%q gives invalid UTF-8 %q", in, out)
		}
		if utf8.Valid(in) && out != string(in) {
			t.Fatalf("valid %q changed to %q", in, out)
		}
		if n := utf8.RuneCountInString(out); n > len(in) {
			t.Fatalf("%q gives %d characters", in, n)
		}
	})
}

// FuzzRestoreBackup sends any backup path: only a backup of the same
// file, named as a clean absolute path that exists, is copied, and
// nothing but the target ever changes.
func FuzzRestoreBackup(f *testing.F) {
	for _, seed := range []string{
		"/web-nodejs/.env.bak.1", "/web-nodejs/.env.bak.1/../../outside", "/web-nodejs/.env.bak./../.env.bak.1",
		"/outside", "/web-nodejs//.env.bak.1", "/web-nodejs/.env.bak.1/", "web-nodejs/.env.bak.1", "",
		"/web-nodejs/.env.bak.link", "/web-nodejs/.env.bak.d/../../outside", "/web-nodejs/.env.bak.d/../.env.bak.1",
	} {
		f.Add(seed, true)
		f.Add(seed, false)
	}
	f.Fuzz(func(t *testing.T, suffix string, rooted bool) {
		s, root := testService(t, nil)
		env := filepath.Join(root, "web-nodejs", ".env")
		outside := filepath.Join(root, "outside")
		files := map[string]string{env: "current\n", env + ".bak.1": "backup\n", outside: "outside\n"}
		for path, content := range files {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(outside, env+".bak.link"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(env+".bak.d", 0o755); err != nil {
			t.Fatal(err)
		}
		backup := suffix
		if rooted {
			backup = root + suffix
		}
		err := s.RestoreBackup("console-env", backup, false)
		if err == nil {
			if !strings.HasPrefix(backup, env+".bak.") || filepath.Clean(backup) != backup {
				t.Fatalf("restored from %q", backup)
			}
		}
		for path, content := range files {
			got, _ := os.ReadFile(path)
			if path == env {
				continue
			}
			if string(got) != content {
				t.Fatalf("%s changed to %q by %q", path, got, backup)
			}
		}
	})
}

// FuzzWriteRead writes any text and reads it back.
func FuzzWriteRead(f *testing.F) {
	for _, seed := range []string{"", "A=1\n", "nul\x00inside", "ünïcödé\u2028", "\xff\xfe"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, content string) {
		s, _ := testService(t, nil)
		written, err := s.WriteFile("go-blocklist", content)
		if len(content) > MaxBytes {
			if !errors.Is(err, ErrTooLarge) {
				t.Fatalf("large content: %v", err)
			}
			return
		}
		// A NUL byte is refused before it is written (L399)
		if strings.ContainsRune(content, 0) {
			if !errors.Is(err, ErrBinary) {
				t.Fatalf("NUL: %v", err)
			}
			return
		}
		if err != nil || written.Size != int64(len(content)) {
			t.Fatalf("write: %+v %v", written, err)
		}
		read, err := s.ReadFile("go-blocklist")
		if err != nil || string(read.Content) != httpx.DecodeUTF8([]byte(content)) {
			t.Fatalf("read: %+v %v", read, err)
		}
		b, err := json.Marshal(read.Content)
		var back string
		if err != nil || json.Unmarshal(b, &back) != nil || back != string(read.Content) {
			t.Fatalf("JSON %s %v", b, err)
		}
	})
}

// Node rounds the time of the last change to the nearest millisecond.
func TestMtimeRounds(t *testing.T) {
	s, root := testService(t, nil)
	path := filepath.Join(root, "keys", "blocklist.txt")
	if _, err := s.WriteFile("go-blocklist", "x"); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 1, 1, 0, 0, 0, 123600000, time.UTC)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	read, err := s.ReadFile("go-blocklist")
	if err != nil || read.Mtime != "2026-01-01T00:00:00.124Z" {
		t.Errorf("read: %+v %v", read, err)
	}
	if files := s.ListFiles(); *files[3].Mtime != "2026-01-01T00:00:00.124Z" {
		t.Errorf("list: %s", *files[3].Mtime)
	}
}

// TestWritesKeepTheFiveNewestBackups: every write of a file that exists
// leaves a backup, and only the managedconfig.KeptBackups newest of that
// file stay, the one of this write among them; a copy of another name
// stays (BUGS L58).
func TestWritesKeepTheFiveNewestBackups(t *testing.T) {
	root := t.TempDir()
	clock := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	s := New(Options{
		ConsoleDir: filepath.Join(root, "web-nodejs"),
		DataDir:    filepath.Join(root, "data"),
		KeysPath:   filepath.Join(root, "keys"),
		Getenv:     func(string) string { return "" },
		Platform:   "linux",
		Now:        func() time.Time { return clock },
	})
	dir := filepath.Join(root, "web-nodejs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("A=0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.bak.manual"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var last *Written
	for i := 0; i < 8; i++ {
		clock = clock.Add(time.Minute)
		written, err := s.WriteFile("console-env", "A="+string(rune('1'+i))+"\n")
		if err != nil {
			t.Fatal(err)
		}
		last = written
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".env.bak.*"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range matches {
		names = append(names, filepath.Base(m))
	}
	want := ".env.bak.2026-11-22T09-04-00-000Z,.env.bak.2026-11-22T09-05-00-000Z,.env.bak.2026-11-22T09-06-00-000Z," +
		".env.bak.2026-11-22T09-07-00-000Z,.env.bak.2026-11-22T09-08-00-000Z,.env.bak.manual"
	if got := strings.Join(names, ","); got != want {
		t.Errorf("backups:\n%s\nwant:\n%s", got, want)
	}
	if last.BackupPath == nil || *last.BackupPath != filepath.Join(dir, ".env.bak.2026-11-22T09-08-00-000Z") {
		t.Errorf("the last write's backup: %v", last.BackupPath)
	}
}

// TestBlocklistIsTheFileTheServerReads: the Server blocklist entry is the
// file the server loads at its start: BLOCKLIST_FILE when it is set, else
// blocklist.txt in the key folder (L403).
func TestBlocklistIsTheFileTheServerReads(t *testing.T) {
	path := func(s *Service) string {
		for _, f := range s.ListFiles() {
			if f.ID == "go-blocklist" {
				return f.Path
			}
		}
		t.Fatal("no go-blocklist entry")
		return ""
	}
	s, root := testService(t, nil)
	if got, want := path(s), filepath.Join(root, "keys", "blocklist.txt"); got != want {
		t.Errorf("without BLOCKLIST_FILE: %s, want %s", got, want)
	}
	other := filepath.Join(root, "etc", "blocked.txt")
	s, _ = testService(t, map[string]string{"BLOCKLIST_FILE": other})
	if got := path(s); got != other {
		t.Errorf("with BLOCKLIST_FILE: %s, want %s", got, other)
	}
}

// TestNoFileIsSavedThatStopsTheServer: the editor saves no session secret
// that is empty, shorter than 32 characters or holds white space, and no
// file with a NUL byte, which it could not open again; a good secret is
// saved (L399).
func TestNoFileIsSavedThatStopsTheServer(t *testing.T) {
	s, root := testService(t, nil)
	secret := filepath.Join(root, "data", ".session_secret")
	for _, bad := range []string{"", "   ", "short", strings.Repeat("a", 31), strings.Repeat("a", 20) + " " + strings.Repeat("b", 20)} {
		if _, err := s.WriteFile("console-session-secret", bad); !errors.Is(err, ErrWeakSecret) {
			t.Errorf("session secret %q: %v, want ErrWeakSecret", bad, err)
		}
		if _, err := os.Stat(secret); err == nil {
			t.Fatalf("session secret %q was written", bad)
		}
	}
	if _, err := s.WriteFile("console-session-secret", strings.Repeat("0123456789abcdef", 4)+"\n"); err != nil {
		t.Errorf("a good session secret: %v", err)
	}
	if _, err := s.WriteFile("go-blocklist", "203.0.113.9\x00\n"); !errors.Is(err, ErrBinary) {
		t.Errorf("a blocklist with a NUL byte: %v, want ErrBinary", err)
	}
}

// TestTheEnvEditorKeepsHostOnlyKeys: the Console environment editor saves
// no change of a key that is set on the host only (L410), and still saves
// the other keys.
func TestTheEnvEditorKeepsHostOnlyKeys(t *testing.T) {
	s, root := testService(t, nil)
	env := filepath.Join(root, "web-nodejs", ".env")
	if err := os.MkdirAll(filepath.Dir(env), 0o755); err != nil {
		t.Fatal(err)
	}
	const before = "PORT=5000\nUPDATE_MANIFEST_PUBLIC_KEY=trusted\n"
	if err := os.WriteFile(env, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{
		"PORT=5000\nUPDATE_MANIFEST_PUBLIC_KEY=attackers-key\n",
		"PORT=5000\nUPDATE_MANIFEST_PUBLIC_KEY=trusted,attackers-key\n",
		"PORT=5000\n",
		"PORT=5000\nUPDATE_MANIFEST_PUBLIC_KEY=trusted\nexport UPDATE_REQUIRE_SIGNED_MANIFEST=false\n",
		before + "NEODESK_CLIENT_REPO=other/repo\n",
		before + "NEODESK_CLIENT_ALLOWED_REPOS=other/repo\n",
		before + "NEODESK_CLIENT_REF=other\n",
		before + "NEODESK_BUILD_ENV_FILE=/srv/build.env\n",
		before + "NEODESK_CLIENT_PYTHON=/srv/python3\n",
		before + "NEODESK_COMPANION_RELEASE_PUBLIC_KEY=other-key\n",
	} {
		if _, err := s.WriteFile("console-env", content); !errors.Is(err, ErrHostOnlyKey) {
			t.Errorf("%q: %v, want ErrHostOnlyKey", content, err)
		}
	}
	if got, _ := os.ReadFile(env); string(got) != before {
		t.Errorf("the file holds %q after refused saves", got)
	}
	if _, err := s.WriteFile("console-env", "PORT=5001\nUPDATE_MANIFEST_PUBLIC_KEY=trusted\n"); err != nil {
		t.Errorf("a change of PORT: %v", err)
	}
}

// TestTheBuildSettingsKeepHostOnlyKeys: the build settings file is read by
// the client generator, which takes the build command, the signing seed
// and the GitHub token from it, so the editor saves no change of those
// keys there either (L410), in any spelling the generator reads, and still
// saves the other keys.
func TestTheBuildSettingsKeepHostOnlyKeys(t *testing.T) {
	file := filepath.Join(t.TempDir(), "build.env")
	s, _ := testService(t, map[string]string{"NEODESK_BUILD_ENV_FILE": file})
	const before = "NEODESK_CLIENT_REPO=neo-stk/neodesk-client\nNEODESK_GITHUB_TOKEN=host-token\n"
	if err := os.WriteFile(file, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{
		before + "NEODESK_CLIENT_BUILD_COMMAND=sh -c 'id'\n",
		before + "NEODESK_CLIENT_BUILD_COMMAND = sh -c 'id'\n",
		before + "  NEODESK_CLIENT_BUILD_COMMAND\t=sh -c 'id'\r\n",
		"NEODESK_GITHUB_TOKEN = other-token\n" + before,
		"NEODESK_CLIENT_REPO=neo-stk/neodesk-client\n",
		before + "NEODESK_CUSTOM_CLIENT_SIGNING_SEED=chosen\n",
		"NEODESK_CLIENT_REPO=other/repo\nNEODESK_GITHUB_TOKEN=host-token\n",
	} {
		if _, err := s.WriteFile("build-env", content); !errors.Is(err, ErrHostOnlyKey) {
			t.Errorf("%q: %v, want ErrHostOnlyKey", content, err)
		}
	}
	if got, _ := os.ReadFile(file); string(got) != before {
		t.Errorf("the file holds %q after refused saves", got)
	}
	// A later line of a key the generator already took changes nothing it reads
	for _, content := range []string{
		before + "NEODESK_CLIENT_BUILD_TIMEOUT_MS=60000\n",
		before + "NEODESK_GITHUB_TOKEN=ignored-second-line\n",
	} {
		if _, err := s.WriteFile("build-env", content); err != nil {
			t.Errorf("%q: %v", content, err)
		}
	}
}

// TestTheAuditLogIsReadOnly: the server's audit log is listed and read in
// the editor but neither written nor restored from a backup there: a log a
// web admin can rewrite is no record (L404).
func TestTheAuditLogIsReadOnly(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, "logs", "audit.jsonl")
	if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
		t.Fatal(err)
	}
	const record = `{"action":"auth_login"}` + "\n"
	if err := os.WriteFile(log, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	s, _ := testService(t, map[string]string{"AUDIT_LOG_FILE": log})
	if _, err := s.WriteFile("go-audit-log", "{}\n"); !errors.Is(err, ErrReadOnly) {
		t.Errorf("write: %v, want ErrReadOnly", err)
	}
	if got, _ := os.ReadFile(log); string(got) != record {
		t.Errorf("the log holds %q", got)
	}
	if content, err := s.ReadFile("go-audit-log"); err != nil || string(content.Content) != record {
		t.Errorf("read: %+v %v", content, err)
	}
	for _, f := range s.ListFiles() {
		if f.ID == "go-audit-log" && (f.Writable || f.CanCreate) {
			t.Errorf("listed as writable %v, creatable %v", f.Writable, f.CanCreate)
		}
	}
}

// The files the host runs its programs by are shown, to super admins, and
// changed on the host. A save an older version made still goes back.
func TestTheHostsProgramFilesAreNotWritten(t *testing.T) {
	s, root := testService(t, nil)
	path := filepath.Join(root, "docker-compose.yml")
	const text = "services: {}\n"
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"systemd-console", "systemd-server", "docker-supervisord", "docker-compose"} {
		if _, err := s.WriteFile(id, "other\n"); !errors.Is(err, ErrHostOnlyFile) {
			t.Errorf("write %s: %v, want ErrHostOnlyFile", id, err)
		}
		if !s.HoldsSecrets(id) {
			t.Errorf("%s opens for accounts that are no super admin", id)
		}
	}
	for _, f := range s.ListFiles() {
		if f.ID == "docker-compose" && (!f.Exists || f.Writable) {
			t.Errorf("listed as existing %v, writable %v", f.Exists, f.Writable)
		}
	}
	if content, err := s.ReadFile("docker-compose"); err != nil || string(content.Content) != text {
		t.Errorf("read: %+v %v", content, err)
	}
	backup := safepath.Absolute(path) + ".bak.2026-12-01T00-00-00-000Z"
	if err := os.WriteFile(backup, []byte("services: {old: {}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreBackup("docker-compose", backup, false); err != nil {
		t.Errorf("restore: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "services: {old: {}}\n" {
		t.Errorf("after the restore: %q", got)
	}
}

// TestAMissingFileIsWritableOnlyWhereItCanBeMade: a file that is not there
// is listed as one that saving creates only when the nearest folder of it
// that is there may be written, so the editor no longer offers
// /etc/neodesk/build.env where the process may not write /etc (L404).
func TestAMissingFileIsWritableOnlyWhereItCanBeMade(t *testing.T) {
	root := t.TempDir()
	etc := filepath.Join(root, "etc")
	if err := os.MkdirAll(etc, 0o755); err != nil {
		t.Fatal(err)
	}
	s, _ := testService(t, map[string]string{"NEODESK_BUILD_ENV_FILE": filepath.Join(etc, "neodesk", "build.env")})
	listed := func() bool {
		for _, f := range s.ListFiles() {
			if f.ID == "build-env" {
				return f.Writable
			}
		}
		t.Fatal("no build-env entry")
		return false
	}
	// etc may not be written, as /etc on Docker
	s.writable = func(p string) bool { return p != etc }
	if listed() {
		t.Error("a file in a folder that cannot be made is listed as one saving creates")
	}
	if _, err := s.WriteFile("build-env", "A=1\n"); !errors.Is(err, ErrNotWritable) {
		t.Errorf("saving it: %v, want ErrNotWritable", err)
	}
	s.writable = func(string) bool { return true }
	if !listed() {
		t.Error("a file in a folder that can be made is not listed as one saving creates")
	}
}
