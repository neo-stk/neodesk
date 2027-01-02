package console

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/ndcli"
	"github.com/neo-stk/neodesk/neodesk-server/openapi"
)

// specGaps compares the OpenAPI description's console operations with
// the live routes: missing are the routes an API token can call (every
// live route but the ones the command line leaves out with a reason) that
// the description lacks; gone are the operations no live route serves.
func specGaps(live []string, tab *ndcli.Table, ops []openapi.Operation) (missing, gone []string) {
	excluded := map[string]bool{}
	for _, e := range tab.Excluded {
		excluded[ndcli.RouteKey(e.Route)] = true
	}
	inSpec := map[string]bool{}
	for _, op := range ops {
		if op.Server == openapi.Console {
			inSpec[ndcli.RouteKey(op.Method+" "+op.Path)] = true
		}
	}
	served := map[string]bool{}
	for _, r := range live {
		k := ndcli.RouteKey(r)
		if served[k] {
			continue
		}
		served[k] = true
		if !excluded[k] && !inSpec[k] {
			missing = append(missing, r)
		}
	}
	for _, op := range ops {
		if op.Server == openapi.Console && !served[ndcli.RouteKey(op.Method+" "+op.Path)] {
			gone = append(gone, op.Method+" "+op.Path)
		}
	}
	sort.Strings(missing)
	sort.Strings(gone)
	return missing, gone
}

// The OpenAPI description holds every console route an API token can
// call and no route the console doesn't serve: a new route without an
// operation in neodesk-server/openapi/openapi.json fails here, and so
// does an operation whose route went away. The routes the command line
// leaves out (ndcli/commands.json "excluded") are the ones the
// description leaves out: the browser's own, the devices', the RustDesk
// client's and the /api/nd copies.
func TestTheOpenAPIDescriptionHoldsEveryTokenRoute(t *testing.T) {
	w := newWorld(t, setup{})
	tab, err := ndcli.Load()
	if err != nil {
		t.Fatal(err)
	}
	ops, err := openapi.Operations()
	if err != nil {
		t.Fatal(err)
	}
	live := liveRoutes(w)
	missing, gone := specGaps(live, tab, ops)
	if len(missing) > 0 {
		t.Errorf("%d console routes are not in openapi/openapi.json:\n  %s\nAdd an operation, or leave the route out of the command line with a reason (ndcli/commands.json \"excluded\").",
			len(missing), strings.Join(missing, "\n  "))
	}
	if len(gone) > 0 {
		t.Errorf("%d operations of openapi/openapi.json are routes the console does not serve:\n  %s", len(gone), strings.Join(gone, "\n  "))
	}
	console := 0
	for _, op := range ops {
		if op.Server == openapi.Console {
			console++
		}
	}
	if console < 600 {
		t.Errorf("only %d console operations", console)
	}

	// A route added without an operation is found, and so is an
	// operation for a route that went away
	w.s.Router().Post("/api/zz-new-route/{id}", probe)
	probes := append(ops, openapi.Operation{Server: openapi.Console, Method: "GET", Path: "/api/zz-gone"})
	missing, gone = specGaps(liveRoutes(w), tab, probes)
	if len(missing) != 1 || missing[0] != "POST /api/zz-new-route/{id}" {
		t.Errorf("a new route: %v", missing)
	}
	if len(gone) != 1 || gone[0] != "GET /api/zz-gone" {
		t.Errorf("a route that went away: %v", gone)
	}
	// A route the command line leaves out stays out of the check
	excluded := &ndcli.Table{Commands: tab.Commands, Excluded: append(tab.Excluded, ndcli.Exclusion{Route: "POST /api/zz-new-route/{id}", Reason: "a probe"})}
	if missing, _ := specGaps(liveRoutes(w), excluded, ops); len(missing) != 0 {
		t.Errorf("a route left out with a reason: %v", missing)
	}
}

