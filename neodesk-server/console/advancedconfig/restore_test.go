package advancedconfig

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestTheAuditLogIsNotRestored: a restore neither deletes the server's audit
// log nor copies a backup over it.
func TestTheAuditLogIsNotRestored(t *testing.T) {
	log := filepath.Join(t.TempDir(), "audit.jsonl")
	backup := log + ".bak.x"
	const record = `{"action":"auth_login"}` + "\n"
	for path, content := range map[string]string{log: record, backup: "{}\n"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, _ := testService(t, map[string]string{"AUDIT_LOG_FILE": log})
	for _, created := range []bool{false, true} {
		if err := s.RestoreBackup("go-audit-log", backup, created); !errors.Is(err, ErrReadOnly) {
			t.Errorf("restore, created %v: %v, want ErrReadOnly", created, err)
		}
		if got, _ := os.ReadFile(log); string(got) != record {
			t.Errorf("restore, created %v: the log holds %q", created, got)
		}
	}
}
