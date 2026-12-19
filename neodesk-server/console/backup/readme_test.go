package backup

import (
	"context"
	"strings"
	"testing"
)

// TestRecoveryReadmeIncludesVaultKeyAndWindowsSteps verifies README.txt
// documents .remote_target_vault_key for Docker (#852) and Windows PowerShell
// restore steps (#869).
func TestRecoveryReadmeIncludesVaultKeyAndWindowsSteps(t *testing.T) {
	in := newInstall(t, "sqlite")
	in.seed(t)
	archive, _, err := in.service(t, "4.0.0").CreateFullBackup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var readme string
	for _, e := range tarEntries(t, archive) {
		if e.name == "README.txt" {
			readme = string(e.data)
		}
	}
	if readme == "" {
		t.Fatal("archive has no README.txt")
	}
	for _, want := range []string{
		".remote_target_vault_key",
		"/opt/neodesk/data/.remote_target_vault_key",
		"REMOTE_TARGET_VAULT_KEY",
		"On Windows (PowerShell",
		"Stop-Service NeoDeskServer",
		`C:\NeoDesk`,
		`C:\NeoDeskConsole\data`,
		"Start-Service NeoDeskServer",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.txt missing %q:\n%s", want, readme)
		}
	}
}
