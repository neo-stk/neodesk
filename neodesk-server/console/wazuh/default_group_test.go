package wazuh

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The one-group role may move an agent of Wazuh's default group into its
// own group and take it out of default (W97, W100, W104). The only code
// that changes an agent's groups is the install's own registration
// (registerFor, on the agent it registered a moment before, for a
// connection with the full role) and the agents sync's step for the
// registrations NeoDesk noted as waiting for their group
// (moveWaitingRegistrations, on a waiting registration's id: into the
// group, out of default, the undo, and out again when it is given up), and only that step names default.
// No route or job (a link, a confirmed suggestion, "manage", the rollout)
// can have NeoDesk move another agent out of default.
func TestOnlyTheWaitingRegistrationsLeaveTheDefaultGroup(t *testing.T) {
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var calls []string
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			registered := map[string]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				// reg, err := s.registerNamed(...) names the agent just made, or
				// one whose key proves an earlier request made it
				if as, ok := n.(*ast.AssignStmt); ok && len(as.Rhs) == 1 {
					if call, ok := as.Rhs[0].(*ast.CallExpr); ok {
						if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "registerNamed" {
							if id, ok := as.Lhs[0].(*ast.Ident); ok {
								registered[id.Name] = true
							}
						}
					}
				}
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "AssignAgentGroup" && sel.Sel.Name != "RemoveAgentGroup") || types(fn) == "v4" || types(fn) == "v5" {
					return true
				}
				where := fset.Position(call.Pos()).String()
				arg, _ := call.Args[1].(*ast.SelectorExpr)
				var base *ast.Ident
				if arg != nil {
					base, _ = ast.Unparen(arg.X).(*ast.Ident)
				}
				own := sel.Sel.Name == "AssignAgentGroup" && fn.Name.Name == "registerFor" && base != nil && registered[base.Name] && arg.Sel.Name == "ID"
				waiting := fn.Name.Name == "moveWaitingRegistrations" && base != nil && base.Name == "w" && arg.Sel.Name == "agentID"
				if !own && !waiting {
					t.Errorf("%s: %s moves an agent that is neither the one it just registered nor a waiting registration", where, fn.Name.Name)
				}
				if lit, ok := call.Args[2].(*ast.BasicLit); ok && lit.Value == `"default"` && !(waiting && sel.Sel.Name == "RemoveAgentGroup") {
					t.Errorf("%s: %s names the default group", where, fn.Name.Name)
				}
				calls = append(calls, where)
				return true
			})
		}
	}
	if len(calls) != 5 {
		t.Errorf("the group is changed %d times, want five times (registerFor, and moveWaitingRegistrations's move, leaving default, undo and giving up): %v", len(calls), calls)
	}
	// and a waiting registration is one NeoDesk noted as waiting
	src, err := os.ReadFile("group_wait.go")
	if err != nil || !strings.Contains(string(src), "WHERE connection_id = ? AND group_pending = 1 AND conn_gen = ?") {
		t.Error("waitingRegistrations reads more than the connection's waiting registrations")
	}
}

// types names a method's receiver type.
func types(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	if star, ok := fn.Recv.List[0].Type.(*ast.StarExpr); ok {
		if id, ok := star.X.(*ast.Ident); ok {
			return id.Name
		}
	}
	return ""
}

// An organization's setup, whose role is narrowed to its group, reads the
// version first like any other and makes nothing on Wazuh 5: no group,
// policy, role or user.
func TestANarrowedSetupNeverRunsOnWazuh5(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		f := newFake(t)
		sec := newWazuhSecurity()
		f.handle = sec.handle(f)
		answerWazuh5(t, f)
		s := testService(t, db)
		if _, err := db.Exec(t.Context(), `INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme')`); err != nil {
			t.Fatal(err)
		}
		c, err := s.Create(t.Context(), Input{
			Name: new("Acme"), Scope: new(ScopeOrganization), OrgID: new("acme"), APIURL: new(f.srv.URL), IndexerURL: new(f.srv.URL), CACerts: new(f.caPEM()),
			APIUser: new("neodesk"), APIPassword: new("api-Passw0rd."), IndexerUser: new("neodesk"), IndexerPassword: new("indexer-Passw0rd."),
		}, "test")
		if err != nil {
			t.Fatal(err)
		}
		if RoleGroup(c) != "neodesk-acme" {
			t.Fatalf("the connection's role is narrowed to %q", RoleGroup(c))
		}
		from := f.callCount()
		res, err := s.SetUp(t.Context(), c.ID, admin)
		if err != nil {
			t.Fatal(err)
		}
		if res.OK || res.Error != wazuh5Refusal || len(res.Steps) != 1 || res.Steps[0].What != "version" {
			t.Errorf("%+v", res)
		}
		onlyWazuh5Reads(t, f, from, "the narrowed setup")
		if after := connOf(t, s, c.ID); !after.Owned.IsEmpty() {
			t.Errorf("the setup recorded objects %v", after.Owned.Names())
		}
	})
}
