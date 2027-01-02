package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
)

type VulnerabilityItem struct {
	CVE
	Package     string          `json:"package_name"`
	Version     string          `json:"package_version"`
	Description string          `json:"description"`
	Reference   string          `json:"reference_url"`
	References  []string        `json:"reference_urls"`
	DetectedAt  httpx.MilliTime `json:"detected_at"`
	PublishedAt httpx.MilliTime `json:"published_at"`
}

type SCACheck struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Rationale   string `json:"rationale"`
	Remediation string `json:"remediation"`
	Result      string `json:"result"`
}

// InventoryItem uses a small common shape across the inventory lists.
type InventoryItem struct {
	Name         string `json:"name"`
	Version      string `json:"version,omitempty"`
	Vendor       string `json:"vendor,omitempty"`
	Architecture string `json:"architecture,omitempty"`
	Description  string `json:"description,omitempty"`
	Browser      string `json:"browser,omitempty"`
	Status       string `json:"status,omitempty"`
	Type         string `json:"type,omitempty"`
	ID           string `json:"id,omitempty"`
	MAC          string `json:"mac_address,omitempty"`
}

func httpsReference(raw string) string {
	if len(raw) > 1024 || stateText(raw, 1024) != raw || strings.Contains(raw, "\\") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	return u.String()
}

// Wazuh joins the references in a single keyword. Check each link on
// its own so a mixed list cannot turn into one malformed URL.
func vulnerabilityReferences(raw string) []string {
	out := []string{}
	for part := range strings.SplitSeq(raw, ",") {
		if ref := httpsReference(strings.TrimSpace(part)); ref != "" && !slices.Contains(out, ref) {
			out = append(out, ref)
			if len(out) == 4 {
				break
			}
		}
	}
	return out
}

// severityRank sorts findings by severity, critical first; a finding
// without one, or with "unknown" or "none", goes last. Wazuh writes the
// severity capitalized ("Critical"); the script reads any case.
var severityRank = map[string]any{"_script": map[string]any{"type": "number", "order": "desc", "script": map[string]any{"lang": "painless",
	"source": "if (!doc.containsKey('vulnerability.severity') || doc['vulnerability.severity'].size() == 0) { return 0; } " +
		"String s = doc['vulnerability.severity'].value.toLowerCase(); " +
		"return s == 'critical' ? 4 : s == 'high' ? 3 : s == 'medium' ? 2 : s == 'low' ? 1 : 0;"}}}

func (c *v4) StateList(ctx context.Context, v Version, manager string, a stateAgent, q StateListQuery) (StateList, error) {
	out := StateList{Offset: q.Offset, Limit: q.Limit, Items: json.RawMessage("[]")}
	if q.InvalidField() != "" || !agentIDPattern.MatchString(a.ID) || (a.ID == c.ManagerAgent() && q.feature() != SyncSCA) || a.RegisteredMS <= 0 {
		return out, partialState(TargetIndexer)
	}
	if !c.DeviceStateAvailable(v, q.feature()) {
		out.State = "unsupported_version"
		return out, nil
	}
	if q.Kind == ListSCAChecks {
		return c.scaChecks(ctx, a, q, out)
	}
	index, field := v4VulnerabilityIndex, "vulnerability.id"
	filter := []any{vulnerabilityFilter(a)}
	source := []string{"agent.id", "vulnerability.id", "vulnerability.severity", "vulnerability.score.base",
		"vulnerability.description", "vulnerability.reference", "vulnerability.detected_at", "vulnerability.published_at", "package.name", "package.version"}
	if q.Kind != ListVulnerabilities {
		idx := v4Inventory[q.Kind]
		if !v.AtLeast(idx.since) {
			out.State = "unsupported_version"
			return out, nil
		}
		if !agentNamePattern.MatchString(a.Name) {
			return out, partialState(TargetIndexer)
		}
		index, field, filter = idx.pattern(), idx.nameField, []any{inventoryFilter(a)}
		source = append([]string{"agent.id", "agent.name"}, idx.fields...)
	}
	if !validStateManager(manager) {
		out.State = "manager_unknown"
		return out, nil
	}
	filter = append(filter, stateTerm(stateManagerField, manager))
	if q.Severity != "" {
		filter = append(filter, severityFilter(q.Severity))
	}
	if q.Text != "" {
		filter = append(filter, map[string]any{"prefix": map[string]any{field: map[string]any{"value": q.Text, "case_insensitive": true}}})
	}
	sort := []any{stateSort(field, "asc", "keyword"), "_doc"}
	if q.Kind == ListVulnerabilities {
		// The worst first: by severity, then score, then id
		sort = []any{severityRank, stateSort("vulnerability.score.base", "desc", "float"), stateSort(field, "asc", "keyword"), "_doc"}
	}
	body := map[string]any{"size": q.Limit, "from": q.Offset, "_source": source, "track_total_hits": true,
		"query": stateFilter(filter...), "sort": sort}
	res, err := c.stateSearch(ctx, index, body)
	if errors.Is(err, errStateIndexMissing) {
		out.State = "index_missing"
		return out, nil
	}
	if err != nil {
		return out, err
	}
	total := res.Hits.Total
	if total == nil || total.Relation != "eq" || total.Value < 0 || total.Value > stateMaxCount ||
		res.Hits.Items == nil || int64(len(res.Hits.Items)) != min(int64(q.Limit), max(0, total.Value-int64(q.Offset))) {
		return out, partialState(TargetIndexer)
	}
	out.Total, out.HasMore = total.Value, moreStateList(q, total.Value)
	items := make([]any, 0, len(res.Hits.Items))
	for _, hit := range res.Hits.Items {
		if q.Kind == ListVulnerabilities {
			var row vulnerabilitySource
			if json.Unmarshal(hit.Source, &row) != nil || row.Agent.ID != a.ID || int64(stateTime(row.Vulnerability.Detected)) < a.RegisteredMS {
				return out, partialState(TargetIndexer)
			}
			refs := vulnerabilityReferences(row.Vulnerability.Reference)
			item := VulnerabilityItem{
				CVE: *row.finding(), Package: stateText(row.Package.Name, 256),
				Version: stateText(row.Package.Version, 128), Description: stateText(row.Vulnerability.Description, 1024),
				References: refs, DetectedAt: stateTime(row.Vulnerability.Detected), PublishedAt: stateTime(row.Vulnerability.Published),
			}
			if len(refs) > 0 {
				item.Reference = refs[0]
			}
			items = append(items, item)
			continue
		}
		item, ok := cleanInventoryItem(hit.Source, a, q.Kind)
		if !ok {
			return out, partialState(TargetIndexer)
		}
		items = append(items, item)
	}
	out.State = "available"
	out.Items, err = json.Marshal(items)
	return out, err
}

