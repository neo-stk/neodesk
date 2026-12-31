package catalogue_test

// The server's sources, type-checked, as the coverage tests read them:
// every event type the code names and every audit action it writes, with
// the feed the action lands in.
//
// The module's own packages are type-checked from source; the standard
// library and other modules come from the export data go list -export
// gives. That is one go list run and no new dependency.

import (
	"bufio"
	"bytes"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const modulePath = "github.com/neodeskapp/neodesk/neodesk-server"

// feed is where an audit action lands; a bit set.
type feed int

const (
	feedAuditLog     feed = 1 << iota // the sealed audit_log table, sent by the audit feed
	feedServerEvents                  // the signal server's server_events table
	// What an entry of the audit log holds besides the action: an account
	// it is about (WriteAbout), an acting account, or none.
	shapeTarget
	shapeNoTarget
	shapeUser
	shapeNoUser
)

// feeds is the part of a feed that names tables.
const feeds = feedAuditLog | feedServerEvents

func (f feed) String() string {
	var parts []string
	if f&feedAuditLog != 0 {
		parts = append(parts, "audit_log")
	}
	if f&feedServerEvents != 0 {
		parts = append(parts, "server_events")
	}
	return strings.Join(parts, "+")
}

// sourceFacts is what the scan found.
type sourceFacts struct {
	eventTypes map[string][]string // event type -> where
	actions    map[string]*found   // audit action -> where and feed
	// problems are audit writes the scan can't follow: an action that is
	// no constant at a call without an "audit actions:" comment, or an
	// audit writer used as a value in a place the scan doesn't follow.
	problems []string
	mod      *module
}

// stringList is the texts of a package variable of the server that is a
// list of string constants (validStatuses = []string{"open", ...}).
func (s *sourceFacts) stringList(t *testing.T, pkgPath, name string) []string {
	t.Helper()
	p := s.mod.pkgs[modulePath+"/"+pkgPath]
	if p == nil {
		t.Fatalf("no package %s", pkgPath)
	}
	var out []string
	for _, f := range p.files {
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, sp := range g.Specs {
				vs, ok := sp.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, n := range vs.Names {
					if n.Name != name || i >= len(vs.Values) {
						continue
					}
					cl, ok := vs.Values[i].(*ast.CompositeLit)
					if !ok {
						t.Fatalf("%s.%s is no list", pkgPath, name)
					}
					for _, el := range cl.Elts {
						if s, _, ok := constString(p, el); ok {
							out = append(out, s)
						}
					}
				}
			}
		}
	}
	if len(out) == 0 {
		t.Fatalf("%s.%s not found", pkgPath, name)
	}
	return out
}

type found struct {
	feed  feed
	where []string
}

var (
	factsOnce sync.Once
	facts     *sourceFacts
	factsErr  error
)

func readSources(t *testing.T) *sourceFacts {
	t.Helper()
	factsOnce.Do(func() {
		root, err := filepath.Abs(serverRoot)
		if err != nil {
			factsErr = err
			return
		}
		m, err := loadModule(root)
		if err != nil {
			factsErr = err
			return
		}
		facts = m.analyse()
	})
	if factsErr != nil {
		t.Fatal(factsErr)
	}
	return facts
}

// module is the server's packages, type-checked.
type module struct {
	// ignored are the server's non-test files the default build leaves out
	// (other operating systems, build tags).
	ignored []string
	root    string
	fset    *token.FileSet
	pkgs    map[string]*srcPkg // by import path, the module's own
	order   []*srcPkg
}

type srcPkg struct {
	path  string
	dir   string
	names []string
	files []*ast.File
	types *types.Package
	info  *types.Info
	// comments: file name -> line -> the actions an "audit actions:"
	// comment on that line names
	notes map[string]map[int][]string
}

func goList(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list %s: %v: %s", strings.Join(args[:min(len(args), 3)], " "), err, stderr.String())
	}
	return out, nil
}

