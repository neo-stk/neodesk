package wazuh

// OpenSearch and manager queries for device state on Wazuh 4.x.

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
)

// Wazuh 4.x uses the manager's hostname when clustering is off and the
// configured cluster name otherwise. The cluster node name is not
// the identity of the state feed.
const stateManagerField = "wazuh.cluster.name"

const v4VulnerabilityIndex = "wazuh-states-vulnerabilities-*"

type stateAgent struct {
	ID           string
	Name         string
	Linked       bool
	RegisteredMS int64
}

func (c *v4) DeviceStateAvailable(v Version, kind string) bool {
	if v.Major != 4 {
		return false
	}
	switch kind {
	case SyncVulnerabilities:
		return v.AtLeast(V(4, 8, 0))
	case SyncSCA:
		return true
	case SyncInventory:
		return v.AtLeast(V(4, 13, 0))
	}
	return false
}

var errStateIndexMissing = errors.New("no matching state index exists in Wazuh")

func partialState(target string) error {
	return &RequestError{Target: target, Kind: KindPartial, Message: "the state read did not return a complete, bounded answer"}
}

type stateSearchResult struct {
	TimedOut *bool `json:"timed_out"`
	Shards   *struct {
		Total      int `json:"total"`
		Failed     int `json:"failed"`
		Successful int `json:"successful"`
	} `json:"_shards"`
	Aggregations json.RawMessage `json:"aggregations"`
	Hits         struct {
		Total *struct {
			Value    int64  `json:"value"`
			Relation string `json:"relation"`
		} `json:"total"`
		Items []struct {
			Source json.RawMessage `json:"_source"`
		} `json:"hits"`
	} `json:"hits"`
}

func (c *v4) stateSearch(ctx context.Context, index string, body map[string]any) (*stateSearchResult, error) {
	var r stateSearchResult
	body["timeout"] = "8s"
	q := url.Values{"ignore_unavailable": {"true"}, "allow_partial_search_results": {"false"}}
	_, err := c.indexerCall(withAnswerLimit(ctx, 2<<20), http.MethodPost, "/"+index+"/_search", q, body, c.indexerAuth(), &r)
	if err != nil {
		return nil, err
	}
	if err := r.check(); err != nil {
		return nil, err
	}
	return &r, nil
}

func (r *stateSearchResult) check() error {
	if r.TimedOut == nil || *r.TimedOut || r.Shards == nil || r.Shards.Total < 0 ||
		r.Shards.Failed != 0 || r.Shards.Successful != r.Shards.Total {
		return partialState(TargetIndexer)
	}
	if r.Shards.Total == 0 {
		return errStateIndexMissing
	}
	return nil
}

func stateTerm(field, value string) map[string]any {
	return map[string]any{"term": map[string]string{field: value}}
}

func stateTerms(field string, values []string) map[string]any {
	return map[string]any{"terms": map[string][]string{field: values}}
}

func stateFilter(filters ...any) map[string]any {
	return map[string]any{"bool": map[string]any{"filter": filters}}
}

func stateEpoch(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano) }

func vulnerabilityFilter(a stateAgent) map[string]any {
	return stateFilter(stateTerm("agent.id", a.ID), map[string]any{"range": map[string]any{
		"vulnerability.detected_at": map[string]string{"gte": stateEpoch(a.RegisteredMS)},
	}})
}

var trackedSeverities = []string{"critical", "high", "medium", "low"}

func severityFilter(s string) map[string]any {
	return stateTerms("vulnerability.severity", []string{s, strings.ToUpper(s[:1]) + s[1:], strings.ToUpper(s)})
}

func stateSort(field, order, typ string) map[string]any {
	return map[string]any{field: map[string]string{"order": order, "unmapped_type": typ, "missing": "_last"}}
}

type vulnerabilitySource struct {
	Agent struct {
		ID string `json:"id"`
	} `json:"agent"`
	Vulnerability struct {
		ID          string `json:"id"`
		Severity    string `json:"severity"`
		Detected    string `json:"detected_at"`
		Published   string `json:"published_at"`
		Description string `json:"description"`
		Reference   string `json:"reference"`
		Score       struct {
			Base json.RawMessage `json:"base"`
		} `json:"score"`
	} `json:"vulnerability"`
	Package struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"package"`
}

func (v vulnerabilitySource) finding() *CVE {
	id := stateText(v.Vulnerability.ID, 128)
	severity := strings.ToLower(v.Vulnerability.Severity)
	switch severity {
	case "critical", "high", "medium", "low", "unknown", "none":
	default:
		severity = ""
	}
	score, _ := stateNumber(v.Vulnerability.Score.Base, 10)
	return &CVE{ID: id, Severity: severity, Score: score}
}

func stateNumber(raw json.RawMessage, maxValue float64) (float64, bool) {
	s := strings.Trim(string(raw), `"`)
	if len(s) == 0 || len(s) > 24 {
		return 0, false
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > maxValue {
		return 0, false
	}
	return n, true
}

func stateText(raw string, maxBytes int) string {
	var out strings.Builder
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			continue
		}
		n := len(string(r))
		if out.Len()+n > maxBytes {
			break
		}
		out.WriteRune(r)
	}
	return strings.TrimSpace(out.String())
}

