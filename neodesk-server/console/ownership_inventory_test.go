package console

import (
	"fmt"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/internal/ownershipinventory"
)

func TestConsoleOwnershipInventory(t *testing.T) {
	w := newWorld(t, setup{configure: func(cfg *config.Config) {
		cfg.APIEnabled = true
	}})
	for _, stage := range []struct {
		id    string
		table *kit.Router
	}{
		{"console-early", w.s.Early()},
		{"console-http", w.s.Router()},
		{"client-http", w.s.net.clientAPI.Router()},
	} {
		var registrations []string
		occurrences := make(map[string]int)
		for _, route := range stage.table.Routes() {
			if strings.HasPrefix(route.Path, "/__test/") {
				continue
			}
			method := route.Method
			if method == "" {
				method = "ALL"
			}
			id := method + " " + route.Path
			occurrences[id]++
			if n := occurrences[id]; n > 1 {
				id = fmt.Sprintf("%s [%d]", id, n)
			}
			registrations = append(registrations, id)
		}
		ownershipinventory.Check(t, stage.id, registrations)
	}
	ownershipinventory.Check(t, "console-ws", w.s.Deps().Sockets.Patterns())
}
