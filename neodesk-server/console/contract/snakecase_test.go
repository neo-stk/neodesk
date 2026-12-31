package contract

// Every member of the API is snake_case since 4.0.0
// (docs/api-renames-4.0.0.md): no request or answer member and no query
// parameter of an operation in openapi.json, and no member of a recorded
// request or answer in the goldens, is camelCase. Only the routes of
// keptRoutes keep their names, because a protocol we don't own fixes them.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// keptRoutes are the routes whose names a protocol we don't own fixes, by
// the path prefixes of their routes (a prefix takes the path itself and
// every path below it), with why.
var keptRoutes = map[string][]string{
	"RustDesk client protocol (the desktop clients sign in and sync with it)": {"/api/login", "/login", "/ab", "/devices", "/users", "/peers"},
	"SCIM 2.0 (RFC 7643, RFC 7644)":                                           {"/scim/v2"},
	"OpenAPI's own names (externalDocs, the security schemes)":                {"/api/openapi.json"},
}

// notMembers are camelCase keys the goldens hold that are no member of the
// API: a case sends them as data.
var notMembers = map[string]string{
	"toString": "a value that can't become text (cases phase4-5/profile-save-*-that-cannot-be-text)",
}

var camelCase = regexp.MustCompile(`^[a-z][a-z0-9]*[A-Z][A-Za-z0-9]*$`)

func inGroups(path string, groups map[string][]string) bool {
	// the console takes other spellings of a route (/API/Stats/)
	path = strings.ToLower(path)
	for _, prefixes := range groups {
		for _, p := range prefixes {
			if path == p || strings.HasPrefix(path, p+"/") || strings.HasPrefix(path, p+"?") {
				return true
			}
		}
	}
	return false
}

// camelKeys adds the camelCase keys of a JSON value, at every depth, with
// where they are.
func camelKeys(v any, where string, out map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if camelCase.MatchString(k) && notMembers[k] == "" {
				out[where+"."+k] = true
			}
			camelKeys(e, where+"."+k, out)
		}
	case []any:
		for _, e := range x {
			camelKeys(e, where+"[]", out)
		}
	}
}

// specCamelMembers lists the camelCase properties and query parameters of
// the operations of the groups in openapi.json, following $refs.
func specCamelMembers(t *testing.T, raw []byte, kept map[string][]string) []string {
	t.Helper()
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	resolve := func(ref string) any {
		var node any = spec
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			m, _ := node.(map[string]any)
			node = m[part]
		}
		return node
	}
	var walk func(v any, where string, seen map[string]bool, out map[string]bool)
	walk = func(v any, where string, seen map[string]bool, out map[string]bool) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok {
				if seen[ref] {
					return
				}
				next := map[string]bool{ref: true}
				for k := range seen {
					next[k] = true
				}
				walk(resolve(ref), where, next, out)
				return
			}
			if props, ok := x["properties"].(map[string]any); ok {
				for name, p := range props {
					if camelCase.MatchString(name) {
						out[where+"."+name] = true
					}
					walk(p, where+"."+name, seen, out)
				}
			}
			if in, _ := x["in"].(string); in != "" && in != "path" {
				if name, _ := x["name"].(string); camelCase.MatchString(name) {
					out["("+in+") "+name] = true
				}
			}
			for k, e := range x {
				if k != "properties" {
					walk(e, where, seen, out)
				}
			}
		case []any:
			for _, e := range x {
				walk(e, where, seen, out)
			}
		}
	}
	paths, _ := spec["paths"].(map[string]any)
	var problems []string
	for path, item := range paths {
		if inGroups(path, kept) {
			continue
		}
		ops, _ := item.(map[string]any)
		for method, op := range ops {
			found := map[string]bool{}
			walk(op, "", map[string]bool{}, found)
			for k := range found {
				problems = append(problems, fmt.Sprintf("openapi.json %s %s: %s", strings.ToUpper(method), path, strings.TrimPrefix(k, ".")))
			}
		}
	}
	return problems
}

