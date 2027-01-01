// Package dashboards generates the saved objects for NeoDesk's event dashboards
// in OpenSearch Dashboards. The Wazuh alert index pattern is a dependency of
// the objects, owned by the site.
package dashboards

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/encode"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/sets"
)

const (
	indexPattern = "wazuh-alerts-*"
	indexRef     = "kibanaSavedObjectMeta.searchSourceJSON.index"
	panelVersion = "2.19.6" // Oldest supported OpenSearch Dashboards panel format.
)

// Earlier versions shipped these recent-event panels as saved searches.
// The current visualizations reuse their IDs under a different object type.
const retiredObjects = `search/neodesk-account-role-changes
search/neodesk-access-changes
search/neodesk-high-level-audit
search/neodesk-latest-events
search/neodesk-latest-failed-fleet-runs
search/neodesk-latest-session-alarms
search/neodesk-latest-session-refusals
search/neodesk-latest-session-transfers
search/neodesk-latest-sessions
search/neodesk-security-device-token-refusals
search/neodesk-security-relay-node-reports
search/neodesk-security-suppression-summaries
search/neodesk-security-waiting-join-requests
`

type object struct {
	Type             string            `json:"type"`
	ID               string            `json:"id"`
	Attributes       map[string]any    `json:"attributes"`
	References       []reference       `json:"references"`
	MigrationVersion map[string]string `json:"migrationVersion"`
}

type reference struct {
	Name string `json:"name"`
	Type string `json:"type"`
	ID   string `json:"id"`
}

type properties map[string]any

type fields struct {
	metadata  map[string]string
	catalogue map[string]catalogue.Field
	values    map[string]map[string]bool
	// mapped holds the alert fields that are in the index mapping, and so
	// in Wazuh's saved index pattern, once any NeoDesk alert is indexed.
	mapped map[string]bool
}

// alwaysWritten runs the encoder on an event of every type with no data,
// no organization, no device and a server that has only its instance ID
// (no name, console address or version), and returns the fields every
// line has. Those are in the mapping from the first NeoDesk alert on,
// whatever event it is.
func alwaysWritten() map[string]bool {
	var common map[string]bool
	encoded := 0
	at := httpx.Time{Time: time.Date(2026, 12, 5, 10, 15, 0, 0, time.UTC)}
	for _, row := range catalogue.Rows() {
		if row.Kind != catalogue.Event || row.Type == "" {
			continue
		}
		ev := integrations.Event{ID: "0193a5b0-7e1c-7000-8000-000000000001", Type: integrations.Type(row.Key), OccurredAt: at}
		line, err := encode.Encode(ev, encode.Input{Server: encode.Server{Instance: "nd-1"}})
		if err != nil {
			continue // a type that needs data of its own
		}
		var event map[string]any
		if err := json.Unmarshal(line, &event); err != nil {
			panic(err)
		}
		fields := map[string]bool{}
		var walk func(prefix string, v any)
		walk = func(prefix string, v any) {
			if object, ok := v.(map[string]any); ok {
				for key, child := range object {
					walk(strings.TrimPrefix(prefix+"."+key, "."), child)
				}
				return
			}
			fields[prefix] = true
		}
		walk("", event)
		if common == nil {
			common = fields
		}
		for name := range common {
			if !fields[name] {
				delete(common, name)
			}
		}
		encoded++
	}
	// Each type that encodes narrows the set; a handful would leave
	// type-specific fields in it.
	if encoded < 20 {
		panic(fmt.Sprintf("dashboards: only %d event types encode without data", encoded))
	}
	return common
}

