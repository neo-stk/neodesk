package ownershipinventory

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/companionupdates"
)

func TestListenerInventory(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	var registrations []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			// devseed fills and serves test instances, no server has it
			if entry.Name() == "testdata" || entry.Name() == "storetest" || entry.Name() == "devseed" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		file = filepath.ToSlash(file)
		// api.TestDirectAPIOwnershipInventory covers those registrations.
		if strings.HasPrefix(file, "api/") && file != "api/metrics_listener.go" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !strings.Contains(string(data), ".Handle") {
			return nil
		}
		parsed, err := parser.ParseFile(fset, path, data, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			method, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || method.Sel.Name != "Handle" && method.Sel.Name != "HandleFunc" {
				return true
			}
			mux, ok := method.X.(*ast.Ident)
			if !ok || mux.Name != "mux" && mux.Name != "wsMux" {
				return true
			}
			pattern, err := listenerPattern(call.Args[0])
			if err != nil {
				t.Errorf("%s: %v", fset.Position(call.Pos()), err)
			} else {
				registrations = append(registrations, file+": "+pattern)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	Check(t, "listener-http", registrations)
}

func listenerPattern(expr ast.Expr) (string, error) {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		return strconv.Unquote(expr.Value)
	case *ast.Ident:
		switch expr.Name {
		case "GenericPath":
			return companionupdates.GenericPath, nil
		case "EmbeddedPath":
			return companionupdates.EmbeddedPath, nil
		case "HeadlessPath":
			return companionupdates.HeadlessPath, nil
		}
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			left, err := listenerPattern(expr.X)
			if err != nil {
				return "", err
			}
			right, err := listenerPattern(expr.Y)
			return left + right, err
		}
	}
	return "", fmt.Errorf("unrecognized listener pattern %T", expr)
}