func loadModule(root string) (*module, error) {
	out, err := goList(root, "-deps", "-f", "{{.ImportPath}}\t{{.Dir}}\t{{join .GoFiles \" \"}}\t{{if .Module}}{{.Module.Main}}{{end}}\t{{join .IgnoredGoFiles \" \"}}", "./...")
	if err != nil {
		return nil, err
	}
	m := &module{root: root, fset: token.NewFileSet(), pkgs: map[string]*srcPkg{}}
	var external []string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		cols := strings.Split(sc.Text(), "\t")
		if len(cols) != 5 {
			continue
		}
		if cols[3] != "true" {
			if cols[0] != "unsafe" && cols[0] != "C" {
				external = append(external, cols[0])
			}
			continue
		}
		p := &srcPkg{path: cols[0], dir: cols[1], names: strings.Fields(cols[2])}
		m.pkgs[p.path] = p
		for _, name := range strings.Fields(cols[4]) {
			if !strings.HasSuffix(name, "_test.go") {
				m.ignored = append(m.ignored, filepath.Join(p.dir, name))
			}
		}
	}
	exports := map[string]string{}
	if len(external) > 0 {
		out, err := goList(root, append([]string{"-export", "-f", "{{.ImportPath}}\t{{.Export}}"}, external...)...)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(bytes.NewReader(out))
		for sc.Scan() {
			if path, file, ok := strings.Cut(sc.Text(), "\t"); ok && file != "" {
				exports[path] = file
			}
		}
	}
	gc := importer.ForCompiler(m.fset, "gc", func(path string) (io.ReadCloser, error) {
		f, ok := exports[path]
		if !ok {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(f)
	})
	var check func(path string) (*types.Package, error)
	var imp importerFunc = func(path string) (*types.Package, error) {
		if _, ok := m.pkgs[path]; ok {
			return check(path)
		}
		return gc.Import(path)
	}
	check = func(path string) (*types.Package, error) {
		p := m.pkgs[path]
		if p.types != nil {
			return p.types, nil
		}
		p.notes = map[string]map[int][]string{}
		for _, name := range p.names {
			file := filepath.Join(p.dir, name)
			f, err := parser.ParseFile(m.fset, file, nil, parser.ParseComments)
			if err != nil {
				return nil, err
			}
			p.files = append(p.files, f)
			p.notes[file] = auditNotes(m.fset, f)
		}
		p.info = &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		}
		var errs []error
		conf := types.Config{Importer: imp, Error: func(err error) { errs = append(errs, err) }}
		pkg, _ := conf.Check(path, m.fset, p.files, p.info)
		if len(errs) > 0 {
			return nil, fmt.Errorf("type-checking %s: %v", path, errs[0])
		}
		p.types = pkg
		m.order = append(m.order, p)
		return pkg, nil
	}
	paths := make([]string, 0, len(m.pkgs))
	for path := range m.pkgs {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		if _, err := check(path); err != nil {
			return nil, err
		}
	}
	return m, nil
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

// auditNote is the comment that names the actions of an audit write whose
// action the scan can't work out: "// audit actions: a b c".
var auditNote = regexp.MustCompile(`^//\s*audit actions?:\s*(.+)$`)

func auditNotes(fset *token.FileSet, f *ast.File) map[int][]string {
	out := map[int][]string{}
	for _, g := range f.Comments {
		for _, c := range g.List {
			if m := auditNote.FindStringSubmatch(c.Text); m != nil {
				line := fset.Position(c.Slash).Line
				out[line] = append(out[line], strings.FieldsFunc(m[1], func(r rune) bool { return r == ' ' || r == ',' })...)
			}
		}
	}
	return out
}

// writerKey names something that writes audit entries with one of its
// arguments as the action: a function or method (*types.Func), a variable
// or field of func type (*types.Var), or a function literal.
type writerKey any

// writer is the arguments of a writer that are actions, with the feeds
// they end in.
type writer map[int]feed

// entryArg marks the root writer whose argument is an auditlog.Entry: its
// Action field is the action.
const entryArg = -1

type analysis struct {
	m       *module
	decls   map[*types.Func]declOf
	writers map[writerKey]writer
	// userIdx is the argument of a writer that is the acting account's id.
	userIdx map[writerKey]int
	// sqlSeen are the SQL texts writing the audit tables that a resolved
	// call used.
	sqlSeen map[token.Pos]bool
	// flowFrom and flowShift are the writer a flow starts from, for its
	// account argument.
	flowFrom  writerKey
	flowShift int
	// notesUsed are the "audit actions:" comments a write needed.
	notesUsed map[string]bool
	changed   bool
	facts     *sourceFacts
	// pass is true on the last pass, when actions and problems are
	// recorded.
	record bool
}

type declOf struct {
	pkg  *srcPkg
	decl *ast.FuncDecl
}

func (m *module) analyse() *sourceFacts {
	a := &analysis{m: m, writers: map[writerKey]writer{}, decls: map[*types.Func]declOf{}, userIdx: map[writerKey]int{},
		sqlSeen: map[token.Pos]bool{}, notesUsed: map[string]bool{}}
	for _, p := range m.order {
		for _, f := range p.files {
			for _, d := range f.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok {
					if obj, ok := p.info.Defs[fd.Name].(*types.Func); ok {
						a.decls[obj] = declOf{p, fd}
					}
				}
			}
		}
	}
	a.seed()
	for i := 0; i < 50; i++ {
		a.changed = false
		a.pass()
		a.interfaces()
		if !a.changed {
			break
		}
	}
	a.facts = &sourceFacts{eventTypes: map[string][]string{}, actions: map[string]*found{}}
	a.record = true
	a.pass()
	a.eventTypes()
	a.unusedNotes()
	a.ignoredFiles()
	a.facts.mod = a.m
	return a.facts
}

// seed adds the two root writers.
func (a *analysis) seed() {
	method := func(pkgPath, typ, name string) *types.Func {
		p := a.m.pkgs[modulePath+"/"+pkgPath]
		if p == nil {
			panic("no package " + pkgPath)
		}
		obj, _, _ := types.LookupFieldOrMethod(types.NewPointer(p.types.Scope().Lookup(typ).Type()), true, p.types, name)
		f, ok := obj.(*types.Func)
		if !ok {
			panic("no method " + typ + "." + name)
		}
		return f
	}
	a.writers[method("console/auditlog", "Log", "WriteEntry")] = writer{entryArg: feedAuditLog}
	write, about := method("console/auditlog", "Log", "Write"), method("console/auditlog", "Log", "WriteAbout")
	a.writers[write] = writer{2: feedAuditLog | shapeNoTarget}
	a.writers[about] = writer{3: feedAuditLog | shapeTarget}
	a.userIdx[write], a.userIdx[about] = 1, 1
	a.writers[method("audit", "Logger", "Log")] = writer{0: feedServerEvents}
	// The server events store: every place that sets ServerEvent.Action.
	ev := a.m.pkgs[modulePath+"/db"].types.Scope().Lookup("ServerEvent").Type().Underlying().(*types.Struct)
	for i := 0; i < ev.NumFields(); i++ {
		if ev.Field(i).Name() == "Action" {
			a.writers[carrier{ev.Field(i)}] = writer{0: feedServerEvents}
		}
	}
}

