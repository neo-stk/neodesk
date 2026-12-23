package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// v4Makers are the functions that may make a v4, and why.
var v4Makers = map[string]string{
	"choose.go newV4":            "the base of every connection's client, which the chooser then wraps or keeps",
	"choose.go newestClient":     "a client of no connection, for what depends on no server",
	"choose.go clientForVersion": "a client of no connection, handed to the chooser",
	"v4.go v4.adminAPI":          "the setup's admin client on the same API, which reads the version before it writes",
	"v4.go v4.adminIndexer":      "the setup's admin client on the same indexer, after the API side refused Wazuh 5",
	"v4.go eventAPIReason":       "a client of no connection for its Supported only",
}

// v4Holders are the functions outside the chooser and the v4 client's own
// files that take a connection's 4.x client directly (a *v4, or one of the
// accessors that answer one), and why that can't reach Wazuh 5 past the
// choice by version.
var v4Holders = map[string]string{
	"service.go Service.Client":           "hands the base to chooseClient",
	"service.go Service.privateClient":    "an accessor: its callers are named here",
	"service.go Service.storedClient":     "an accessor: its callers are named here",
	"service.go Service.client":           "an accessor: its callers are named here",
	"service.go Service.clientOf":         "makes the base through newV4",
	"service.go Service.Delete":           "the teardown removes only what a setup made, and a setup never ran on Wazuh 5",
	"check.go Service.Test":               "the connection test picks its client with clientAndInfo from what the server answers",
	"setup.go Service.SetUp":              "setupRefusal or v4.SetUp read the version and refuse Wazuh 5 before anything is made (TestSetupNeverRunsOnWazuh5)",
	"setup.go Service.settlePending":      "signs in only, to see whether a pending password took",
	"setup.go Service.setupRefusal":       "reads the API's root only",
	"packrun.go packRun":                  "the run's client; readInfo refuses Wazuh 5 after the API's root (TestPackRunsNeverWriteToWazuh5)",
	"packrun.go Service.startPack":        "hands the client to newRun, whose readInfo refuses Wazuh 5",
	"packrun.go Service.newRun":           "same",
	"packrecover.go Service.recoverRun":   "the recovery's run starts with readInfo too (TestPackRecoveryNeverWritesToWazuh5)",
	"packstatus.go Service.PackStatus":    "reads only: whether the manager loaded the pack's files since its last write",
	"packcluster.go changeLoaded":         "reads only: when each node's analysisd started, for a change a run wrote on Wazuh 4",
	"packinstall.go loadedSince":          "same, for a single manager",
	"event_sink.go Service.writeEventAPI": "refuses through eventAPIReason (Supported) before POST /events (TestEventWriterNeverPostsToWazuh5)",
	"v5.go v5":                            "v5 signs in and reads the API's root through the base",
}

// declName names a top-level declaration: "Recv.Name" for a method, the
// name for a function or a type.
func declName(d ast.Decl) string {
	switch x := d.(type) {
	case *ast.FuncDecl:
		if x.Recv != nil && len(x.Recv.List) == 1 {
			t := x.Recv.List[0].Type
			if st, ok := t.(*ast.StarExpr); ok {
				t = st.X
			}
			if id, ok := t.(*ast.Ident); ok {
				return id.Name + "." + x.Name.Name
			}
		}
		return x.Name.Name
	case *ast.GenDecl:
		for _, sp := range x.Specs {
			switch sp := sp.(type) {
			case *ast.TypeSpec:
				return sp.Name.Name
			case *ast.ValueSpec:
				return sp.Names[0].Name
			}
		}
	}
	return ""
}

// No function but the ones v4Makers names makes a v4 (a literal, new, a
// zero value, an alias), and none outside the chooser and the v4 client's
// own files holds one except those v4Holders names: a caller that made
// or kept its own would walk around the choice by version.
func TestOnlyTheChooserMakesV4(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	made, held := map[string]bool{}, map[string]bool{}
	accessors := map[string]bool{"client": true, "clientOf": true, "privateClient": true, "storedClient": true}
	isV4 := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == "v4"
	}
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		own := name == "v4.go" || name == "choose.go" || strings.HasPrefix(name, "v4_")
		for _, d := range f.Decls {
			key := name + " " + declName(d)
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv != nil {
				// a method's receiver is not a holder
				fd = &ast.FuncDecl{Name: fd.Name, Type: fd.Type, Body: fd.Body}
				d = fd
			}
			mark := func(pos token.Pos) {
				made[key] = true
				if v4Makers[key] == "" {
					t.Errorf("%s (%s) makes a v4: use chooseClient (choose.go), or name it in v4Makers with the reason", fset.Position(pos), key)
				}
			}
			ast.Inspect(d, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CompositeLit:
					if isV4(x.Type) {
						mark(x.Pos())
					}
				case *ast.CallExpr:
					if fn, ok := x.Fun.(*ast.Ident); ok && fn.Name == "new" && len(x.Args) == 1 && isV4(x.Args[0]) {
						mark(x.Pos())
					}
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && accessors[sel.Sel.Name] && !own {
						held[key] = true
					}
				case *ast.ValueSpec:
					if isV4(x.Type) {
						mark(x.Pos())
					}
				case *ast.TypeSpec:
					if isV4(x.Type) {
						mark(x.Pos())
					}
				case *ast.StarExpr:
					if isV4(x.X) && !own {
						held[key] = true
					}
				}
				return true
			})
		}
	}
	if checked < 10 {
		t.Fatalf("checked %d files: the test reads the wrong folder", checked)
	}
	for key := range held {
		if v4Holders[key] == "" {
			t.Errorf("%s holds a connection's v4 directly: go through chooseClient, or name it in v4Holders with the reason it can't reach Wazuh 5", key)
		}
	}
	for key := range v4Holders {
		if !held[key] {
			t.Errorf("v4Holders names %s, which holds no v4 any more", key)
		}
	}
	for key := range v4Makers {
		if !made[key] {
			t.Errorf("v4Makers names %s, which makes no v4 any more", key)
		}
	}
}

