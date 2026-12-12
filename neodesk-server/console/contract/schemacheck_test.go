package contract

// The answers of the goldens against openapi.json: every member of a
// recorded 2xx answer of an operation openapi.json describes is a property
// of that operation's response schema, at every depth. A member the schema
// doesn't name is a field the description lost track of (a rename it
// missed, a field it never had), which the unit guard can't see when its
// name is generic (size). There is no list of exceptions: every operation
// is described in full (#724).

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type openAPI struct {
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas map[string]json.RawMessage `json:"schemas"`
	} `json:"components"`
}

// operation is a path of openapi.json as a pattern, with its responses.
type operation struct {
	method, path string
	pattern      *regexp.Regexp
	responses    map[string]json.RawMessage
}

func loadOperations(t *testing.T, raw []byte) (*openAPI, []operation) {
	t.Helper()
	var spec openAPI
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	param := regexp.MustCompile(`\\\{[^/]+?\\\}`)
	var ops []operation
	for path, item := range spec.Paths {
		if !strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, "/ws/") {
			// the server API's paths: no golden records them
			continue
		}
		pattern := regexp.MustCompile("^" + param.ReplaceAllString(regexp.QuoteMeta(path), `[^/]+`) + "$")
		for method, rawOp := range item {
			var op struct {
				Responses map[string]json.RawMessage `json:"responses"`
			}
			if json.Unmarshal(rawOp, &op) != nil || op.Responses == nil {
				continue
			}
			ops = append(ops, operation{method: strings.ToUpper(method), path: path, pattern: pattern, responses: op.Responses})
		}
	}
	// a path without parameters before one with them
	sort.Slice(ops, func(i, j int) bool {
		return strings.Count(ops[i].path, "{") < strings.Count(ops[j].path, "{")
	})
	return &spec, ops
}

// schemaOf is the JSON schema of an answer of status, nil when openapi.json
// gives none.
func (op operation) schemaOf(spec *openAPI, status int) map[string]any {
	for _, key := range []string{strconv.Itoa(status), fmt.Sprintf("%dXX", status/100), "default"} {
		raw, ok := op.responses[key]
		if !ok {
			continue
		}
		var resp map[string]any
		if json.Unmarshal(raw, &resp) != nil {
			return nil
		}
		resp = resolve(spec, resp)
		content, _ := resp["content"].(map[string]any)
		for media, v := range content {
			if !strings.Contains(media, "json") {
				continue
			}
			m, _ := v.(map[string]any)
			s, _ := m["schema"].(map[string]any)
			return s
		}
		return nil
	}
	return nil
}

func resolve(spec *openAPI, s map[string]any) map[string]any {
	for i := 0; i < 20; i++ {
		ref, ok := s["$ref"].(string)
		if !ok {
			return s
		}
		var next map[string]any
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		if raw, ok := spec.Components.Schemas[name]; ok && json.Unmarshal(raw, &next) == nil {
			s = next
			continue
		}
		var responses map[string]map[string]json.RawMessage
		_ = responses
		return map[string]any{}
	}
	return s
}

// shapes are the schemas a value may follow: the schema itself and every
// alternative of its allOf, oneOf and anyOf, resolved.
func shapes(spec *openAPI, s map[string]any) []map[string]any {
	if s == nil {
		return nil
	}
	s = resolve(spec, s)
	out := []map[string]any{s}
	for _, key := range []string{"allOf", "oneOf", "anyOf"} {
		list, _ := s[key].([]any)
		for _, e := range list {
			if m, ok := e.(map[string]any); ok {
				out = append(out, shapes(spec, m)...)
			}
		}
	}
	return out
}

// memberProblems lists the members of value that schema doesn't name, by
// their path.
func memberProblems(spec *openAPI, schema map[string]any, value any, where string) []string {
	all := shapes(spec, schema)
	if len(all) == 0 {
		return nil
	}
	switch v := value.(type) {
	case map[string]any:
		// a member several alternatives name may follow any of them
		props := map[string][]map[string]any{}
		open := false
		var extra []map[string]any
		named := false
		for _, s := range all {
			if p, ok := s["properties"].(map[string]any); ok {
				named = true
				for name, ps := range p {
					if m, ok := ps.(map[string]any); ok {
						props[name] = append(props[name], m)
					}
				}
			}
			switch ap := s["additionalProperties"].(type) {
			case bool:
				open = open || ap
			case map[string]any:
				open = true
				extra = append(extra, ap)
			}
			if _, ok := s["patternProperties"]; ok {
				open = true
			}
		}
		if !named {
			// an object the schema doesn't describe member by member
			return nil
		}
		var problems []string
		names := make([]string, 0, len(v))
		for name := range v {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			path := where + "." + name
			if alternatives, ok := props[name]; ok {
				problems = append(problems, firstFit(spec, alternatives, v[name], path)...)
				continue
			}
			if open {
				for _, e := range extra {
					problems = append(problems, memberProblems(spec, e, v[name], path)...)
				}
				continue
			}
			problems = append(problems, path)
		}
		return problems
	case []any:
		var items []map[string]any
		for _, s := range all {
			if m, ok := s["items"].(map[string]any); ok {
				items = append(items, m)
			}
		}
		if len(items) == 0 {
			return nil
		}
		var problems []string
		for i, e := range v {
			problems = append(problems, firstFit(spec, items, e, fmt.Sprintf("%s[%d]", where, i))...)
		}
		return problems
	}
	return nil
}