// sqlHelpers are the functions that write the audit tables with SQL whose
// action comes from their callers: the root writers.
var sqlHelpers = map[string]bool{
	modulePath + "/console/auditlog.WriteEntry": true,
	modulePath + "/db.AddServerEvents":          true,
}

// copyUser gives a writer's destination the writer's account argument.
func (a *analysis) copyUser(from, to writerKey, by int) {
	if u, ok := a.userIdx[from]; ok && to != nil {
		if old, had := a.userIdx[to]; !had || old != u+by {
			a.userIdx[to] = u + by
			a.changed = true
		}
	}
}

func (a *analysis) add(k writerKey, i int, f feed) {
	if k == nil {
		return
	}
	if a.flowFrom != nil {
		a.copyUser(a.flowFrom, k, a.flowShift)
	}
	w := a.writers[k]
	if w == nil {
		w = writer{}
		a.writers[k] = w
	}
	if w[i]|f != w[i] {
		w[i] |= f
		a.changed = true
	}
}

// fn is the function a body belongs to.
type fn struct {
	parent *fn
	key    writerKey
	params map[*types.Var]int
	node   ast.Node // *ast.FuncDecl or *ast.FuncLit
	outer  ast.Node // the outermost declaration, for closures
	pkg    *srcPkg
	file   string
	// env holds what the parameters are at the call being resolved, when
	// a callee's result is worked out for one call.
	env   map[*types.Var]resolved
	depth int
}

func (a *analysis) pass() {
	for _, p := range a.m.order {
		for _, f := range p.files {
			file := a.m.fset.Position(f.Pos()).Filename
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				obj, _ := p.info.Defs[fd.Name].(*types.Func)
				a.body(fn{key: keyOfFunc(obj), params: params(p, fd.Type), node: fd, outer: fd, pkg: p, file: file}, fd.Body)
			}
			// Function literals outside functions (package variables)
			for _, d := range f.Decls {
				if g, ok := d.(*ast.GenDecl); ok {
					a.body(fn{pkg: p, file: file, node: g, outer: g}, g)
				}
			}
		}
	}
	if a.record {
		a.sql()
		a.strayInserts()
	}
}

func keyOfFunc(f *types.Func) writerKey {
	if f == nil {
		return nil
	}
	return f.Origin()
}

func params(p *srcPkg, ft *ast.FuncType) map[*types.Var]int {
	out := map[*types.Var]int{}
	i := 0
	for _, fl := range ft.Params.List {
		if len(fl.Names) == 0 {
			i++
			continue
		}
		for _, n := range fl.Names {
			if v, ok := p.info.Defs[n].(*types.Var); ok {
				out[v] = i
			}
			i++
		}
	}
	return out
}

// body walks a function's body; function literals in it are walked as
// functions of their own.
func (a *analysis) body(f fn, root ast.Node) {
	var stack []ast.Node
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		if lit, ok := n.(*ast.FuncLit); ok && n != f.node {
			parent := f
			a.body(fn{parent: &parent, key: lit, params: params(f.pkg, lit.Type), node: lit, outer: f.outer, pkg: f.pkg, file: f.file}, lit.Body)
			if w := a.writers[lit]; w != nil {
				a.flowFrom, a.flowShift = lit, 0
				a.flow(f, w, stack, lit)
				a.flowFrom = nil
			}
			return false
		}
		stack = append(stack, n)
		switch n := n.(type) {
		case *ast.CallExpr:
			a.call(f, n)
			a.value(f, stack, n)
		case *ast.Ident:
			if len(stack) > 1 {
				if se, ok := stack[len(stack)-2].(*ast.SelectorExpr); ok && se.Sel == n {
					return true // seen with its selector
				}
			}
			a.value(f, stack, n)
		case *ast.SelectorExpr:
			a.value(f, stack, n)
		case *ast.RangeStmt:
			if k := a.objKey(f.pkg, n.X); k != nil {
				if w := a.writers[elem{k}]; w != nil {
					if id, ok := n.Value.(*ast.Ident); ok {
						if v, ok := f.pkg.info.ObjectOf(id).(*types.Var); ok {
							for i, fd := range w {
								a.add(v.Origin(), i, fd)
							}
							a.copyUser(elem{k}, v.Origin(), 0)
						}
					}
				}
			}
		case *ast.KeyValueExpr:
			if id, ok := n.Key.(*ast.Ident); ok {
				if fv, ok := f.pkg.info.Uses[id].(*types.Var); ok && fv.IsField() {
					if w := a.writers[carrier{fv.Origin()}]; w != nil {
						a.use(f, n, a.resolve(f, n.Value, map[types.Object]bool{}), w[0])
					}
				}
			}
		case *ast.AssignStmt:
			for j, l := range n.Lhs {
				se, ok := l.(*ast.SelectorExpr)
				if !ok || len(n.Lhs) != len(n.Rhs) {
					continue
				}
				if sel := f.pkg.info.Selections[se]; sel != nil && sel.Kind() == types.FieldVal {
					if w := a.writers[carrier{sel.Obj().(*types.Var).Origin()}]; w != nil {
						a.use(f, n, a.resolve(f, n.Rhs[j], map[types.Object]bool{}), w[0])
					}
				}
			}
		}
		return true
	})
}

