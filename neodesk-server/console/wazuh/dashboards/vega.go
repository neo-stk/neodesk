package dashboards

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Wazuh maps a decoded field when the first alert that carries it is
// indexed, and its dashboard rebuilds the saved index pattern from the
// mapping each time the Wazuh app runs its health check. A standard
// visualization fails with "Could not locate that index-pattern-field"
// when its aggregation names a field the pattern lacks. Panels that need
// such a field are Vega tables: Vega sends its own query to the indexer,
// where an unmapped field matches nothing.

const (
	tableRow  = 34
	cellInset = 8
	// The count column has room for ten digits.
	widestCount = "9,999,999,999"
	// The table font is the dashboard's own, so the cells line up with the
	// panel titles and Vega measures the same widths for truncation.
	tableFont = `"Inter UI", -apple-system, BlinkMacSystemFont, "Segoe UI", Helvetica, Arial, sans-serif`
	// Wazuh's default date format, as d3 writes it in the browser's zone.
	vegaTimeFormat = "%b %-d, %Y @ %H:%M:%S.%L"
	// The widest text vegaTimeFormat writes in the table font.
	widestTime = "May 30, 0000 @ 00:00:00.000"
)

type vegaColumn struct {
	label, expr   string
	fixed, weight int
}

// contextSearch is the indexer query of a Vega panel: the dashboard's
// query, filters and time range, and the panel's own filters.
func contextSearch(filters []properties, aggs properties) properties {
	contextFilters := []any{
		"%dashboard_context-filter_clause%",
		properties{"range": properties{timestamp: properties{"%timefilter%": true}}},
	}
	for _, filter := range filters {
		contextFilters = append(contextFilters, filter)
	}
	return properties{"size": 0, "query": properties{"bool": properties{
		"filter": contextFilters, "must": []string{"%dashboard_context-must_clause%"},
		"must_not": []string{"%dashboard_context-must_not_clause%"},
	}}, "aggs": aggs}
}

// quote writes a string literal for a Vega expression.
func quote(s string) string {
	raw, _ := json.Marshal(s)
	return strings.ReplaceAll(string(raw), "'", `\'`)
}

func latestValue(field string) string {
	value := "datum.values[" + quote(field) + "]"
	return "isArray(" + value + ") && length(" + value + ") ? join(" + value + ", ', ') : '-'"
}

// termTable lists the most frequent values of a field with their counts
// and, optionally, a field's value in the latest alert of each row. When
// more values matched than the panel lists, a last row says how many.
func (f fields) termTable(p panel, filters []properties) (properties, error) {
	b := p.buckets[0]
	field, err := f.require(b.field, "keyword")
	if err != nil {
		return nil, err
	}
	count := p.count
	if count == "" {
		count = "Alerts"
	}
	rows := properties{"terms": properties{"field": field, "size": b.size, "order": properties{"_count": "desc"}}}
	columns := []vegaColumn{
		{label: b.label, expr: "datum.key", weight: 3},
		{label: count, expr: "format(datum.doc_count, ',')"},
	}
	if columns[1].fixed, err = fixedWidth(count, widestCount); err != nil {
		return nil, err
	}
	if p.latest.field != "" {
		latest, err := f.require(p.latest.field, "keyword", "number", "date")
		if err != nil {
			return nil, err
		}
		rows["aggs"] = properties{"latest": latestHit(latest)}
		columns = append(columns, vegaColumn{label: p.latest.label, expr: latestValue(latest), weight: 3})
	}
	aggs := properties{"rows": rows, "distinct": properties{"cardinality": properties{"field": field}}}
	return vegaTable(p, contextSearch(filters, aggs), columns, true)
}

func latestHit(fields ...string) properties {
	return properties{"top_hits": properties{
		"size": 1, "sort": []properties{{timestamp: properties{"order": "desc"}}},
		"_source": false, "docvalue_fields": fields,
	}}
}

