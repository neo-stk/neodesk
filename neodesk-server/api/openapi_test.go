package api

import (
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/openapi"
)

var specParam = regexp.MustCompile(`\{[^}]*\}`)

// specKey compares routes by method and path, whatever their parameters
// are called: "GET /api/peers/{}". A pattern that ends in a slash takes
// the rest of the path, which the description writes as a parameter
// ("GET /api/chat/history/{rest}").
func specKey(route string) string {
	if strings.HasSuffix(route, "/") {
		route += "{rest}"
	}
	return specParam.ReplaceAllString(route, "{}")
}

// apiSpecGaps compares the description's server API operations and its
// x-left-out list with the API's /api routes: missing are the routes in
// neither, gone the operations and entries of no route, twice the routes
// in both.
func apiSpecGaps(routes []string, ops []openapi.Operation, left []openapi.LeftOut) (missing, gone, twice []string) {
	served := map[string]bool{}
	for _, r := range routes {
		served[specKey(r)] = true
	}
	inSpec := map[string]bool{}
	for _, op := range ops {
		if op.Server != openapi.ServerAPI {
			continue
		}
		route := op.Method + " " + op.Path
		inSpec[specKey(route)] = true
		if !served[specKey(route)] {
			gone = append(gone, route)
		}
	}
	leftOut := map[string]bool{}
	for _, l := range left {
		leftOut[specKey(l.Route)] = true
		if !served[specKey(l.Route)] {
			gone = append(gone, "x-left-out "+l.Route)
		}
		if inSpec[specKey(l.Route)] {
			twice = append(twice, l.Route)
		}
	}
	for _, r := range routes {
		if !inSpec[specKey(r)] && !leftOut[specKey(r)] {
			missing = append(missing, r)
		}
	}
	sort.Strings(missing)
	sort.Strings(gone)
	sort.Strings(twice)
	return missing, gone, twice
}

// apiRoutes are the /api routes of the route table, as "METHOD /api/...".
func apiRoutes(t *testing.T) []string {
	var out []string
	for pattern := range routeTable(t) {
		method, path, ok := strings.Cut(pattern, " ")
		if ok && method != "" && strings.HasPrefix(path, "/api/") {
			out = append(out, pattern)
		}
	}
	sort.Strings(out)
	return out
}

// Every /api route of the server API is in the OpenAPI description
// (neodesk-server/openapi/openapi.json) or on its x-left-out list with a
// reason, and every operation and entry there is a route the API serves:
// a new route without either fails here, and so does an operation whose
// route went away.
func TestTheOpenAPIDescriptionHoldsEveryAPIRoute(t *testing.T) {
	ops, err := openapi.Operations()
	if err != nil {
		t.Fatal(err)
	}
	left, err := openapi.LeftOutRoutes()
	if err != nil {
		t.Fatal(err)
	}
	routes := apiRoutes(t)
	if len(routes) < 300 {
		t.Fatalf("only %d /api routes in the route table", len(routes))
	}
	missing, gone, twice := apiSpecGaps(routes, ops, left)
	if len(missing) > 0 {
		t.Errorf("%d /api routes are neither in openapi/openapi.json nor on its x-left-out list:\n  %s", len(missing), strings.Join(missing, "\n  "))
	}
	if len(gone) > 0 {
		t.Errorf("%d operations or x-left-out entries name routes the API does not serve:\n  %s", len(gone), strings.Join(gone, "\n  "))
	}
	if len(twice) > 0 {
		t.Errorf("%d routes are both described and left out:\n  %s", len(twice), strings.Join(twice, "\n  "))
	}
	for _, l := range left {
		if strings.TrimSpace(l.Reason) == "" {
			t.Errorf("x-left-out %s has no reason", l.Route)
		}
	}

	// The probes: a new route, one that went away, one in both lists
	probeOps := append(ops, openapi.Operation{Server: openapi.ServerAPI, Method: "GET", Path: "/api/zz-gone"})
	probeLeft := append(left, openapi.LeftOut{Route: "GET /api/peers/{peer}", Reason: "a probe"})
	missing, gone, twice = apiSpecGaps(append(routes, "POST /api/zz-new/{id}"), probeOps, probeLeft)
	if strings.Join(missing, ",") != "POST /api/zz-new/{id}" || strings.Join(gone, ",") != "GET /api/zz-gone" || strings.Join(twice, ",") != "GET /api/peers/{peer}" {
		t.Errorf("the probes: missing %v, gone %v, twice %v", missing, gone, twice)
	}
}

// Each server API operation's x-permission names every permission its
// route's guard asks for, so the description says what a key needs.
func TestTheOpenAPIOperationsNameTheirGuards(t *testing.T) {
	ops, err := openapi.Operations()
	if err != nil {
		t.Fatal(err)
	}
	table := routeTable(t)
	guards := map[string]guard{}
	for pattern, g := range table {
		guards[specKey(pattern)] = g
	}
	var wrong []string
	for _, op := range ops {
		if op.Server != openapi.ServerAPI {
			continue
		}
		g := guards[specKey(op.Method+" "+op.Path)]
		named := map[string]bool{}
		for _, word := range strings.FieldsFunc(op.Permission, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '.')
		}) {
			named[strings.TrimSuffix(word, ".")] = true
		}
		for _, p := range g.permissions {
			if !named[p] {
				wrong = append(wrong, op.Method+" "+op.Path+": the guard asks for "+p+", x-permission is "+op.Permission)
			}
		}
	}
	if len(wrong) > 0 {
		t.Errorf("%d server API operations don't name their guard's permission:\n  %s", len(wrong), strings.Join(wrong, "\n  "))
	}
}
