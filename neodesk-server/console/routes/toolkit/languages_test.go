package toolkit

import (
	"path/filepath"
	"sync"

	"github.com/neo-stk/neodesk/neodesk-server/console/i18n"
)

// consoleLanguages are the console's language files, so the routes answer
// their errors in English as the console does (kit.T without a bundle
// answers with the key).
var consoleLanguages = sync.OnceValue(func() *i18n.Bundle {
	b := i18n.New(filepath.Join("..", "..", "static", "files", "lang"), "en")
	b.Logf = func(string, ...any) {}
	b.Load()
	return b
})