// value follows a writer that the top of the stack names, when it is
// used as a value: not called, not a field name in a literal, not what an
// assignment writes to.
func (a *analysis) value(f fn, stack []ast.Node, n ast.Expr) {
	k := a.objKey(f.pkg, n)
	if k == nil || isCallee(stack) {
		return
	}
	w := a.writers[k]
	if w == nil {
		return
	}
	by := shift(f.pkg, n)
	w = shifted(w, by)
	a.flowFrom, a.flowShift = k, by
	defer func() { a.flowFrom = nil }()
	if len(stack) > 1 {
		switch p := stack[len(stack)-2].(type) {
		case *ast.KeyValueExpr:
			if p.Key == n {
				return
			}
		case *ast.AssignStmt:
			for _, l := range p.Lhs {
				if l == n {
					return
				}
			}
		}
	}
	a.flow(f, w, stack[:len(stack)-1], n)
}

// returned is the func value a function returns, when it is a writer.
type returned struct{ of writerKey }

// elem is what a slice or map of writers holds.
type elem struct{ of writerKey }

// shift is 1 for a method expression ((*T).M), whose first argument is
// the receiver, 0 otherwise.
func shift(p *srcPkg, e ast.Expr) int {
	for {
		pe, ok := e.(*ast.ParenExpr)
		if !ok {
			break
		}
		e = pe.X
	}
	if se, ok := e.(*ast.SelectorExpr); ok {
		if sel := p.info.Selections[se]; sel != nil && sel.Kind() == types.MethodExpr {
			return 1
		}
	}
	return 0
}

func shifted(w writer, by int) writer {
	if by == 0 {
		return w
	}
	out := writer{}
	for i, fd := range w {
		if i == entryArg {
			out[1+by] = fd
		} else {
			out[i+by] = fd
		}
	}
	return out
}

// isCallee reports whether the top of the stack is the function a call
// calls, not a value.
func isCallee(stack []ast.Node) bool {
	n := stack[len(stack)-1]
	for i := len(stack) - 2; i >= 0; i-- {
		switch p := stack[i].(type) {
		case *ast.ParenExpr:
			n = p
			continue
		case *ast.CallExpr:
			return p.Fun == n
		case *ast.SelectorExpr:
			// x.f: the identifier f is part of the selector
			if p.Sel == n {
				n = p
				continue
			}
			return true // x of x.f is not a value of x's own
		}
		return false
	}
	return false
}

// objKey is the writer key an identifier or selector names.
func (a *analysis) objKey(p *srcPkg, e ast.Expr) writerKey {
	switch e := e.(type) {
	case *ast.ParenExpr:
		return a.objKey(p, e.X)
	case *ast.Ident:
		switch o := p.info.Uses[e].(type) {
		case *types.Func:
			return o.Origin()
		case *types.Var:
			return o.Origin()
		}
	case *ast.SelectorExpr:
		if sel := p.info.Selections[e]; sel != nil {
			switch o := sel.Obj().(type) {
			case *types.Func:
				return o.Origin()
			case *types.Var:
				return o.Origin()
			}
		}
		return a.objKey(p, e.Sel)
	case *ast.FuncLit:
		return e
	case *ast.CallExpr:
		if k := a.objKey(p, e.Fun); k != nil {
			return returned{k}
		}
	case *ast.IndexExpr:
		if k := a.objKey(p, e.X); k != nil {
			return elem{k}
		}
	}
	return nil
}

// call handles a call to a writer: an action that is a parameter makes
// the caller a writer, a constant is recorded, anything else needs a note.
func (a *analysis) call(f fn, c *ast.CallExpr) {
	k := a.objKey(f.pkg, c.Fun)
	if k == nil {
		return
	}
	by := shift(f.pkg, c.Fun)
	w := a.writers[k]
	for i, fd := range w {
		var res resolved
		if i == entryArg {
			if len(c.Args) < 2+by {
				continue
			}
			var shape feed
			res, shape = a.entry(f, c.Args[1+by], map[types.Object]bool{})
			fd |= shape
		} else {
			if i+by >= len(c.Args) {
				continue
			}
			res = a.resolve(f, c.Args[i+by], map[types.Object]bool{})
		}
		if u, ok := a.userIdx[k]; ok && u+by < len(c.Args) {
			fd |= a.user(f, c.Args[u+by], res)
		}
		a.use(f, c, res, fd)
	}
}

