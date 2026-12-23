package generator

import (
	"os"
	"path/filepath"
	"testing"
)

// A builder state.json written before 4.0.0 has its members converted to
// their snake_case names the first time it is read, values and the other
// members kept; reading it again changes nothing, and the source counts
// as installed through the converted member.
func TestBuilderStateFromBefore400IsConverted(t *testing.T) {
	s := New(Options{DataDir: t.TempDir(), Env: func() []string { return nil }})
	if err := os.MkdirAll(filepath.Dir(s.builderStatePath()), 0o777); err != nil {
		t.Fatal(err)
	}
	commit := "0123456789abcdef0123456789abcdef01234567"
	old := `{"repo":"neodeskapp/neodesk-client","ref":"main","termsAccepted":true,"installedCommit":"` + commit +
		`","status":"ready","error":null,"syncStartedAt":"2026-12-01T10:00:00.000Z","syncedAt":"2026-12-01T10:01:00.000Z"}`
	if err := os.WriteFile(s.builderStatePath(), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"repo\": \"neodeskapp/neodesk-client\",\n  \"ref\": \"main\",\n  \"terms_accepted\": true,\n  \"installed_commit\": \"" + commit +
		"\",\n  \"status\": \"ready\",\n  \"error\": null,\n  \"sync_started_at\": \"2026-12-01T10:00:00.000Z\",\n  \"synced_at\": \"2026-12-01T10:01:00.000Z\"\n}\n"
	for round := 1; round <= 2; round++ {
		if _, err := s.BuilderState(); err != nil {
			t.Fatalf("read %d: %v", round, err)
		}
		raw, err := os.ReadFile(s.builderStatePath())
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != want {
			t.Fatalf("state.json after read %d:\n%s\nwant:\n%s", round, raw, want)
		}
	}
	if got, err := s.InstalledCommit(); err != nil || got != commit {
		t.Errorf("installed commit %q, %v; want %s", got, err, commit)
	}
}

// A member under both names keeps the value of the new one.
func TestRenamedStateKeepsTheNewName(t *testing.T) {
	s := New(Options{DataDir: t.TempDir(), Env: func() []string { return nil }})
	if err := os.MkdirAll(filepath.Dir(s.builderStatePath()), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.builderStatePath(), []byte(`{"terms_accepted":false,"termsAccepted":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := s.BuilderState()
	if err != nil {
		t.Fatal(err)
	}
	if got := stringifyIndent(state); got != "{\n  \"terms_accepted\": false\n}" {
		t.Errorf("state %s", got)
	}
}

// A server set up before the GitHub organization was renamed names the
// client repository's former name in its state and its settings. Both keep
// working, next to a new default for the other one.
func TestFormerClientRepoStaysAllowed(t *testing.T) {
	const former, current = "neodeskapp/neodesk-client", "neo-stk/neodesk-client"
	for _, env := range [][]string{
		nil,
		{"NEODESK_CLIENT_REPO=" + current, "NEODESK_CLIENT_ALLOWED_REPOS=" + former},
		{"NEODESK_CLIENT_REPO=" + former, "NEODESK_CLIENT_ALLOWED_REPOS=" + current},
	} {
		s := New(Options{DataDir: t.TempDir(), Env: func() []string { return env }})
		for _, value := range []any{nil, former, current} {
			if got, err := s.NormalizeRepo(value); err != nil || got != current {
				t.Errorf("%v: repository %v is %q, %v; want %s", env, value, got, err, current)
			}
		}
		if _, err := s.NormalizeRepo("neodeskapp/other"); err == nil {
			t.Errorf("%v: another repository of the former organization is allowed", env)
		}
	}
}