func panelFields() fields {
	f := fields{
		metadata: map[string]string{timestamp: "date", ruleGroup: "keyword", ruleID: "keyword", ruleDescription: "keyword", ruleLevel: "number",
			alertID: "keyword", agentName: "keyword"},
		catalogue: make(map[string]catalogue.Field),
		values:    map[string]map[string]bool{eventType: {}, category: {}, action: {}},
		mapped:    make(map[string]bool),
	}
	for name := range f.metadata {
		f.mapped[name] = true
	}
	for name := range alwaysWritten() {
		f.mapped["data."+name] = true
	}
	for _, field := range catalogue.Fields() {
		f.catalogue[field.Path] = field
		if len(field.Values) != 0 {
			allowed := sets.Of(field.Values...)
			f.values[field.Path] = allowed
		}
	}
	for _, row := range catalogue.Rows() {
		if row.Type != "" {
			f.values[eventType][row.Type] = true
		}
		f.values[category][string(row.Category)] = true
		if row.Kind == catalogue.AuditAction {
			f.values[action][row.Key] = true
		}
	}
	return f
}

// require turns catalogue paths into alert paths. Wazuh 4.x writes decoded
// strings and numbers as keyword fields, including durations.

func (f fields) require(path string, allowed ...string) (string, error) {
	name := path
	kind, ok := f.metadata[path]
	if !ok {
		field, found := f.catalogue[path]
		if !found {
			return "", fmt.Errorf("unknown field %q", path)
		}
		switch field.Type {
		case catalogue.String, catalogue.Number:
			kind, name = "keyword", "data."+path
		default:
			return "", fmt.Errorf("unsupported catalogue type %s for %q", field.Type, path)
		}
	}
	for _, want := range allowed {
		if kind == want {
			return name, nil
		}
	}
	return "", fmt.Errorf("field %q has type %s, expected %v", path, kind, allowed)
}

// aggregatable returns the alert field of a path that a standard
// visualization can aggregate on: one that is never missing from the
// saved index pattern.
func (f fields) aggregatable(path string, allowed ...string) (string, error) {
	name, err := f.require(path, allowed...)
	if err == nil && !f.mapped[name] {
		err = fmt.Errorf("field %q is missing from the index pattern until Wazuh indexes an alert that carries it; use a Vega table", name)
	}
	return name, err
}

// lucene quotes a value for a Lucene query. A Lucene query on a field the
// index pattern lacks matches nothing, where KQL can match other fields.
func lucene(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
}

func (f fields) clause(c condition) (properties, error) {
	switch c.kind {
	case "terms":
		if len(c.values) == 0 {
			return nil, fmt.Errorf("filter for %q has no values", c.field)
		}
		if allowed, tracked := f.values[c.field]; tracked {
			for _, value := range c.values {
				if !allowed[value] {
					return nil, fmt.Errorf("unknown catalogue filter value %q for %q", value, c.field)
				}
			}
		}
		field, err := f.require(c.field, "keyword")
		return properties{"terms": properties{field: c.values}}, err
	case "exists", "missing":
		field, err := f.require(c.field, "keyword", "number", "date")
		clause := properties{"exists": properties{"field": field}}
		if c.kind == "missing" {
			return properties{"bool": properties{"must_not": []properties{clause}}}, err
		}
		return clause, err
	case "range":
		field, err := f.require(c.field, "number")
		return properties{"range": properties{field: properties{"gte": c.minimum}}}, err
	case "and", "or":
		var clauses []properties
		for _, child := range c.children {
			clause, err := f.clause(child)
			if err != nil {
				return nil, err
			}
			clauses = append(clauses, clause)
		}
		if c.kind == "or" {
			return properties{"bool": properties{"should": clauses, "minimum_should_match": 1}}, nil
		}
		return properties{"bool": properties{"filter": clauses}}, nil
	}
	return nil, fmt.Errorf("unsupported filter %q", c.kind)
}

