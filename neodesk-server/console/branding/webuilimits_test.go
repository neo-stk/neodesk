package branding

import (
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/internal/webuilimits"
)

// The console checks files against the same limits and names them in
// its texts (web-ui/src/lib/limits.ts).
func TestTheConsoleKnowsTheLimits(t *testing.T) {
	webuilimits.Check(t, "brandingLogoBytes", LogoMaxBytes)
	webuilimits.Check(t, "brandingBackgroundBytes", BackgroundMaxBytes)
}