// recentTable shows the latest matching events, one row per event ID so
// that a resent event takes one row and two events processed in the same
// millisecond take two.
func (f fields) recentTable(p panel, filters []properties) (properties, error) {
	key := eventID
	if p.rowKey != "" {
		key = p.rowKey
	}
	event, err := f.require(key, "keyword")
	if err != nil {
		return nil, err
	}
	timeWidth, err := fixedWidth("Alert time", widestTime)
	if err != nil {
		return nil, err
	}
	columns := []vegaColumn{{label: "Alert time", expr: "timeFormat(datum.time.value, '" + vegaTimeFormat + "')", fixed: timeWidth}}
	var names []string
	for _, c := range p.columns {
		name, err := f.require(c.field, "keyword", "number", "date")
		if err != nil {
			return nil, err
		}
		names = append(names, name)
		weight := c.width
		if weight == 0 {
			weight = 120
		}
		// Console links stay text: the dashboard opens no link from a Vega
		// panel unless the site enables vis_type_vega.enableExternalUrls.
		columns = append(columns, vegaColumn{label: c.label, expr: latestValue(name), weight: weight})
	}
	rows := properties{
		"terms": properties{"field": event, "size": p.pageSize, "order": properties{"time": "desc"}},
		"aggs": properties{
			"time":   properties{"max": properties{"field": timestamp}},
			"latest": latestHit(names...),
		},
	}
	return vegaTable(p, contextSearch(filters, properties{"rows": rows}), columns, false)
}

// vegaRows is how many rows a Vega table can show, its "more" row included.
func vegaRows(p panel) int {
	if len(p.columns) != 0 {
		return p.pageSize
	}
	return p.buckets[0].size + 1
}