// goldenCamelMembers lists the camelCase members of the recorded requests
// and answers of the groups in the goldens under dir.
func goldenCamelMembers(t *testing.T, dir string, kept map[string][]string) []string {
	t.Helper()
	var problems []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".json") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var g struct {
			Request struct {
				Method string `json:"method"`
				Path   string `json:"path"`
				Query  any    `json:"query"`
				Body   any    `json:"body"`
			} `json:"request"`
			Answers []struct {
				Body struct {
					JSON any `json:"json"`
				} `json:"body"`
			} `json:"answers"`
		}
		if json.Unmarshal(raw, &g) != nil || g.Request.Path == "" || inGroups(g.Request.Path, kept) {
			return nil
		}
		found := map[string]bool{}
		camelKeys(g.Request.Body, "request", found)
		camelKeys(g.Request.Query, "query", found)
		if _, query, ok := strings.Cut(g.Request.Path, "?"); ok {
			if values, err := url.ParseQuery(query); err == nil {
				for name := range values {
					if camelCase.MatchString(strings.TrimSuffix(name, "[]")) {
						found["query."+name] = true
					}
				}
			}
		}
		for _, a := range g.Answers {
			camelKeys(a.Body.JSON, "answer", found)
		}
		rel, _ := filepath.Rel(dir, path)
		for k := range found {
			problems = append(problems, fmt.Sprintf("%s (%s %s): %s", rel, g.Request.Method, g.Request.Path, k))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return problems
}

func TestAPIMembersAreSnakeCase(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "openapi", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	problems := append(specCamelMembers(t, raw, keptRoutes), goldenCamelMembers(t, filepath.Join("testdata", "golden"), keptRoutes)...)
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Errorf("%d camelCase members (rename them, or keep a route a protocol we don't own fixes in keptRoutes):\n  %s", len(problems), strings.Join(problems, "\n  "))
	}
}

// TestSnakeCaseCheckFindsCamelCase: a camelCase member of an operation,
// query parameter or golden fails; one of a kept route, a path parameter
// and a data key with a space (an OS version counted in a report) don't.
func TestSnakeCaseCheckFindsCamelCase(t *testing.T) {
	kept := map[string][]string{"a protocol": {"/api/xy"}}
	spec := []byte(`{"paths":{
		"/api/x/{xId}":{"get":{"parameters":[{"name":"xId","in":"path"},{"name":"sortBy","in":"query"}],
			"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/X"}}}}}}},
		"/api/xy":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/X"}}}}}}}},
		"components":{"schemas":{"X":{"type":"object","properties":{"size_bytes":{"type":"integer"},"rows":{"type":"array","items":{"type":"object","properties":{"createdAt":{"type":"string"}}}}}}}}}`)
	got := specCamelMembers(t, spec, kept)
	sort.Strings(got)
	want := []string{"openapi.json GET /api/x/{xId}: (query) sortBy", "openapi.json GET /api/x/{xId}: rows.createdAt"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("spec: %q, want %q", got, want)
	}
	dir := t.TempDir()
	write := func(name, golden string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(golden), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("in.json", `{"request":{"method":"POST","path":"/api/x/7","body":{"folderIds":[1],"note":{"toString":1}}},"answers":[{"body":{"json":{"data":[{"lastSeen":1,"ok":true}],"counts":{"macOS 14.6":2}}}}]}`)
	write("out.json", `{"request":{"method":"GET","path":"/api/xy"},"answers":[{"body":{"json":{"lastSeen":1}}}]}`)
	write("query.json", `{"request":{"method":"GET","path":"/api/x?sortBy=id&status=1"},"answers":[]}`)
	got = goldenCamelMembers(t, dir, kept)
	sort.Strings(got)
	want = []string{"in.json (POST /api/x/7): answer.data[].lastSeen", "in.json (POST /api/x/7): request.folderIds", "query.json (GET /api/x?sortBy=id&status=1): query.sortBy"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("goldens: %q, want %q", got, want)
	}
}
