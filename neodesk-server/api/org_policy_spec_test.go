package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/openapi"
)

// The OpenAPI description names every setting each organization policy
// group takes, and none it refuses: OrgPolicy<Group> lists the keys of
// policySettings[group].
func TestOrgPolicySchemasMatchTheSettings(t *testing.T) {
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(openapi.Raw(), &spec); err != nil {
		t.Fatal(err)
	}
	for group, settings := range policySettings {
		name := "OrgPolicy" + strings.ToUpper(group[:1]) + group[1:]
		schema, ok := spec.Components.Schemas[name]
		if !ok {
			t.Errorf("the description has no %s", name)
			continue
		}
		var want, got []string
		for key := range settings {
			want = append(want, key)
		}
		for key := range schema.Properties {
			got = append(got, key)
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s lists %v, the server takes %v", name, got, want)
		}
	}
}
