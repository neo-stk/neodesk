package devicefields_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A field group's members are judged with every field, its filter is
// shown only as far as the viewer sees the fields, and only a viewer that
// sees every field sets it.
func TestFieldGroupFilter(t *testing.T) {
	each(t, func(t *testing.T, s *devicefields.Service, db *store.DB) {
		ctx := context.Background()
		orgs(t, db)
		customer := create(t, s, devicefields.Input{Key: new("customer"), Label: new("Customer"), Type: new("text")})
		price := create(t, s, devicefields.Input{Key: new("price"), Label: new("Price"), Type: new("number"), Restricted: new(true)})
		set(t, s, customer, "A1", "Initech")
		set(t, s, customer, "G1", "Initech")
		set(t, s, price, "A1", 500)
		set(t, s, price, "G1", 50)
		operator := &devicefields.Viewer{UserID: 3, AllOrgs: true}

		conds, ok, err := devicefields.GroupFilterInput([]any{"customer:eq:Initech", map[string]any{"key": "price", "op": "min", "value": 100.0}})
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		if _, err := s.CheckGroupFilter(ctx, operator, conds); devicefields.IsRefusal(err) == nil || devicefields.IsRefusal(err).Code != "unknown_field" {
			t.Fatalf("an operator sets a filter on a restricted field: %v", err)
		}
		if _, err := s.CheckGroupFilter(ctx, operator, nil); devicefields.IsRefusal(err) == nil || devicefields.IsRefusal(err).Code != "group_filter_required" {
			t.Fatalf("an empty filter: %v", err)
		}
		admin := &devicefields.Viewer{UserID: 1, AllOrgs: true, Restricted: true}
		text, err := s.CheckGroupFilter(ctx, admin, conds)
		if err != nil || text != "customer:eq:Initech\nprice:min:100" {
			t.Fatalf("stored filter %q %v", text, err)
		}
		// The members don't depend on who looks
		members, err := s.GroupMembers(ctx, text, []string{"A1", "A2", "G1", "G2"})
		if err != nil || !reflect.DeepEqual(members, []string{"A1"}) {
			t.Fatalf("members %v %v", members, err)
		}
		visible, hidden, err := s.FilterFor(ctx, operator, text)
		if err != nil || hidden != 1 || !reflect.DeepEqual(visible, []devicefields.Condition{{Key: "customer", Op: "eq", Value: "Initech"}}) {
			t.Fatalf("an operator sees %v, %d hidden, %v", visible, hidden, err)
		}
		visible, hidden, _ = s.FilterFor(ctx, admin, text)
		if hidden != 0 || len(visible) != 2 {
			t.Fatalf("an admin sees %v, %d hidden", visible, hidden)
		}
		// A field that is gone takes in no device
		if _, _, err := s.Delete(ctx, price.ID); err != nil {
			t.Fatal(err)
		}
		if members, err := s.GroupMembers(ctx, text, []string{"A1", "A2", "G1", "G2"}); err != nil || len(members) != 0 {
			t.Fatalf("members after the field went: %v %v", members, err)
		}
	})
}
