package wazuh_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

// auditSources are the files that write the audit entries of the Wazuh
// build: its routes, its service and the API server's response routes.
var auditSources = []string{".", filepath.Join("..", "..", "wazuh"), filepath.Join("..", "..", "..", "api")}

// orgCarrier reports whether the expression an audit write is made with
// carries the entry's organization: a request or context made by
// withRefs or auditlog.WithRefs, or one of those names assigned from such
// a call earlier in the same function.
func orgCarrier(e ast.Expr, refsVars map[string]bool) bool {
	switch x := e.(type) {
	case *ast.CallExpr:
		switch f := x.Fun.(type) {
		case *ast.Ident:
			return f.Name == "withConnRefs" || f.Name == "ConnectionRefs"
		case *ast.SelectorExpr:
			return f.Sel.Name == "WithRefs" || f.Sel.Name == "ConnectionRefs"
		}
	case *ast.Ident:
		return refsVars[x.Name]
	}
	return false
}

// Every audit action of the Wazuh build (the catalogue's wazuh_* rows,
// the agent rollout's among them, and the device response rows) is
// written with the organization of its connection or its device, so an
// organization's audit view shows its own and a server-wide one all. The
// test reads every place in the sources that writes one of them and
// fails on a write that carries no organization, and on an action it
// finds no write of.
func TestWazuhAuditEntriesCarryTheirOrganization(t *testing.T) {
	actions := map[string]bool{}
	for _, r := range catalogue.Rows() {
		if r.Kind == catalogue.AuditAction && !r.Historical &&
			(strings.HasPrefix(r.Key, "wazuh_") || strings.HasPrefix(r.Key, "device_response_")) {
			actions[r.Key] = true
		}
	}
	if len(actions) < 30 {
		t.Fatalf("the catalogue has %d Wazuh and response audit actions", len(actions))
	}
	written := map[string][]string{}
	var bare []string
	fset := token.NewFileSet()
	for _, dir := range auditSources {
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
				continue
			}
			path := filepath.Join(dir, f.Name())
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				// The pack run's writer adds the organization itself
				if fn.Name.Name == "auditAs" {
					carries := false
					ast.Inspect(fn.Body, func(n ast.Node) bool {
						if c, ok := n.(*ast.CallExpr); ok && len(c.Args) > 0 && orgCarrier(c.Args[0], nil) {
							carries = true
						}
						return true
					})
					if !carries {
						bare = append(bare, "the pack run's auditAs adds no organization")
					}
				}
				// Names assigned from a WithRefs call in this function
				refsVars := map[string]bool{}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
						for i, lhs := range as.Lhs {
							if id, ok := lhs.(*ast.Ident); ok && orgCarrier(as.Rhs[i], nil) {
								refsVars[id.Name] = true
							}
						}
					}
					return true
				})
				where := func(n ast.Node) string {
					p := fset.Position(n.Pos())
					return filepath.Base(p.Filename) + ":" + strconv.Itoa(p.Line)
				}
				action := func(e ast.Expr) string {
					lit, ok := e.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						return ""
					}
					s, _ := strconv.Unquote(lit.Value)
					if actions[s] {
						return s
					}
					return ""
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.CallExpr:
						sel, ok := x.Fun.(*ast.SelectorExpr)
						if !ok || len(x.Args) < 2 {
							return true
						}
						switch sel.Sel.Name {
						case "LogAction", "Audit", "AuditAs", "Note":
							a := action(x.Args[1])
							if (sel.Sel.Name == "AuditAs" || sel.Sel.Name == "Note") && len(x.Args) > 2 {
								a = action(x.Args[2])
							}
							if a == "" {
								return true
							}
							written[a] = append(written[a], where(x))
							if !orgCarrier(x.Args[0], refsVars) {
								bare = append(bare, a+" at "+where(x))
							}
						case "auditAs", "logPairs":
							// The pack run's own writer adds the connection's
							// organization; logPairs writes one entry per
							// organization of its pairs
							for _, arg := range x.Args {
								if a := action(arg); a != "" {
									written[a] = append(written[a], where(x))
								}
							}
						}
					case *ast.CompositeLit:
						// The API server's response entries name their device,
						// whose organization the audit log adds
						var a string
						device := false
						for _, el := range x.Elts {
							kv, ok := el.(*ast.KeyValueExpr)
							if !ok {
								continue
							}
							if k, ok := kv.Key.(*ast.Ident); ok {
								switch k.Name {
								case "Action":
									a = action(kv.Value)
								case "DeviceID":
									device = true
								}
							}
						}
						if a != "" {
							written[a] = append(written[a], where(x))
							if !device {
								bare = append(bare, a+" at "+where(x)+" names no device")
							}
						}
					}
					return true
				})
			}
		}
	}
	var unseen []string
	for a := range actions {
		if len(written[a]) == 0 {
			unseen = append(unseen, a)
		}
	}
	sort.Strings(unseen)
	sort.Strings(bare)
	if len(unseen) > 0 {
		t.Errorf("audit actions whose writes the test finds nowhere (write them with LogAction or Audit and a literal action):\n%s", strings.Join(unseen, "\n"))
	}
	if len(bare) > 0 {
		t.Errorf("audit entries written without their organization (withRefs or auditlog.WithRefs):\n%s", strings.Join(bare, "\n"))
	}
}