func (f fields) visualization(p panel) (properties, error) {
	kind := "table"
	if p.buckets[0].kind == "date_histogram" {
		kind = "histogram"
	}
	count := p.count
	if count == "" {
		count = "Alerts"
	}
	params := properties{"perPage": p.pageSize}
	if kind == "histogram" {
		params = properties{
			"addLegend": len(p.buckets) > 1, "legendPosition": "bottom",
			"valueAxes": []properties{{
				"id": "ValueAxis-1", "name": "LeftAxis-1", "type": "value", "position": "left", "show": true,
				"style": properties{}, "scale": properties{"type": "linear", "mode": "normal"},
				"labels": properties{"show": true, "rotate": 0, "filter": false, "truncate": 100},
				"title":  properties{"text": count},
			}},
		}
	}
	aggs := []properties{{"id": "1", "enabled": true, "type": "count", "schema": "metric",
		"params": properties{"customLabel": count}}}
	if p.latest.field != "" {
		latest, err := f.topHit("latest", p.latest)
		if err != nil {
			return nil, err
		}
		aggs = append(aggs, latest)
	}
	for i, b := range p.buckets {
		params := properties{"customLabel": b.label}
		schema := "bucket"
		var allowed []string
		switch b.kind {
		case "terms":
			allowed = []string{"keyword"}
			params["size"], params["orderBy"], params["order"] = b.size, "1", "desc"
			if b.field == ruleLevel {
				allowed = []string{"number"}
				params["orderBy"], params["order"] = "_key", "desc"
			}
			if kind == "histogram" {
				schema = "group"
			}
		case "filters":
			field, err := f.require(b.field, "keyword")
			if err != nil {
				return nil, err
			}
			var named []properties
			var values []string
			for _, series := range b.series {
				if series.label == "" {
					return nil, fmt.Errorf("no legend label for %q", series.value)
				}
				if _, err := f.clause(oneOf(b.field, series.value)); err != nil {
					return nil, err
				}
				value := lucene(series.value)
				values = append(values, value)
				named = append(named, properties{"label": series.label, "input": properties{
					"language": "lucene", "query": field + ":" + value,
				}})
			}
			if b.other != "" {
				named = append(named, properties{"label": b.other, "input": properties{
					"language": "lucene", "query": "NOT " + field + ":(" + strings.Join(values, " OR ") + ")",
				}})
			}
			aggs = append(aggs, properties{"id": fmt.Sprint(i + 2), "enabled": true, "type": b.kind,
				"schema": "group", "params": properties{"filters": named}})
			continue
		case "date_histogram":
			allowed = []string{"date"}
			schema = "segment"
			params["interval"], params["min_doc_count"] = "auto", 1
		default:
			return nil, fmt.Errorf("unsupported aggregation %q", b.kind)
		}
		field, err := f.aggregatable(b.field, allowed...)
		if err != nil {
			return nil, err
		}
		params["field"] = field
		aggs = append(aggs, properties{
			"id": fmt.Sprint(i + 2), "enabled": true, "type": b.kind, "schema": schema, "params": params,
		})
	}
	return properties{"title": p.title, "type": kind, "params": params, "aggs": aggs}, nil
}

func (f fields) topHit(id string, c column) (properties, error) {
	field, err := f.aggregatable(c.field, "keyword", "number", "date")
	if err != nil {
		return nil, err
	}
	return properties{"id": id, "type": "top_hits", "schema": "metric", "enabled": true,
		"params": properties{"field": field, "sortField": timestamp, "sortOrder": "desc",
			"size": 1, "aggregate": "concat", "customLabel": c.label},
	}, nil
}

// hourChart groups hourly date buckets in the browser so that it does not
// need a scripted field on the site's index pattern.
func (f fields) hourChart(p panel, filters []properties) (properties, error) {
	field, err := f.require(timestamp, "date")
	if err != nil {
		return nil, err
	}
	search := contextSearch(filters, properties{"hours": properties{"date_histogram": properties{
		"field": field, "fixed_interval": "1h", "time_zone": "UTC", "min_doc_count": 1,
	}}})
	spec := properties{
		"$schema": "https://vega.github.io/schema/vega-lite/v5.json",
		"config":  properties{"kibana": properties{"renderer": "svg"}},
		"data": properties{
			"url":    properties{"index": indexPattern, "body": search},
			"format": properties{"property": "aggregations.hours.buckets"},
		},
		"transform": []properties{{"calculate": "utchours(toDate(datum.key))", "as": "hour"}},
		"mark":      properties{"type": "bar", "color": chartPalette[0]},
		"encoding": properties{
			"x": properties{"field": "hour", "type": "ordinal", "title": "Hour (UTC)", "axis": properties{"labelAngle": 0}, "scale": properties{
				"domain": []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23},
			}},
			"y": properties{
				"field": "doc_count", "aggregate": "sum", "type": "quantitative", "title": "Session starts",
				// Vega-Lite compiles the hourly sums into data_0. Give
				// the empty chart a finite axis when no sessions match.
				"scale": properties{"domain": properties{
					"expr": "[0, length(data('data_0')) ? max(1, extent(pluck(data('data_0'), 'sum_doc_count'))[1]) : 1]",
				}},
			},
		},
	}
	rawSpec, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	return properties{"title": p.title, "type": "vega", "params": properties{"spec": string(rawSpec)}, "aggs": []any{}}, nil
}

