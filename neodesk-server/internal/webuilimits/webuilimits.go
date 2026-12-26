// Package webuilimits reads the product limits the web console keeps in
// web-ui/src/lib/limits.ts, for tests that check the server's constants
// hold the same numbers: the console checks a file and names a limit
// before the server refuses it, and both must say the same.
package webuilimits

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/sourcetree"
)

// Keys are the limits of limits.ts, each checked against its constant by
// a test of the package that holds it.
var Keys = []string{
	"usersImportBytes", "deviceFieldsImportBytes", "brandingLogoBytes", "brandingBackgroundBytes",
	"clientLogoBytes", "ticketAttachmentBytes", "chatFileBytes", "avatarBytes",
	"serverFilePreviewBytes", "webhookExcerptBytes", "speedTestBytes", "mailIntakeMailBytes",
}

var entry = regexp.MustCompile(`(?m)^\t([A-Za-z]+): ([0-9_]+),?$`)

// All are the limits of limits.ts by name.
func All(t testing.TB) map[string]int64 {
	t.Helper()
	server, err := sourcetree.Server()
	if err != nil {
		t.Fatalf("the console's limits: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(server, "..", "web-ui", "src", "lib", "limits.ts"))
	if err != nil {
		t.Fatalf("the console's limits: %v", err)
	}
	out := map[string]int64{}
	for _, m := range entry.FindAllStringSubmatch(string(data), -1) {
		n, err := strconv.ParseInt(strings.ReplaceAll(m[2], "_", ""), 10, 64)
		if err != nil {
			t.Fatalf("limits.ts %s: %v", m[1], err)
		}
		out[m[1]] = n
	}
	return out
}

// Check fails t unless limits.ts holds want under key.
func Check(t testing.TB, key string, want int64) {
	t.Helper()
	got, ok := All(t)[key]
	if !ok {
		t.Fatalf("web-ui/src/lib/limits.ts has no %s", key)
	}
	if got != want {
		t.Errorf("web-ui/src/lib/limits.ts %s is %d, the server's constant %d", key, got, want)
	}
}
