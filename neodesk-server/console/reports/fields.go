package reports

import (
	"context"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
)

// MaxFieldColumns is the most field columns a report shows.
const MaxFieldColumns = 20

// fieldPrefix starts the name of a field column in a device row: the
// column of the field "customer" is "field_customer", so a key never meets
// one of the row's own columns.
const fieldPrefix = "field_"

// DeviceFields are the device fields a device report shows: columns picked
// by key and a field the devices are grouped by. The routes pick them from
// the fields the account sees.
type DeviceFields struct {
	// Columns are the keys of the field columns, in order, each once.
	Columns []string
	// GroupBy is the key the devices are grouped by, "" for none.
	GroupBy string
	// Fields are the definitions of those keys the account sees: fields
	// of different organizations can share a key, a device has a value of
	// one of them at most.
	Fields []*devicefields.Field
	// Service reads the values.
	Service *devicefields.Service
}

// TakesDeviceFields reports whether a report type lists devices and so
// can show device fields: the device report (its device list) and the
// security report (its banned devices).
func TakesDeviceFields(typ string) bool { return typ == "devices" || typ == "security" }

// active reports whether the report shows any field.
func (d *DeviceFields) active() bool {
	return d != nil && d.Service != nil && (len(d.Columns) > 0 || d.GroupBy != "")
}

// keys are the field columns of a row: the field the devices are grouped
// by first when it is no picked column, then the picked ones.
func (d *DeviceFields) keys() []string {
	out := make([]string, 0, len(d.Columns)+1)
	if d.GroupBy != "" && !slices.Contains(d.Columns, d.GroupBy) {
		out = append(out, d.GroupBy)
	}
	return append(out, d.Columns...)
}

// describe is the list of the field columns for the answer: key, label
// and type of each, from the first field of the key, the member of a row
// that holds it (column) and whether the devices are grouped by it.
func (d *DeviceFields) describe() []any {
	out := []any{}
	for _, key := range d.keys() {
		f := devicefields.ByKey(d.Fields, key)
		if f == nil {
			continue
		}
		out = append(out, goapi.NewObject("key", f.Key, "label", f.Label, "type", f.Type, "column", fieldPrefix+f.Key, "group", key == d.GroupBy))
	}
	return out
}

// jsonValue is a field value as a report's JSON carries it.
func jsonValue(c devicefields.Cell, found bool) any {
	if !found {
		return nil
	}
	switch v := c.Field.Value(c.Stored).(type) {
	case []string:
		list := make([]any, len(v))
		for i, s := range v {
			list[i] = s
		}
		return list
	default:
		return v
	}
}

// textValue is a field value as a report's CSV carries it; nil for none.
func textValue(c devicefields.Cell, found bool) any {
	if !found {
		return nil
	}
	return c.Field.Text(c.Stored)
}

// groupKey is how the devices of a group sort: by number for a number
// field, else by text in any letter case; the group without a value last.
type groupKey struct {
	text  string
	num   float64
	isNum bool
}

func groupKeyOf(c devicefields.Cell, found bool) groupKey {
	if !found {
		return groupKey{}
	}
	k := groupKey{text: c.Field.Text(c.Stored)}
	if c.Field.Type == devicefields.TypeNumber {
		if n, err := strconv.ParseFloat(c.Stored, 64); err == nil {
			k.num, k.isNum = n, true
		}
	}
	return k
}

func (a groupKey) less(b groupKey) bool {
	if (a.text == "") != (b.text == "") {
		return b.text == ""
	}
	if a.isNum && b.isNum && a.num != b.num {
		return a.num < b.num
	}
	if la, lb := strings.ToLower(a.text), strings.ToLower(b.text); la != lb {
		return la < lb
	}
	return a.text < b.text
}

// fieldRows are rows of devices with their field columns, JSON and text.
type fieldRows struct {
	json, text []*goapi.Object
	// groups are the group keys of the rows when grouped.
	groups []groupKey
}

// withFields adds the field columns to the rows of devices (ids, in the
// same order) and, when the devices are grouped, sorts them by the group
// field's value, keeping their order within a group. The rows given stay
// as they are.
func (d *DeviceFields) withFields(ctx context.Context, rows []*goapi.Object, ids []string) (fieldRows, error) {
	cells, err := d.Service.Cells(ctx, d.Fields, ids)
	if err != nil {
		return fieldRows{}, err
	}
	keys := d.keys()
	out := fieldRows{json: make([]*goapi.Object, len(rows)), text: make([]*goapi.Object, len(rows))}
	for i, row := range rows {
		j, t := row.Clone(), row.Clone()
		for _, key := range keys {
			c, found := cells[ids[i]][key]
			j.Set(fieldPrefix+key, jsonValue(c, found))
			t.Set(fieldPrefix+key, textValue(c, found))
		}
		out.json[i], out.text[i] = j, t
	}
	if d.GroupBy == "" {
		return out, nil
	}
	out.groups = make([]groupKey, len(rows))
	for i := range rows {
		c, found := cells[ids[i]][d.GroupBy]
		out.groups[i] = groupKeyOf(c, found)
	}
	order := make([]int, len(rows))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return out.groups[order[a]].less(out.groups[order[b]]) })
	sorted := fieldRows{json: make([]*goapi.Object, len(rows)), text: make([]*goapi.Object, len(rows)), groups: make([]groupKey, len(rows))}
	for to, from := range order {
		sorted.json[to], sorted.text[to], sorted.groups[to] = out.json[from], out.text[from], out.groups[from]
	}
	return sorted, nil
}

// list is the rows as a report's list.
func list(rows []*goapi.Object) []any {
	out := make([]any, len(rows))
	for i, row := range rows {
		out[i] = row
	}
	return out
}

// deviceFieldsOf adds to the device report its device list with the field
// columns, the columns' description and, when grouped, the groups: the
// group field's text value (null for the devices without one) with how
// many devices are in it, online, offline and banned.
func (e *Engine) deviceFieldsOf(ctx context.Context, d *DeviceFields, peers []peer, data *goapi.Object) (map[string][]any, error) {
	rows := make([]*goapi.Object, len(peers))
	ids := make([]string, len(peers))
	for i, p := range peers {
		ids[i] = e.clock.String(p.id)
		rows[i] = goapi.NewObject("id", p.id, "hostname", p.hostname, "platform", p.platform, "online", p.online, "banned", p.banned)
	}
	r, err := d.withFields(ctx, rows, ids)
	if err != nil {
		return nil, err
	}
	data.Set("device_fields", d.describe())
	data.Set("devices", list(r.json))
	text := map[string][]any{"devices": list(r.text)}
	if d.GroupBy == "" {
		return text, nil
	}
	groups := []any{}
	var current *goapi.Object
	for i, row := range r.json {
		if current == nil || r.groups[i].text != r.groups[i-1].text {
			var value any
			if t := r.groups[i].text; t != "" {
				value = t
			}
			current = goapi.NewObject("value", value, "devices", 0.0, "online", 0.0, "offline", 0.0, "banned", 0.0)
			groups = append(groups, current)
		}
		current.Set("devices", current.Get("devices").(float64)+1)
		if row.Get("online") == true {
			current.Set("online", current.Get("online").(float64)+1)
		} else {
			current.Set("offline", current.Get("offline").(float64)+1)
		}
		if row.Get("banned") == true {
			current.Set("banned", current.Get("banned").(float64)+1)
		}
	}
	data.Set("groups", groups)
	text["groups"] = groups
	return text, nil
}