// firstFit is no problem when value follows one of the schemas, else the
// problems against the first.
func firstFit(spec *openAPI, schemas []map[string]any, value any, where string) []string {
	var first []string
	for i, s := range schemas {
		problems := memberProblems(spec, s, value, where)
		if len(problems) == 0 {
			return nil
		}
		if i == 0 {
			first = problems
		}
	}
	return first
}

// leftOutRoute is a route the description leaves out on purpose
// (ndcli/commands.json "excluded"), as a pattern.
type leftOutRoute struct {
	method  string
	pattern *regexp.Regexp
	params  int
}

// leftOutRoutes reads the routes of commands.json's "excluded" list.
func leftOutRoutes(t *testing.T, raw []byte) []leftOutRoute {
	t.Helper()
	var commands struct {
		Excluded []struct {
			Route string `json:"route"`
		} `json:"excluded"`
	}
	if err := json.Unmarshal(raw, &commands); err != nil {
		t.Fatal(err)
	}
	param := regexp.MustCompile(`\\\{[^/]+?\\\}`)
	var out []leftOutRoute
	for _, e := range commands.Excluded {
		method, path, ok := strings.Cut(e.Route, " ")
		if !ok {
			continue
		}
		out = append(out, leftOutRoute{method: method, params: strings.Count(path, "{"),
			pattern: regexp.MustCompile("^" + param.ReplaceAllString(regexp.QuoteMeta(path), `[^/]+`) + "$")})
	}
	return out
}