// user is the shape bit of the acting account a call passes: none for the
// constant 0, an account for anything else. When the account is a
// parameter that the caller forwards with the action, the caller's own
// callers decide.
func (a *analysis) user(f fn, e ast.Expr, action resolved) feed {
	if tv, ok := f.pkg.info.Types[e]; ok && tv.Value != nil {
		if v, ok := constant.Int64Val(tv.Value); ok && v == 0 {
			return shapeNoUser
		}
		return shapeUser
	}
	if id, ok := e.(*ast.Ident); ok && len(action.params) > 0 {
		if v, ok := f.pkg.info.Uses[id].(*types.Var); ok {
			if i, ok := f.params[v]; ok && f.key != nil {
				if old, had := a.userIdx[f.key]; !had || old != i {
					a.userIdx[f.key] = i
					a.changed = true
				}
				return 0
			}
		}
	}
	return shapeUser
}

func (a *analysis) use(f fn, at ast.Node, res resolved, fd feed) {
	for _, pr := range res.params {
		a.add(pr.key, pr.idx, fd)
	}
	for _, fv := range res.fields {
		a.add(carrier{fv}, 0, fd)
	}
	if !a.record {
		return
	}
	pos := a.m.fset.Position(at.Pos())
	where := a.rel(pos)
	actions := res.consts
	line := pos.Line
	noted := f.pkg.notes[pos.Filename][line]
	if noted == nil {
		line--
		noted = f.pkg.notes[pos.Filename][line]
	}
	switch {
	case res.bad && noted == nil:
		a.facts.problems = append(a.facts.problems, where+": the audit action is no constant; name the actions in a comment \"// audit actions: a b\" on the line above")
		return
	case res.bad:
		a.notesUsed[pos.Filename+":"+strconv.Itoa(line)] = true
		actions = append(actions, noted...)
	case noted != nil && len(res.consts) > 0:
		a.facts.problems = append(a.facts.problems, where+": the scan finds this write's action itself; remove the \"audit actions:\" comment")
	}
	for _, act := range actions {
		x := a.facts.actions[act]
		if x == nil {
			x = &found{}
			a.facts.actions[act] = x
		}
		x.feed |= fd
		x.where = append(x.where, where)
	}
}

func (a *analysis) rel(pos token.Position) string {
	r, err := filepath.Rel(a.m.root, pos.Filename)
	if err != nil {
		r = pos.Filename
	}
	return filepath.ToSlash(r) + ":" + strconv.Itoa(pos.Line)
}

// resolved is what an action argument can be.
type resolved struct {
	consts []string
	params []paramRef
	fields []*types.Var
	bad    bool
}

// carrier is a struct field that holds an action on its way to a writer
// (DevicePasswordEvent.Action): every place that sets it gives actions.
type carrier struct{ field *types.Var }

// paramRef is a parameter of a function or of a function around it.
type paramRef struct {
	key writerKey
	idx int
}

func (r *resolved) merge(o resolved) {
	r.consts = append(r.consts, o.consts...)
	r.params = append(r.params, o.params...)
	r.fields = append(r.fields, o.fields...)
	r.bad = r.bad || o.bad
}

func (a *analysis) resolve(f fn, e ast.Expr, seen map[types.Object]bool) resolved {
	info := f.pkg.info
	if tv, ok := info.Types[e]; ok && tv.Value != nil {
		if tv.Value.Kind() == constant.String {
			return resolved{consts: []string{constant.StringVal(tv.Value)}}
		}
		return resolved{bad: true}
	}
	switch e := e.(type) {
	case *ast.ParenExpr:
		return a.resolve(f, e.X, seen)
	case *ast.CallExpr:
		if tv, ok := info.Types[e.Fun]; ok && tv.IsType() && len(e.Args) == 1 {
			return a.resolve(f, e.Args[0], seen)
		}
		return a.result(f, e, seen)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			break
		}
		l, r := a.resolve(f, e.X, seen), a.resolve(f, e.Y, seen)
		if l.bad || r.bad || len(l.params)+len(r.params)+len(l.fields)+len(r.fields) > 0 {
			return resolved{bad: true}
		}
		var out resolved
		for _, x := range l.consts {
			for _, y := range r.consts {
				out.consts = append(out.consts, x+y)
			}
		}
		return out
	case *ast.SelectorExpr:
		if sel := info.Selections[e]; sel != nil && sel.Kind() == types.FieldVal {
			if fv, ok := sel.Obj().(*types.Var); ok && fv.Pkg() != nil && strings.HasPrefix(fv.Pkg().Path(), modulePath) {
				return resolved{fields: []*types.Var{fv.Origin()}}
			}
		}
	case *ast.Ident:
		v, ok := info.Uses[e].(*types.Var)
		if !ok {
			return resolved{bad: true}
		}
		if r, ok := f.env[v]; ok {
			return r
		}
		for g := &f; g != nil; g = g.parent {
			if f.env != nil {
				break // inside a callee worked out for one call
			}
			if i, ok := g.params[v]; ok {
				return resolved{params: []paramRef{{g.key, i}}}
			}
		}
		return a.local(f, v, seen, func(rhs ast.Expr) resolved { return a.resolve(f, rhs, seen) })
	}
	return resolved{bad: true}
}