func moreStateList(q StateListQuery, total int64) bool {
	end := q.Offset + q.Limit
	return int64(end) < total && end < StateListWindow
}

func cleanInventoryItem(raw json.RawMessage, a stateAgent, kind string) (InventoryItem, bool) {
	var values map[string]any
	if json.Unmarshal(raw, &values) != nil {
		return InventoryItem{}, false
	}
	field := func(path string) string {
		obj := values
		parts := strings.Split(path, ".")
		for _, x := range parts[:len(parts)-1] {
			obj, _ = obj[x].(map[string]any)
		}
		s, _ := obj[parts[len(parts)-1]].(string)
		return s
	}
	if field("agent.id") != a.ID || field("agent.name") != a.Name {
		return InventoryItem{}, false
	}
	clean := func(path string, n int) string { return stateText(field(path), n) }
	item := InventoryItem{Name: clean(v4Inventory[kind].nameField, 256)}
	switch kind {
	case "packages":
		item.Version, item.Vendor, item.Architecture = clean("package.version", 128), clean("package.vendor", 256), clean("package.architecture", 64)
	case "services":
		item.Status, item.Type, item.Description = clean("service.state", 64), clean("service.start_type", 64), clean("service.description", 512)
	case "users":
		item.ID, item.Type, item.Description = clean("user.id", 128), clean("user.type", 64), clean("user.full_name", 256)
	case "browser-extensions":
		item.Version, item.Vendor, item.Browser = clean("package.version", 128), clean("package.vendor", 256), clean("browser.name", 128)
	case "network-cards":
		item.MAC, item.Status, item.Type = normalizedMAC(field("host.mac")), clean("interface.state", 64), clean("interface.type", 64)
	}
	return item, true
}

func (c *v4) scaChecks(ctx context.Context, a stateAgent, q StateListQuery, out StateList) (StateList, error) {
	params := url.Values{"offset": {strconv.Itoa(q.Offset)}, "limit": {strconv.Itoa(q.Limit)}}
	if q.Text != "" {
		params.Set("search", q.Text)
	}
	// The API's own result filter takes Wazuh's spelling, with a space in
	// "not applicable"; clients send one spelling with an underscore.
	if q.Result != "" {
		params.Set("result", strings.ReplaceAll(q.Result, "_", " "))
	}
	env, err := c.call(withAnswerLimit(ctx, 512<<10), http.MethodGet, "/sca/"+a.ID+"/checks/"+q.Policy, params, nil, false)
	if err != nil {
		return out, err
	}
	var reply struct {
		Total  *int64 `json:"total_affected_items"`
		Failed int    `json:"total_failed_items"`
		Items  []struct {
			ID          int64  `json:"id"`
			Policy      string `json:"policy_id"`
			Title       string `json:"title"`
			Description string `json:"description"`
			Rationale   string `json:"rationale"`
			Remediation string `json:"remediation"`
			Result      string `json:"result"`
		} `json:"affected_items"`
	}
	if json.Unmarshal(env.Data, &reply) != nil || reply.Total == nil || *reply.Total < 0 || *reply.Total > stateMaxCount ||
		reply.Failed != 0 || reply.Items == nil || int64(len(reply.Items)) != min(int64(q.Limit), max(0, *reply.Total-int64(q.Offset))) {
		return out, partialState(TargetAPI)
	}
	items := make([]SCACheck, 0, len(reply.Items))
	for _, row := range reply.Items {
		if row.Policy != q.Policy || row.ID <= 0 || row.ID > stateMaxCount {
			return out, partialState(TargetAPI)
		}
		result := strings.ReplaceAll(strings.ToLower(row.Result), " ", "_")
		switch result {
		case "passed", "failed", "not_applicable":
		default:
			result = ""
		}
		items = append(items, SCACheck{row.ID, stateText(row.Title, 256), stateText(row.Description, 768), stateText(row.Rationale, 768),
			stateText(row.Remediation, 1024), result})
	}
	out.State, out.Total, out.HasMore = "available", *reply.Total, moreStateList(q, *reply.Total)
	out.Items, err = json.Marshal(items)
	return out, err
}