// needsVega reports a table of terms whose rows or latest values come from
// a field the saved index pattern can lack.
func (f fields) needsVega(p panel) bool {
	if len(p.buckets) != 1 || p.buckets[0].kind != "terms" {
		return false
	}
	for _, path := range []string{p.buckets[0].field, p.latest.field} {
		if path == "" {
			continue
		}
		if name, err := f.require(path, "keyword", "number", "date"); err == nil && !f.mapped[name] {
			return true
		}
	}
	return false
}

func (f fields) savedPanel(p panel) (object, error) {
	r := reference{Name: indexRef, Type: "index-pattern", ID: indexPattern}
	description := p.description
	if description == "" {
		switch {
		case len(p.columns) != 0:
			description = "Most recent matching NeoDesk events, ordered by Wazuh alert time."
		case p.hours || p.buckets[0].kind == "date_histogram":
			description = "Counts matching alerts by the time Wazuh processed them."
		default:
			description = "Counts matching alerts in the selected time range."
		}
	}
	switch {
	case len(p.columns) != 0 && p.rowKey == alertID:
		description += " One row per Wazuh alert."
	case len(p.columns) != 0:
		description += " One row per NeoDesk event ID."
	case p.hours || p.buckets[0].kind == "date_histogram":
		description += " Resent events count again if Wazuh writes another alert."
	}
	obj := object{
		Type: "visualization", ID: "neodesk-" + p.id,
		Attributes: properties{"title": p.title, "description": description},
		References: []reference{r},
	}
	var filters, clauses []properties
	for i, c := range append([]condition{oneOf(ruleGroup, "neodesk")}, p.filters...) {
		clause, err := f.clause(c)
		if err != nil {
			return object{}, err
		}
		clauses = append(clauses, clause)
		ref := fmt.Sprintf("kibanaSavedObjectMeta.searchSourceJSON.filter[%d].meta.index", i)
		obj.References = append(obj.References, reference{Name: ref, Type: r.Type, ID: r.ID})
		alias := ""
		if i == 0 {
			alias = "NeoDesk alerts"
		}
		filters = append(filters, properties{
			"meta":  properties{"alias": alias, "disabled": false, "negate": false, "indexRefName": ref},
			"query": clause,
		})
	}
	query, err := json.Marshal(properties{
		"indexRefName": indexRef, "query": properties{"language": "kuery", "query": ""}, "filter": filters,
	})
	if err != nil {
		return object{}, err
	}
	obj.Attributes["kibanaSavedObjectMeta"] = properties{"searchSourceJSON": string(query)}
	var vis properties
	switch {
	case len(p.columns) != 0:
		vis, err = f.recentTable(p, clauses)
	case p.hours:
		vis, err = f.hourChart(p, clauses)
	case f.needsVega(p):
		vis, err = f.termTable(p, clauses)
	default:
		vis, err = f.visualization(p)
	}
	if err != nil {
		return object{}, err
	}
	state, err := json.Marshal(vis)
	if err != nil {
		return object{}, err
	}
	uiState, err := json.Marshal(panelUI(p))
	if err != nil {
		return object{}, err
	}
	obj.Attributes["visState"], obj.Attributes["uiStateJSON"] = string(state), string(uiState)
	obj.MigrationVersion = map[string]string{"visualization": "7.10.0"}
	return obj, nil
}