// result works out what a call to a function of the module returns, from
// its return statements, with the call's arguments for its parameters.
func (a *analysis) result(f fn, c *ast.CallExpr, seen map[types.Object]bool) resolved {
	obj, ok := a.objKey(f.pkg, c.Fun).(*types.Func)
	if !ok || f.depth > 4 {
		return resolved{bad: true}
	}
	d, ok := a.decls[obj]
	if !ok || d.decl.Body == nil || d.decl.Type.Results == nil || d.decl.Type.Results.NumFields() != 1 {
		return resolved{bad: true}
	}
	env := map[*types.Var]resolved{}
	for v, i := range params(d.pkg, d.decl.Type) {
		if i < len(c.Args) {
			env[v] = a.resolve(f, c.Args[i], seen)
		} else {
			env[v] = resolved{bad: true}
		}
	}
	g := fn{params: map[*types.Var]int{}, node: d.decl, outer: d.decl, pkg: d.pkg, env: env, depth: f.depth + 1}
	var out resolved
	any := false
	ast.Inspect(d.decl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			any = true
			if len(n.Results) != 1 {
				out.bad = true
				return false
			}
			out.merge(a.resolve(g, n.Results[0], map[types.Object]bool{}))
		}
		return true
	})
	if !any || len(out.params) > 0 {
		out.bad = true
	}
	return out
}

// local resolves a local variable by every value assigned to it in the
// declaration it lives in.
func (a *analysis) local(f fn, v *types.Var, seen map[types.Object]bool, each func(ast.Expr) resolved) resolved {
	if seen[v] || v.Parent() == nil || v.Parent() == f.pkg.types.Scope() || v.IsField() {
		return resolved{bad: true}
	}
	if v.Pos() < f.outer.Pos() || v.Pos() > f.outer.End() {
		return resolved{bad: true}
	}
	seen[v] = true
	var out resolved
	assigned := false
	info := f.pkg.info
	ast.Inspect(f.outer, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for j, l := range n.Lhs {
				id, ok := l.(*ast.Ident)
				if !ok || (info.Defs[id] != v && info.Uses[id] != v) {
					continue
				}
				assigned = true
				if len(n.Lhs) != len(n.Rhs) || n.Tok != token.ASSIGN && n.Tok != token.DEFINE {
					out.bad = true
					continue
				}
				out.merge(each(n.Rhs[j]))
			}
		case *ast.ValueSpec:
			for j, id := range n.Names {
				if info.Defs[id] != v {
					continue
				}
				assigned = true
				if len(n.Values) == 0 {
					continue // var x string: its zero value is no action
				}
				if j >= len(n.Values) {
					out.bad = true
					continue
				}
				out.merge(each(n.Values[j]))
			}
		case *ast.UnaryExpr:
			if id, ok := n.X.(*ast.Ident); ok && n.Op == token.AND && info.Uses[id] == v {
				out.bad = true // its address is taken
			}
		case *ast.RangeStmt:
			for _, x := range []ast.Expr{n.Key, n.Value} {
				if id, ok := x.(*ast.Ident); ok && (info.Defs[id] == v || info.Uses[id] == v) {
					out.bad = true
				}
			}
		}
		return true
	})
	if !assigned {
		out.bad = true
	}
	return out
}

// entry resolves the Action of an auditlog.Entry argument, and what else
// the entry holds: a target account, an acting account set from something
// else than a parameter, or no acting account at all.
func (a *analysis) entry(f fn, e ast.Expr, seen map[types.Object]bool) (resolved, feed) {
	info := f.pkg.info
	fromComposite := func(cl *ast.CompositeLit) (resolved, feed) {
		res := resolved{bad: true}
		var shape feed
		user, target := false, false
		for _, el := range cl.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			id, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			switch id.Name {
			case "Action":
				res = a.resolve(f, kv.Value, seen)
			case "TargetUserID":
				target = true
				shape |= shapeTarget
			case "UserID":
				user = true
				if r := a.resolve(f, unaddr(kv.Value), seen); len(r.params) == 0 {
					shape |= shapeUser
				}
			}
		}
		if !user {
			shape |= shapeNoUser
		}
		if !target {
			shape |= shapeNoTarget
		}
		return res, shape
	}
	switch e := e.(type) {
	case *ast.ParenExpr:
		return a.entry(f, e.X, seen)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return a.entry(f, e.X, seen)
		}
	case *ast.CompositeLit:
		return fromComposite(e)
	case *ast.Ident:
		v, ok := info.Uses[e].(*types.Var)
		if !ok {
			return resolved{bad: true}, 0
		}
		if _, ok := f.params[v]; ok {
			return resolved{bad: true}, 0 // an Entry passed in: its writer is the caller's call
		}
		var shape feed
		out := a.local(f, v, seen, func(rhs ast.Expr) resolved {
			rhs = unaddr(rhs)
			cl, ok := rhs.(*ast.CompositeLit)
			if !ok {
				return resolved{bad: true}
			}
			r, sh := fromComposite(cl)
			shape |= sh
			if r.bad && len(r.consts) == 0 {
				r = resolved{} // no Action in the literal: it may be set below
			}
			return r
		})
		// v.Action = x, v.UserID = ..., v.TargetUserID = ...
		action := false
		ast.Inspect(f.outer, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for j, l := range as.Lhs {
				se, ok := l.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				if id, ok := se.X.(*ast.Ident); !ok || info.Uses[id] != v || j >= len(as.Rhs) {
					continue
				}
				switch se.Sel.Name {
				case "Action":
					action = true
					out.merge(a.resolve(f, as.Rhs[j], seen))
				case "TargetUserID":
					shape = shape&^shapeNoTarget | shapeTarget
				case "UserID":
					shape &^= shapeNoUser // set here, by the caller's account
				}
			}
			return true
		})
		if len(out.consts) == 0 && len(out.params) == 0 && len(out.fields) == 0 && !action {
			out.bad = true
		}
		return out, shape
	}
	return resolved{bad: true}, 0
}