func vegaTable(p panel, search properties, columns []vegaColumn, more bool) (properties, error) {
	fixed, weights := 0, 0
	for _, c := range columns {
		fixed += c.fixed
		weights += c.weight
	}
	flex := fmt.Sprintf("max(0, width - %d) / %d", fixed, weights)
	// One query; the rows are its buckets. A resize runs the transforms
	// again, so each writes a field of its own and keeps its input.
	transform := []properties{
		{"type": "flatten", "fields": []string{"rows.buckets"}, "as": []string{"bucket"}},
		{"type": "formula", "as": "key", "expr": "datum.bucket.key"},
		{"type": "formula", "as": "doc_count", "expr": "datum.bucket.doc_count"},
		{"type": "formula", "as": "time", "expr": "datum.bucket.time"},
		{"type": "formula", "as": "latest", "expr": "datum.bucket.latest"},
		{"type": "window", "ops": []string{"row_number"}, "as": []string{"row"}},
	}
	for _, c := range columns {
		if strings.Contains(c.expr, "datum.values") {
			// Unmapped and missing fields have no doc values in the hit.
			transform = append(transform, properties{"type": "formula", "as": "values",
				"expr": "datum.latest.hits.hits[0].fields || {}"})
			break
		}
	}
	text := properties{"font": tableFont, "fontSize": 14, "baseline": "middle", "fill": "currentColor"}
	marks := []properties{
		{"type": "rule", "from": properties{"data": "shown"}, "encode": properties{"update": properties{
			"x": properties{"value": 0}, "x2": properties{"signal": "width"},
			"y": properties{"value": tableRow}, "stroke": properties{"value": "currentColor"}, "strokeWidth": properties{"value": 1},
		}}},
		{"type": "rule", "from": properties{"data": "rows"}, "encode": properties{"update": properties{
			"x": properties{"value": 0}, "x2": properties{"signal": "width"},
			"y":      properties{"signal": fmt.Sprintf("(datum.row + 1) * %d", tableRow)},
			"stroke": properties{"value": "currentColor"}, "strokeOpacity": properties{"value": 0.15},
		}}},
		{"type": "text", "name": "no-results", "from": properties{"data": "none"}, "encode": properties{"update": properties{
			"x": properties{"signal": "width / 2"}, "y": properties{"signal": "height / 2"}, "align": properties{"value": "center"},
			"text": properties{"value": "No results found"}, "font": properties{"value": tableFont}, "fontSize": properties{"value": 12},
			"baseline": properties{"value": "middle"}, "fill": properties{"value": "currentColor"}, "fillOpacity": properties{"value": 0.75},
		}}},
	}
	fixedBefore, weightBefore := 0, 0
	for i, c := range columns {
		x := fmt.Sprintf("%d + %d * %s", fixedBefore, weightBefore, flex)
		size := fmt.Sprintf("%d + %d * %s", c.fixed, c.weight, flex)
		transform = append(transform, properties{"type": "formula", "as": fmt.Sprintf("c%d", i), "expr": c.expr})
		cell := func(name, from, y string, extra properties) properties {
			encode := properties{
				"x": properties{"signal": fmt.Sprintf("%s + %d", x, cellInset)}, "y": properties{"signal": y},
				"limit": properties{"signal": fmt.Sprintf("max(0, %s - %d)", size, 2*cellInset)},
			}
			for key, value := range text {
				encode[key] = properties{"value": value}
			}
			for key, value := range extra {
				encode[key] = value
			}
			return properties{"type": "text", "name": fmt.Sprintf("%s-%d", name, i), "from": properties{"data": from},
				"encode": properties{"update": encode}}
		}
		marks = append(marks, cell("header", "shown", fmt.Sprint(tableRow/2), properties{
			"text": properties{"value": c.label}, "fontWeight": properties{"value": 600},
		}))
		marks = append(marks, cell("cell", "rows", fmt.Sprintf("(datum.row + 0.5) * %d", tableRow), properties{
			"text": properties{"field": fmt.Sprintf("c%d", i)},
		}))
		if more && i < 2 {
			// The cardinality is approximate above 3000 values.
			label := "datum.more + ' more'"
			if i == 1 {
				label = "format(datum.other, ',')"
			}
			marks = append(marks, cell("more", "more", fmt.Sprintf("(rowCount + 1.5) * %d", tableRow), properties{
				"text": properties{"signal": label}, "fillOpacity": properties{"value": 0.75},
			}))
		}
		fixedBefore += c.fixed
		weightBefore += c.weight
	}
	spec := properties{
		"$schema": "https://vega.github.io/schema/vega/v5.json",
		"config":  properties{"kibana": properties{"renderer": "svg"}},
		"padding": properties{"left": 4, "right": 4, "top": 0, "bottom": 4},
		"signals": []properties{{"name": "rowCount", "update": "length(data('rows'))"}},
		"data": []properties{
			{"name": "result", "url": properties{"index": indexPattern, "body": search},
				"format": properties{"property": "aggregations"}},
			{"name": "rows", "source": "result", "transform": transform},
			{"name": "more", "source": "result", "transform": []properties{
				{"type": "formula", "as": "more", "expr": "isObject(datum.distinct) ? datum.distinct.value - length(datum.rows.buckets) : 0"},
				{"type": "formula", "as": "other", "expr": "datum.rows.sum_other_doc_count"},
				{"type": "filter", "expr": "datum.more > 0 && datum.other > 0"},
			}},
			{"name": "shown", "values": []properties{{}}, "transform": []properties{{"type": "filter", "expr": "rowCount > 0"}}},
			{"name": "none", "values": []properties{{}}, "transform": []properties{{"type": "filter", "expr": "rowCount == 0"}}},
		},
		"marks": marks,
	}
	rawSpec, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	return properties{"title": p.title, "type": "vega", "params": properties{"spec": string(rawSpec)}, "aggs": []any{}}, nil
}

// textWidth is the most a string can take in the table font at 14 px, bold
// as in the header row or regular as in the cells.
func textWidth(s string, bold bool) (float64, error) {
	widths := &interRegular14
	if bold {
		widths = &interSemiBold14
	}
	sum := 0.0
	for _, r := range s {
		if r < ' ' || r > '~' {
			return 0, fmt.Errorf("no width for %q in %q", r, s)
		}
		sum += widths[r-' ']
	}
	return sum, nil
}

// fixedWidth is the width of a column whose bold header is label and whose
// widest cell is widest. Vega cuts a text that isn't narrower than its limit.
func fixedWidth(label, widest string) (int, error) {
	head, err := textWidth(label, true)
	if err != nil {
		return 0, err
	}
	cell, err := textWidth(widest, false)
	if err != nil {
		return 0, err
	}
	return int(math.Floor(max(head, cell))) + 1 + 2*cellInset, nil
}