// Each console operation names the command of its route and the
// permission the command names, and the permission covers what the
// route's guards ask for; so the description says what a token needs.
func TestTheOpenAPIOperationsMatchTheirCommands(t *testing.T) {
	w := newWorld(t, setup{})
	tab, err := ndcli.Load()
	if err != nil {
		t.Fatal(err)
	}
	ops, err := openapi.Operations()
	if err != nil {
		t.Fatal(err)
	}
	commands := map[string][]*ndcli.Command{}
	for _, c := range tab.Commands {
		commands[ndcli.RouteKey(c.Route)] = append(commands[ndcli.RouteKey(c.Route)], c)
	}
	excluded := map[string]bool{}
	for _, e := range tab.Excluded {
		excluded[ndcli.RouteKey(e.Route)] = true
	}
	var routes []kit.Route
	for _, table := range []*kit.Router{w.s.Early(), w.s.Router()} {
		routes = append(routes, table.Routes()...)
	}
	var wrong []string
	for _, op := range ops {
		if op.Server != openapi.Console {
			continue
		}
		route := op.Method + " " + op.Path
		cs := commands[ndcli.RouteKey(route)]
		if op.SessionOnly {
			// Only a console session calls it: the command line leaves it out
			if len(cs) > 0 || !excluded[ndcli.RouteKey(route)] {
				wrong = append(wrong, route+": an operation without apiToken in its security has no command and is in commands.json excluded")
			}
			continue
		}
		if len(cs) == 0 && op.Public && excluded[ndcli.RouteKey(route)] {
			// A public page's route the command line leaves out: who got a
			// link calls it, not an admin (GET /api/d/{publicId}/page)
			continue
		}
		if len(cs) == 0 {
			wrong = append(wrong, route+": no command has this route")
			continue
		}
		if op.Command != "neodesk "+cs[0].Name {
			wrong = append(wrong, route+": x-command is "+op.Command+", the command is neodesk "+cs[0].Name)
		}
		if op.Permission != cs[0].Permission {
			wrong = append(wrong, route+": x-permission is "+op.Permission+", the command says "+cs[0].Permission)
		}
	}
	// The guards' permissions are in x-permission (TestEveryCommandNamesThePermissionItsRouteNeeds
	// holds the commands to the guards)
	asCommands := &ndcli.Table{}
	for _, op := range ops {
		if op.Server == openapi.Console {
			asCommands.Commands = append(asCommands.Commands, &ndcli.Command{Name: op.OperationID, Route: op.Method + " " + op.Path, Permission: op.Permission})
		}
	}
	wrong = append(wrong, permissionGaps(asCommands, routes)...)
	if len(wrong) > 0 {
		t.Errorf("%d console operations don't match their command:\n  %s", len(wrong), strings.Join(wrong, "\n  "))
	}
}

// GET /api/openapi.json answers anyone with the description, with this
// build's version.
func TestTheConsoleServesTheOpenAPIDescription(t *testing.T) {
	w := newWorld(t, setup{})
	res := w.agent().get("/api/openapi.json")
	if res.status != http.StatusOK || !strings.HasPrefix(res.header.Get("Content-Type"), "application/json") {
		t.Fatalf("GET /api/openapi.json: %d %s", res.status, res.header.Get("Content-Type"))
	}
	var doc struct {
		OpenAPI string         `json:"openapi"`
		Info    map[string]any `json:"info"`
		Paths   map[string]any `json:"paths"`
	}
	if err := json.Unmarshal([]byte(res.body), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.0" || doc.Paths["/api/openapi.json"] == nil || doc.Paths["/peers/{id}"] == nil {
		t.Errorf("openapi %q, %d paths", doc.OpenAPI, len(doc.Paths))
	}
	if v := w.s.cfg.Version; v != "" && doc.Info["version"] != v {
		t.Errorf("info.version is %v, the build is %s", doc.Info["version"], v)
	}
}