func unaddr(e ast.Expr) ast.Expr {
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		return u.X
	}
	return e
}

// flow follows a writer used as a value to where it goes: a variable, a
// field, a parameter. A place the scan can't follow is a problem.
func (a *analysis) flow(f fn, w writer, stack []ast.Node, v ast.Node) {
	info := f.pkg.info
	var child ast.Node = v
	for i := len(stack) - 1; i >= 0; i-- {
		switch p := stack[i].(type) {
		case *ast.ParenExpr:
			child = p
			continue
		case *ast.CallExpr:
			if tv, ok := info.Types[p.Fun]; ok && tv.IsType() {
				child = p // a conversion to a func type
				continue
			}
			sig, ok := info.Types[p.Fun].Type.(*types.Signature)
			if !ok {
				break
			}
			for j, arg := range p.Args {
				if arg != child {
					continue
				}
				var param *types.Var
				switch {
				case sig.Variadic() && j >= sig.Params().Len()-1:
					param = nil
				default:
					param = sig.Params().At(j)
				}
				if param == nil {
					break
				}
				for i, fd := range w {
					a.add(param.Origin(), i, fd)
				}
				return
			}
		case *ast.AssignStmt:
			for j, r := range p.Rhs {
				if r == child && len(p.Lhs) == len(p.Rhs) {
					for i, fd := range w {
						a.add(a.objKey(f.pkg, p.Lhs[j]), i, fd)
						if id, ok := p.Lhs[j].(*ast.Ident); ok {
							if o, ok := info.Defs[id].(*types.Var); ok {
								a.add(o.Origin(), i, fd)
							}
						}
					}
					return
				}
			}
		case *ast.ValueSpec:
			for j, r := range p.Values {
				if r == child && j < len(p.Names) {
					if o, ok := info.Defs[p.Names[j]].(*types.Var); ok {
						for i, fd := range w {
							a.add(o.Origin(), i, fd)
						}
					}
					return
				}
			}
		case *ast.KeyValueExpr:
			if p.Value == child {
				if id, ok := p.Key.(*ast.Ident); ok {
					if o, ok := info.Uses[id].(*types.Var); ok && o.IsField() {
						for i, fd := range w {
							a.add(o.Origin(), i, fd)
						}
						return
					}
				}
			}
		case *ast.ReturnStmt:
			if f.key != nil {
				for i, fd := range w {
					a.add(returned{f.key}, i, fd)
				}
				return
			}
		case *ast.BinaryExpr:
			return // f != nil
		case *ast.IfStmt, *ast.ExprStmt, *ast.BlockStmt:
			return
		}
		break
	}
	if a.record {
		a.facts.problems = append(a.facts.problems, a.rel(a.m.fset.Position(v.Pos()))+
			": an audit writer is used as a value in a place the scan doesn't follow")
	}
}

// interfaces makes an interface method a writer when a writer of the
// module implements it.
func (a *analysis) interfaces() {
	byName := map[string][]*types.Func{}
	for k := range a.writers {
		if m, ok := k.(*types.Func); ok {
			byName[m.Name()] = append(byName[m.Name()], m)
		}
	}
	for _, p := range a.m.order {
		for id, obj := range p.info.Defs {
			im, ok := obj.(*types.Func)
			if !ok {
				continue
			}
			sig := im.Type().(*types.Signature)
			if sig.Recv() == nil {
				continue
			}
			iface, ok := sig.Recv().Type().Underlying().(*types.Interface)
			if !ok {
				continue
			}
			_ = id
			for _, m := range byName[im.Name()] {
				w := a.writers[m]
				msig := m.Type().(*types.Signature)
				if msig.Recv() == nil {
					continue
				}
				rt := msig.Recv().Type()
				if _, isIface := rt.Underlying().(*types.Interface); isIface {
					continue
				}
				if types.Implements(rt, iface) || types.Implements(types.NewPointer(rt), iface) {
					for i, fd := range w {
						if i != entryArg {
							a.add(im, i, fd)
						}
					}
				}
			}
		}
	}
}

// insertAudit finds SQL that writes the audit tables outside their own
// writers.
var insertAudit = regexp.MustCompile(`(?is)insert\s+into\s+(audit_log|server_events)\s*\(([^)]*)\)\s*values\s*\(([^)]*)\)`)