func stateTime(raw string) httpx.MilliTime {
	ms, _ := wazuhTime(raw)
	return httpx.MilliTime(ms)
}

func (c *v4) VulnerabilitySummary(ctx context.Context, manager string, agents []stateAgent) (map[string]VulnerabilityState, error) {
	if !validStateManager(manager) || len(agents) == 0 || len(agents) > stateBatchSize {
		return nil, partialState(TargetIndexer)
	}
	filters := make(map[string]any, len(agents))
	for _, a := range agents {
		if !agentIDPattern.MatchString(a.ID) || a.ID == c.ManagerAgent() || a.RegisteredMS <= 0 {
			return nil, partialState(TargetIndexer)
		}
		filters[a.ID] = vulnerabilityFilter(a)
	}
	severity := make(map[string]any, len(trackedSeverities))
	for _, name := range trackedSeverities {
		severity[name] = severityFilter(name)
	}
	body := map[string]any{
		"size": 0, "track_total_hits": false,
		"aggs": map[string]any{"agents": map[string]any{
			"filters": map[string]any{"filters": filters},
			"aggs": map[string]any{
				"severity": map[string]any{"filters": map[string]any{"filters": severity}},
				"detected": map[string]any{"max": map[string]string{"field": "vulnerability.detected_at"}},
				"worst": map[string]any{"top_hits": map[string]any{
					"size":    1,
					"_source": []string{"agent.id", "vulnerability.id", "vulnerability.severity", "vulnerability.score.base", "vulnerability.detected_at"},
					"sort":    []any{stateSort("vulnerability.score.base", "desc", "double"), stateSort("vulnerability.id", "asc", "keyword")},
				}},
			},
		}},
	}
	// The root query also limits the documents collected by the search to
	// this connection's agent inventory. Each aggregation bucket applies
	// the registration boundary for its own agent.
	ids := make([]string, 0, len(agents))
	for _, a := range agents {
		ids = append(ids, a.ID)
	}
	body["query"] = stateFilter(stateTerm(stateManagerField, manager), stateTerms("agent.id", ids))
	r, err := c.stateSearch(ctx, v4VulnerabilityIndex, body)
	if err != nil {
		return nil, err
	}
	type count struct {
		N *int64 `json:"doc_count"`
	}
	var answer struct {
		Agents struct {
			Buckets map[string]struct {
				count
				Severity struct {
					Buckets map[string]count `json:"buckets"`
				} `json:"severity"`
				Detected *struct {
					Value *float64 `json:"value"`
				} `json:"detected"`
				Worst struct {
					Hits struct {
						Items []struct {
							Source vulnerabilitySource `json:"_source"`
						} `json:"hits"`
					} `json:"hits"`
				} `json:"worst"`
			} `json:"buckets"`
		} `json:"agents"`
	}
	if json.Unmarshal(r.Aggregations, &answer) != nil || len(answer.Agents.Buckets) != len(filters) {
		return nil, partialState(TargetIndexer)
	}
	validCount := func(n *int64) bool { return n != nil && *n >= 0 && *n <= stateMaxCount }
	out := make(map[string]VulnerabilityState, len(agents))
	for _, a := range agents {
		b, ok := answer.Agents.Buckets[a.ID]
		hits := b.Worst.Hits.Items
		if !ok || !validCount(b.N) || b.Detected == nil || len(b.Severity.Buckets) != len(trackedSeverities) ||
			hits == nil || len(hits) != min(int(*b.N), 1) {
			return nil, partialState(TargetIndexer)
		}
		var counts [4]int64
		var sum int64
		for i, name := range trackedSeverities {
			n := b.Severity.Buckets[name].N
			if !validCount(n) {
				return nil, partialState(TargetIndexer)
			}
			counts[i] = *n
			sum += *n
		}
		if sum > *b.N {
			return nil, partialState(TargetIndexer)
		}
		v := VulnerabilityState{Critical: counts[0], High: counts[1], Medium: counts[2], Low: counts[3]}
		if b.Detected.Value != nil {
			ms := *b.Detected.Value
			if ms < float64(a.RegisteredMS) || ms >= 253370764800000 || math.Trunc(ms) != ms {
				return nil, partialState(TargetIndexer)
			}
			v.Detected = httpx.MilliTime(ms)
		}
		if len(hits) == 1 {
			if hits[0].Source.Agent.ID != a.ID || int64(stateTime(hits[0].Source.Vulnerability.Detected)) < a.RegisteredMS {
				return nil, partialState(TargetIndexer)
			}
			v.Worst = hits[0].Source.finding()
		}
		out[a.ID] = v
	}
	return out, nil
}