func panelUI(p panel) properties {
	var widths []properties
	switch {
	case len(p.colors) > 0:
		return properties{"vis": properties{"colors": p.colors}}
	case p.latest.field != "":
		widths = []properties{{"colIndex": 0, "width": 112}, {"colIndex": 1, "width": 96}}
	case len(p.columns) != 0:
		return properties{}
	case len(p.buckets) == 1 && p.buckets[0].kind == "date_histogram":
		return properties{"vis": properties{"colors": map[string]string{
			"Count": chartPalette[0], "Alerts": chartPalette[0], p.count: chartPalette[0],
		}}}
	case len(p.buckets) > 1 && p.buckets[1].field == category:
		return properties{"vis": properties{"colors": categoryColors}}
	case len(p.buckets) > 1 && len(p.buckets[1].series) > 0:
		colors := make(map[string]string)
		for i, series := range p.buckets[1].series {
			colors[series.label] = chartPalette[i%len(chartPalette)]
		}
		if other := p.buckets[1].other; other != "" {
			colors[other] = chartPalette[len(p.buckets[1].series)%len(chartPalette)]
		}
		return properties{"vis": properties{"colors": colors}}
	default:
		return properties{}
	}
	return properties{"vis": properties{"columnsWidth": widths}}
}

func (f fields) savedBoard(b board, refs []reference) (object, error) {
	var panels []properties
	x, y, rowHeight := 0, 0, 0
	for i, p := range b.panels {
		w, h := 24, 13
		switch {
		case p.hours:
			w, h = 48, 10
		case len(p.columns) != 0 || f.needsVega(p):
			// A grid unit is 28 px with margins. A Vega table needs the
			// panel title, its header row and its rows.
			h = (52 + tableRow*(vegaRows(p)+1) + 27) / 28
		case p.pageSize > 0:
			// Native rows use 34 px and the panel title, toolbar, header
			// and pager need their own space.
			h = (154 + 34*p.pageSize + 27) / 28
		}
		if p.wide || len(p.columns) != 0 {
			w = 48
		}
		if x+w > 48 {
			x, y, rowHeight = 0, y+rowHeight, 0
		}
		id := fmt.Sprint(i + 1)
		panels = append(panels, properties{
			"version": panelVersion, "panelIndex": id, "panelRefName": refs[i].Name, "embeddableConfig": panelUI(p),
			"gridData": properties{"i": id, "x": x, "y": y, "w": w, "h": h},
		})
		x += w
		rowHeight = max(rowHeight, h)
	}
	rawPanels, err := json.Marshal(panels)
	if err != nil {
		return object{}, err
	}
	return object{
		Type: "dashboard", ID: "neodesk-" + b.id, References: refs,
		MigrationVersion: map[string]string{"dashboard": "7.9.3"},
		Attributes: properties{
			"title": b.title, "description": b.description, "panelsJSON": string(rawPanels),
			"optionsJSON": `{"useMargins":true,"hidePanelTitles":false}`, "version": 1, "timeRestore": false,
			"kibanaSavedObjectMeta": properties{"searchSourceJSON": `{"query":{"language":"kuery","query":""},"filter":[]}`},
		},
	}, nil
}

// Write writes one saved object per line, in a stable order.
func Write(w io.Writer) error {
	f := panelFields()
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, b := range boards() {
		var refs []reference
		for i, p := range b.panels {
			obj, err := f.savedPanel(p)
			if err != nil {
				return fmt.Errorf("%s / %s: %w", b.title, p.title, err)
			}
			if err := enc.Encode(obj); err != nil {
				return err
			}
			refs = append(refs, reference{Name: fmt.Sprintf("panel_%d", i), Type: obj.Type, ID: obj.ID})
		}
		obj, err := f.savedBoard(b, refs)
		if err != nil {
			return err
		}
		if err := enc.Encode(obj); err != nil {
			return err
		}
	}
	return nil
}