func TestChooseClientByMajorVersion(t *testing.T) {
	base := &v4{}
	for _, tc := range []struct {
		v    Version
		want string
	}{
		{Version{}, "v4"},
		{V(4, 8, 0), "v4"},
		{V(4, 14, 11), "v4"},
		{V(5, 0, 0), "v5"},
		{V(5, 2, 1), "v5"},
		// v4 refuses every other major itself
		{V(3, 13, 0), "v4"},
		{V(6, 0, 0), "v4"},
	} {
		switch cl := chooseClient(tc.v, base).(type) {
		case *v4:
			if tc.want != "v4" || cl != base {
				t.Errorf("%s: v4 %p, want %s on base %p", tc.v, cl, tc.want, base)
			}
		case *v5:
			if tc.want != "v5" || cl.base != base {
				t.Errorf("%s: v5 on %p, want %s on base %p", tc.v, cl.base, tc.want, base)
			}
		default:
			t.Errorf("%s: %T", tc.v, cl)
		}
	}
}

// The connection's client follows the version its last test stored,
// release candidates included.
func TestConnectionClientFollowsTheStoredVersion(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	c := connect(t, s, f)
	for version, want := range map[string]string{"": "*wazuh.v4", "4.14.11": "*wazuh.v4", "5.0.0": "*wazuh.v5", "5.0.0-rc2": "*wazuh.v5"} {
		c.Version = version
		cl, err := s.Client(c)
		if err != nil {
			t.Fatal(err)
		}
		if got := reflect.TypeOf(cl).String(); got != want {
			t.Errorf("version %q: %s, want %s", version, got, want)
		}
	}
}