// schemaProblems checks every 2xx JSON answer of the goldens in dir against
// the operations of the spec. A request a left-out route takes more
// literally than the operation that matches it (GET /api/tickets/nd, not
// GET /api/tickets/{id}) is that route's, and not checked.
func schemaProblems(t *testing.T, dir string, rawSpec []byte, leftOut []leftOutRoute) []string {
	t.Helper()
	spec, ops := loadOperations(t, rawSpec)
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
				Method, Path string
			} `json:"request"`
			Answers []struct {
				Status int `json:"status"`
				Body   struct {
					Kind string `json:"kind"`
					JSON any    `json:"json"`
				} `json:"body"`
			} `json:"answers"`
		}
		if json.Unmarshal(raw, &g) != nil {
			return nil
		}
		method := strings.ToUpper(g.Request.Method)
		if method == "" {
			method = "GET"
		}
		urlPath, _, _ := strings.Cut(g.Request.Path, "?")
		var op *operation
		for i := range ops {
			if ops[i].method == method && ops[i].pattern.MatchString(urlPath) {
				op = &ops[i]
				break
			}
		}
		if op == nil {
			return nil
		}
		for _, l := range leftOut {
			if (l.method == method || l.method == "ALL") && l.params < strings.Count(op.path, "{") && l.pattern.MatchString(urlPath) {
				return nil
			}
		}
		key := op.method + " " + op.path
		rel, _ := filepath.Rel(dir, path)
		seen := map[string]bool{}
		for _, a := range g.Answers {
			if a.Status < 200 || a.Status > 299 || a.Body.Kind != "json" {
				continue
			}
			for _, p := range memberProblems(spec, op.schemaOf(spec, a.Status), a.Body.JSON, "") {
				line := fmt.Sprintf("%s (%s): %s is not in the schema of %d", rel, key, strings.TrimPrefix(p, "."), a.Status)
				if !seen[line] {
					seen[line] = true
					problems = append(problems, line)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(problems)
	return problems
}

func TestGoldenAnswersFollowTheirSchema(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "openapi", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	commands, err := os.ReadFile(filepath.Join("..", "..", "ndcli", "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	problems := schemaProblems(t, filepath.Join("testdata", "golden"), raw, leftOutRoutes(t, commands))
	// The contract stack cannot record imported alerts without a Wazuh.
	dir := filepath.Join("..", "routes", "wazuh", "testdata", "answers")
	problems = append(problems, schemaProblems(t, dir, raw, nil)...)
	if len(problems) > 0 {
		t.Errorf("%d answers have members openapi.json doesn't describe:\n  %s", len(problems), strings.Join(problems, "\n  "))
	}
	t.Run("login options without a sign-in method", func(t *testing.T) {
		// The console forwards this answer unchanged. OpenAPI describes it
		// on the server API's /login-options path.
		file := filepath.Join("..", "routes", "devicelogin", "testdata", "answers", "login-options-unavailable.json")
		golden, err := LoadGolden(file)
		if err != nil {
			t.Fatal(err)
		}
		answer, ok := golden.For("signed-out")
		if !ok {
			t.Fatal("login options golden is missing the signed-out answer")
		}
		var body map[string]any
		if err := json.Unmarshal(answer.Body.JSON, &body); err != nil {
			t.Fatal(err)
		}
		var spec openAPI
		if err := json.Unmarshal(raw, &spec); err != nil {
			t.Fatal(err)
		}
		var get struct {
			Responses map[string]json.RawMessage `json:"responses"`
		}
		if err := json.Unmarshal(spec.Paths["/login-options"]["get"], &get); err != nil {
			t.Fatal(err)
		}
		op := operation{responses: get.Responses}
		for _, shape := range shapes(&spec, op.schemaOf(&spec, answer.Status)) {
			if shape["type"] == "object" {
				if problems := memberProblems(&spec, shape, body, ""); len(problems) > 0 {
					t.Errorf("login options answer has members openapi.json doesn't describe: %v", problems)
				}
				return
			}
		}
		t.Fatal("openapi.json is missing the login options object response")
	})
}

// TestSchemaCheckFindsAnUndescribedMember: an answer with a member the
// schema doesn't name fails, one that follows it passes, and a schema
// with additionalProperties takes any member.
func TestSchemaCheckFindsAnUndescribedMember(t *testing.T) {
	spec := []byte(`{"paths":{"/api/x/{id}":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{
		"type":"object","properties":{"size_bytes":{"type":"integer"},"rows":{"type":"array","items":{"$ref":"#/components/schemas/Row"}},
		"extra":{"type":"object","additionalProperties":true}}}}}}}}}},
		"components":{"schemas":{"Row":{"type":"object","properties":{"name":{"type":"string"}}}}}}`)
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"request":{"method":"GET","path":"/api/x/7"},"answers":[{"status":200,"body":{"kind":"json","json":`+body+`}}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("good.json", `{"size_bytes":1,"rows":[{"name":"a"}],"extra":{"anything":1}}`)
	if got := schemaProblems(t, dir, spec, nil); len(got) != 0 {
		t.Fatalf("a good answer: %v", got)
	}
	write("bad.json", `{"size":"1 MB","rows":[{"name":"a","count":2}]}`)
	got := schemaProblems(t, dir, spec, nil)
	if len(got) != 2 || !strings.Contains(got[0], "rows[0].count") || !strings.Contains(got[1], ": size is not") {
		t.Errorf("problems %v, want rows[0].count and size", got)
	}
}

// A member two alternatives of a oneOf name may follow either, and a
// request a route left out of the description takes more literally than
// the operation (GET /api/x/nd against /api/x/{id}) is not checked.
func TestSchemaCheckTakesAlternativesAndLeftOutRoutes(t *testing.T) {
	spec := []byte(`{"paths":{"/api/x/{id}":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{
		"type":"object","properties":{"data":{"oneOf":[
			{"type":"object","properties":{"groups":{"type":"array","items":{"type":"object","properties":{"guid":{"type":"string"}}}}}},
			{"type":"object","properties":{"groups":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"}}}},"host":{"type":"string"}}}]}}}}}}}}}}}`)
	dir := t.TempDir()
	write := func(name, path, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"request":{"method":"GET","path":"`+path+`"},"answers":[{"status":200,"body":{"kind":"json","json":`+body+`}}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("device.json", "/api/x/7", `{"data":{"groups":[{"guid":"g"}]}}`)
	write("target.json", "/api/x/rt_1", `{"data":{"groups":[{"name":"g"}],"host":"h"}}`)
	if got := schemaProblems(t, dir, spec, nil); len(got) != 0 {
		t.Fatalf("answers that follow one alternative each: %v", got)
	}
	write("left-out.json", "/api/x/nd", `{"tickets":[],"total":0}`)
	if got := schemaProblems(t, dir, spec, nil); len(got) != 2 {
		t.Fatalf("without the left-out route: %v, want tickets and total", got)
	}
	leftOut := leftOutRoutes(t, []byte(`{"excluded":[{"route":"GET /api/x/nd","reason":"devices"}]}`))
	if got := schemaProblems(t, dir, spec, leftOut); len(got) != 0 {
		t.Fatalf("with GET /api/x/nd left out: %v", got)
	}
	write("other.json", "/api/x/8", `{"data":{"guid":"g"}}`)
	if got := schemaProblems(t, dir, spec, leftOut); len(got) != 1 || !strings.Contains(got[0], "data.guid") {
		t.Errorf("a member neither alternative names: %v", got)
	}
}
