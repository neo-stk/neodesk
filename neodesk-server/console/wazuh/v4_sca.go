package wazuh

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
)

const maxSCAPolicies = 64

// scaNoDatabase is Wazuh's error 2007, "There is no database for agent
// …": the answer of /sca/{agent} before the agent first connected
// (recorded on 4.14.11).
const scaNoDatabase = 2007

var scaPolicyID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func (c *v4) SCASummary(ctx context.Context, a stateAgent) (SCAState, error) {
	out := SCAState{Policies: []SCAPolicy{}}
	if !agentIDPattern.MatchString(a.ID) || a.RegisteredMS <= 0 {
		return out, partialState(TargetAPI)
	}
	ctx = withAnswerLimit(ctx, 256<<10)
	token, err := c.token(ctx)
	if err != nil {
		return out, err
	}
	q := url.Values{"limit": {strconv.Itoa(maxSCAPolicies)}}
	res, err := c.api.send(ctx, http.MethodGet, "/sca/"+a.ID, q, nil, bearer(token))
	if err != nil {
		return out, err
	}
	c.api.count(resultOf(res.Status))
	if res.Status == http.StatusUnauthorized {
		c.tokens.dropToken(c.tokenKey(), token)
	}
	// An agent that never connected has no database in the manager yet:
	// that is no scan yet, not a failed read
	if res.Status == http.StatusBadRequest && codeOf(res.Body) == scaNoDatabase && bytes.Contains(res.Body, []byte("no database for agent")) {
		return out, nil
	}
	if res.Status != http.StatusOK {
		return out, apiError(res.Status, res.Body)
	}
	var reply struct {
		Error *int `json:"error"`
		Data  struct {
			Total  *int `json:"total_affected_items"`
			Failed int  `json:"total_failed_items"`
			Items  []struct {
				ID        string          `json:"policy_id"`
				Name      string          `json:"name"`
				Score     json.RawMessage `json:"score"`
				Pass      *int64          `json:"pass"`
				Fail      *int64          `json:"fail"`
				Invalid   *int64          `json:"invalid"`
				ScannedAt string          `json:"end_scan"`
				FileHash  string          `json:"hash_file"`
			} `json:"affected_items"`
		} `json:"data"`
	}
	if json.Unmarshal(res.Body, &reply) != nil || reply.Error == nil || *reply.Error != 0 ||
		reply.Data.Total == nil || reply.Data.Failed != 0 || reply.Data.Items == nil ||
		*reply.Data.Total < len(reply.Data.Items) || len(reply.Data.Items) < min(*reply.Data.Total, maxSCAPolicies) {
		return out, partialState(TargetAPI)
	}
	valid := func(n *int64) bool { return n != nil && *n >= 0 && *n <= stateMaxCount }
	seen := map[string]bool{}
	out.PoliciesTruncated = *reply.Data.Total > maxSCAPolicies
	for _, p := range reply.Data.Items[:min(len(reply.Data.Items), maxSCAPolicies)] {
		score, ok := stateNumber(p.Score, 100)
		if !ok || !scaPolicyID.MatchString(p.ID) || seen[p.ID] || !valid(p.Pass) || !valid(p.Fail) || !valid(p.Invalid) {
			return SCAState{}, partialState(TargetAPI)
		}
		seen[p.ID] = true
		scanned := stateTime(p.ScannedAt)
		if int64(scanned) < a.RegisteredMS {
			continue
		}
		out.Policies = append(out.Policies, SCAPolicy{ID: p.ID, Name: stateText(p.Name, 256), Score: score,
			Pass: *p.Pass, Fail: *p.Fail, NotApplicable: *p.Invalid, ScannedAt: scanned, FileHash: fileHashOf(p.FileHash)})
		if out.Score == nil || score < *out.Score {
			out.Score = &score
		}
		out.ScannedAt = max(out.ScannedAt, httpx.MilliTime(scanned))
	}
	return out, nil
}