// v5 signs in and reads the version through the API; every other call
// that can fail answers ErrNotInWazuh5, as a RequestError, and sends
// nothing. The methods are read from the interface, so a method added to
// Client later is checked too.
func TestV5AnswersOnlyWhatIsSafeToSay(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	f.handle = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.URL.Path == "/" {
			f.reply(w, recorded{Status: 200, Body: rootAnswering(t, "5.0.0")})
			return true
		}
		return false
	}
	c := connect(t, s, f)
	c.Version = "5.0.0"
	cl, err := s.Client(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cl.(*v5); !ok {
		t.Fatalf("%T, want *v5", cl)
	}
	if err := cl.Login(t.Context()); err != nil {
		t.Fatalf("login: %v", err)
	}
	info, err := cl.Info(t.Context())
	if err != nil || info.Version != V(5, 0, 0) || info.Cluster.Known {
		t.Fatalf("info: %+v %v", info, err)
	}
	v := V(5, 0, 0)
	if got, want := cl.Supported(v), "Wazuh 5.0.0 is not supported yet: NeoDesk works with Wazuh 4.x from 4.8.0 on."; got != want {
		t.Errorf("supported: %q, want %q", got, want)
	}
	if cl.Untested(v) != "" || cl.CanReload(v) || cl.DeviceStateAvailable(v, SyncVulnerabilities) {
		t.Error("v5 claims something of 4.x")
	}
	// The 4.x manager agent's row from before stays out of links
	if cl.ManagerAgent() != v4ManagerAgent {
		t.Errorf("manager agent %q", cl.ManagerAgent())
	}
	if ok, why := cl.PatternAvailable(IndexPattern{Pattern: "wazuh-alerts-*"}, v); ok || !strings.Contains(why, "Wazuh 5") {
		t.Errorf("pattern: %v %q", ok, why)
	}
	caps := cl.Capabilities(v)
	if len(caps) != len(v4Capabilities) {
		t.Errorf("%d capabilities, want %d", len(caps), len(v4Capabilities))
	}
	for _, cp := range caps {
		if cp.Available || cp.Reason == "" || !strings.Contains(cp.Reason, "Wazuh 5") {
			t.Errorf("capability %s: %+v", cp.ID, cp)
		}
	}
	if r := cl.Roles(v, ""); len(r.API.Permissions) != 0 || len(r.Indexer.Indices) != 0 {
		t.Errorf("roles: %+v", r)
	}

	f.mu.Lock()
	before := len(f.calls)
	f.mu.Unlock()
	safe := map[string]bool{"Login": true, "Info": true}
	errType := reflect.TypeFor[error]()
	ctxType := reflect.TypeFor[context.Context]()
	it := reflect.TypeFor[Client]()
	value := reflect.ValueOf(cl)
	checked := 0
	for i := range it.NumMethod() {
		m := it.Method(i)
		if safe[m.Name] || m.Type.NumOut() == 0 || m.Type.Out(m.Type.NumOut()-1) != errType {
			continue
		}
		args := make([]reflect.Value, m.Type.NumIn())
		for j := range args {
			if in := m.Type.In(j); in == ctxType {
				args[j] = reflect.ValueOf(t.Context())
			} else {
				args[j] = reflect.Zero(in)
			}
		}
		out := value.MethodByName(m.Name).Call(args)
		err, _ := out[len(out)-1].Interface().(error)
		var re *RequestError
		if !errors.Is(err, ErrNotInWazuh5) || !errors.As(err, &re) || !strings.Contains(err.Error(), "NeoDesk doesn't work with Wazuh 5 yet") {
			t.Errorf("%s: %v, want ErrNotInWazuh5 as a RequestError", m.Name, err)
		}
		checked++
	}
	if checked < 30 {
		t.Errorf("checked %d methods", checked)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if after := f.calls[before:]; len(after) != 0 {
		t.Errorf("v5 sent %v", after)
	}
}

// A manager that answers 5.0.0 ends the connection test with one failed
// stage, the version's "not supported yet"; nothing of 4.x is asked, the
// indexer stages are skipped, and the syncs afterwards say the same
// without a request to Wazuh.
func TestConnectionTestOnWazuh5(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	f.handle = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.URL.Path == "/" {
			f.reply(w, recorded{Status: 200, Body: rootAnswering(t, "5.0.0")})
			return true
		}
		return false
	}
	c := connect(t, s, f)
	if _, _, err := s.Update(t.Context(), c.ID, Input{Sync: syncAgents(true)}); err != nil {
		t.Fatal(err)
	}
	res, err := s.Test(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Version != "5.0.0" || len(res.Capabilities) != 0 {
		t.Errorf("result: ok %v version %q capabilities %d", res.OK, res.Version, len(res.Capabilities))
	}
	var failed []string
	for _, st := range res.Stages {
		if st.State == StateFailed {
			failed = append(failed, st.ID+": "+st.Message)
		}
	}
	if want := "api.version: Wazuh 5.0.0 is not supported yet: NeoDesk works with Wazuh 4.x from 4.8.0 on."; len(failed) != 1 || failed[0] != want {
		t.Errorf("failed stages %q, want only %q", failed, want)
	}
	stages := stagesOf(res)
	for _, id := range []string{StageIndexerLogin, StageIndexerHealth} {
		if st := stages[id]; st.State != StateSkipped || st.Message != "NeoDesk doesn't support this version of Wazuh." {
			t.Errorf("%s: %+v", id, st)
		}
	}
	for _, st := range res.Stages {
		if st.ID == StageAPIPermission || st.ID == StageIndexerIndex {
			t.Errorf("a 4.x stage on Wazuh 5: %+v", st)
		}
	}
	for _, key := range []string{"GET /cluster/status", "GET /security/users/me/policies", "GET /_plugins/_security/authinfo", "GET /_cluster/health"} {
		if n := f.count(key); n != 0 {
			t.Errorf("%s asked %d times", key, n)
		}
	}
	after, err := s.Connection(t.Context(), c.ID)
	if err != nil || after.Version != "5.0.0" || after.LastTestOK {
		t.Fatalf("kept: %+v %v", after, err)
	}

	sync, err := s.SyncAgentsNow(t.Context(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sync.Error, "NeoDesk doesn't work with Wazuh 5 yet") {
		t.Errorf("sync error %q", sync.Error)
	}
	if n := f.count("GET /agents"); n != 0 {
		t.Errorf("the sync read the agents through 4.x %d times", n)
	}
}

// rootAnswering is the recorded answer of GET / with another version.
func rootAnswering(t *testing.T, version string) []byte {
	t.Helper()
	var a struct {
		Data  map[string]any `json:"data"`
		Error int            `json:"error"`
	}
	if err := json.Unmarshal(load(t, "root").Body, &a); err != nil {
		t.Fatal(err)
	}
	a.Data["api_version"] = version
	out, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
