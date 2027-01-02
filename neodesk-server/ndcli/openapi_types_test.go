package ndcli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/openapi"
)

// Every body flag sends the JSON type the route takes in the OpenAPI
// file: a list where the console wants a text of commas answers 400
// (#603).
func TestBodyFlagsSendTheTypeTheRouteTakes(t *testing.T) {
	tab, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(openapi.Raw(), &spec); err != nil {
		t.Fatal(err)
	}
	resolve := func(v any) map[string]any {
		s, _ := v.(map[string]any)
		for s != nil {
			ref, ok := s["$ref"].(string)
			if !ok {
				break
			}
			var o any = spec
			for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
				m, _ := o.(map[string]any)
				o = m[part]
			}
			s, _ = o.(map[string]any)
		}
		return s
	}
	var properties func(s map[string]any) map[string]map[string]any
	properties = func(s map[string]any) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, k := range []string{"allOf", "oneOf", "anyOf"} {
			subs, _ := s[k].([]any)
			for _, sub := range subs {
				for name, p := range properties(resolve(sub)) {
					out[name] = p
				}
			}
		}
		props, _ := s["properties"].(map[string]any)
		for name, p := range props {
			out[name] = resolve(p)
		}
		return out
	}
	jsonType := map[string]string{"string": "string", "int": "integer", "bool": "boolean", "list": "array"}
	paths, _ := spec["paths"].(map[string]any)
	checked := 0
	for _, c := range tab.Commands {
		method, path, ok := strings.Cut(c.Route, " ")
		if !ok {
			continue
		}
		item, _ := paths[path].(map[string]any)
		op, _ := item[strings.ToLower(method)].(map[string]any)
		body, _ := op["requestBody"].(map[string]any)
		content, _ := body["content"].(map[string]any)
		media, _ := content["application/json"].(map[string]any)
		props := properties(resolve(media["schema"]))
		for _, f := range c.Flags {
			want, known := jsonType[f.Type]
			if f.In != "body" || !known {
				continue
			}
			field := f.Field
			if field == "" {
				field = f.Name
			}
			p := props[field]
			if p == nil {
				continue
			}
			var types []string
			switch v := p["type"].(type) {
			case string:
				types = []string{v}
			case []any:
				for _, x := range v {
					if s, ok := x.(string); ok {
						types = append(types, s)
					}
				}
			}
			if len(types) == 0 {
				continue
			}
			checked++
			fits := false
			for _, ty := range types {
				if ty == want || (want == "integer" && ty == "number") {
					fits = true
				}
			}
			if !fits {
				t.Errorf("%s --%s sends %s (type %s), the route %s takes %s as %v", c.Name, f.Name, want, f.Type, c.Route, field, types)
			}
		}
	}
	if checked < 100 {
		t.Errorf("only %d body flags have a type in the OpenAPI file", checked)
	}
}