// sql records the actions of SQL inserts into the audit tables. The
// tables' own writers (auditlog and the server events store) are left
// out: what they insert comes from the root writers' callers.
func (a *analysis) sql() {
	for _, p := range a.m.order {
		for _, file := range p.files {
			fname := a.m.fset.Position(file.Pos()).Filename
			for _, d := range file.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				f := fn{params: params(p, fd.Type), node: fd, outer: fd, pkg: p, file: fname}
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					c, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					for qi, arg := range c.Args {
						q, lit, ok := constString(p, arg)
						if !ok {
							continue
						}
						m := insertAudit.FindStringSubmatch(q)
						if m == nil {
							continue
						}
						fd := feedAuditLog
						if strings.EqualFold(m[1], "server_events") {
							fd = feedServerEvents
						}
						cols := splitTrim(m[2])
						vals := strings.Split(m[3], ",")
						for i := range vals {
							vals[i] = strings.TrimSpace(vals[i])
						}
						res := resolved{bad: true}
						for ci, col := range cols {
							if col != "action" || ci >= len(vals) {
								continue
							}
							if s, err := strconv.Unquote(strings.ReplaceAll(vals[ci], "'", `"`)); err == nil {
								res = resolved{consts: []string{s}}
								break
							}
							if qi+1 == len(c.Args) {
								res = resolved{} // the query alone, passed on to the call that runs it
								lit = nil
								break
							}
							ordinal := -1
							if vals[ci] == "?" {
								ordinal = 0
								for _, x := range vals[:ci] {
									if x == "?" {
										ordinal++
									}
								}
							} else if n, err := strconv.Atoi(strings.TrimPrefix(vals[ci], "$")); err == nil {
								ordinal = n - 1
							}
							if ordinal >= 0 && qi+1+ordinal < len(c.Args) {
								res = a.resolve(f, c.Args[qi+1+ordinal], map[types.Object]bool{})
							}
						}
						if lit != nil {
							a.sqlSeen[lit.Pos()] = true
						}
						a.use(f, c, res, fd)
					}
					return true
				})
			}
		}
	}
}

// constString is the text of a constant argument, also inside a call
// like bind(`...`).
func constString(p *srcPkg, e ast.Expr) (string, *ast.BasicLit, bool) {
	if tv, ok := p.info.Types[e]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		lit, _ := e.(*ast.BasicLit)
		return constant.StringVal(tv.Value), lit, true
	}
	if c, ok := e.(*ast.CallExpr); ok && len(c.Args) == 1 {
		return constString(p, c.Args[0])
	}
	return "", nil, false
}

// writesAudit finds any SQL text that inserts into an audit table.
var writesAudit = regexp.MustCompile(`(?i)insert\s+into\s+"?(audit_log|server_events)\b`)

// strayInserts reports SQL texts that insert into the audit tables
// outside the root writers and not at a call the scan resolved: a query
// kept in a variable, built in pieces, or run by a helper the scan doesn't
// know.
func (a *analysis) strayInserts() {
	for _, p := range a.m.order {
		for _, file := range p.files {
			for _, d := range file.Decls {
				helper := false
				if fd, ok := d.(*ast.FuncDecl); ok {
					helper = sqlHelpers[p.path+"."+fd.Name.Name]
				}
				ast.Inspect(d, func(n ast.Node) bool {
					lit, ok := n.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING || helper || a.sqlSeen[lit.Pos()] {
						return true
					}
					if s, err := strconv.Unquote(lit.Value); err == nil && writesAudit.MatchString(s) {
						a.facts.problems = append(a.facts.problems, a.rel(a.m.fset.Position(lit.Pos()))+
							": SQL that writes an audit table where the scan can't see its action; run it with its action as an argument")
					}
					return true
				})
			}
		}
	}
}

// unusedNotes reports "audit actions:" comments above no write that needs
// them.
func (a *analysis) unusedNotes() {
	for _, p := range a.m.order {
		for file, lines := range p.notes {
			for line := range lines {
				if !a.notesUsed[file+":"+strconv.Itoa(line)] {
					a.facts.problems = append(a.facts.problems, a.rel(token.Position{Filename: file, Line: line})+
						": an \"audit actions:\" comment above no audit write whose action the scan can't work out")
				}
			}
		}
	}
}

// ignoredFiles reports a call to a known writer in a file the default
// build leaves out, which the scan doesn't type-check. The check goes by
// the writer's name only.
func (a *analysis) ignoredFiles() {
	names := map[string]bool{}
	for k := range a.writers {
		switch o := k.(type) {
		case *types.Func:
			names[o.Name()] = true
		case *types.Var:
			names[o.Name()] = true
		}
	}
	for _, file := range a.m.ignored {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			a.facts.problems = append(a.facts.problems, err.Error())
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && names[funcName(c.Fun)] {
				rel, _ := filepath.Rel(a.m.root, file)
				a.facts.problems = append(a.facts.problems, filepath.ToSlash(rel)+": calls "+funcName(c.Fun)+
					", an audit writer's name, in a file the default build leaves out, which the scan doesn't read")
			}
			return true
		})
	}
}

func funcName(e ast.Expr) string {
	switch f := e.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.ParenExpr:
		return funcName(f.X)
	}
	return ""
}

func splitTrim(s string) []string {
	parts := strings.Split(s, ",")
	for i := range parts {
		parts[i] = strings.ToLower(strings.TrimSpace(parts[i]))
	}
	return parts
}

// eventTypes records every constant of type integrations.Type: declared
// constants, conversions and untyped texts used as one.
func (a *analysis) eventTypes() {
	ip := a.m.pkgs[modulePath+"/console/integrations"]
	typ := ip.types.Scope().Lookup("Type").Type()
	for _, p := range a.m.order {
		for e, tv := range p.info.Types {
			if tv.Value == nil || tv.Value.Kind() != constant.String || !types.Identical(tv.Type, typ) {
				continue
			}
			s := constant.StringVal(tv.Value)
			if s == "" {
				continue
			}
			a.facts.eventTypes[s] = append(a.facts.eventTypes[s], a.rel(a.m.fset.Position(e.Pos())))
		}
	}
}
