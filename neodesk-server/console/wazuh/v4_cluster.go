package wazuh

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// A cluster's nodes, as the content pack's installer reads them. All of
// it needs cluster:read, which the connection's role has; reloading
// analysisd on a cluster needs cluster:restart, which it doesn't.

// ClusterNode is a node of a Wazuh cluster.
type ClusterNode struct {
	Name string `json:"name"`
	// Master is the node that hands its rules, decoders and lists to the
	// others.
	Master bool `json:"master"`
}

// at is the client for one node of a cluster: what it asks of "the
// manager" (the validation, the configuration, analysisd's start) is that
// node's, whichever node answers the API.
func (c *v4) at(node string) *v4 {
	n := *c
	n.node = node
	return &n
}

// managerPath is the path of a manager's endpoint, on the client's node.
func (c *v4) managerPath(rest string) string {
	if c.node == "" {
		return "/manager/" + rest
	}
	return "/cluster/" + url.PathEscape(c.node) + "/" + rest
}

// ClusterNodes reads the connected nodes of the cluster, the master
// first. lost is how many nodes Wazuh knows and can't read (error 1730): a
// node that is just restarting. A name that isn't of Wazuh's form is an
// invalid answer: the name goes into the paths of later requests.
func (c *v4) ClusterNodes(ctx context.Context) (nodes []ClusterNode, lost int, err error) {
	env, err := c.call(ctx, http.MethodGet, "/cluster/nodes", url.Values{"select": {"name,type"}, "limit": {"500"}}, nil, true)
	if err != nil {
		return nil, 0, err
	}
	invalid := &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the cluster's nodes can't be read"}
	var d itemsData
	var items []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if json.Unmarshal(env.Data, &d) != nil || json.Unmarshal(d.Affected, &items) != nil {
		return nil, 0, invalid
	}
	var master, workers []ClusterNode
	for _, it := range items {
		if !wazuhName.MatchString(it.Name) {
			return nil, 0, invalid
		}
		if strings.EqualFold(it.Type, "master") {
			master = append(master, ClusterNode{Name: it.Name, Master: true})
		} else {
			workers = append(workers, ClusterNode{Name: it.Name})
		}
	}
	if len(master) != 1 {
		return nil, 0, invalid
	}
	return append(master, workers...), len(d.Failed), nil
}

// RulesetSynced reads which of the nodes have the master's rules,
// decoders and lists on disk. It says nothing about what they run.
func (c *v4) RulesetSynced(ctx context.Context, nodes []ClusterNode) (map[string]bool, error) {
	names := make([]string, len(nodes))
	for i, n := range nodes {
		names[i] = n.Name
	}
	env, err := c.call(ctx, http.MethodGet, "/cluster/ruleset/synchronization", url.Values{"nodes_list": {strings.Join(names, ",")}}, nil, true)
	if err != nil {
		return nil, err
	}
	var d itemsData
	var items []struct {
		Name   string `json:"name"`
		Synced bool   `json:"synced"`
	}
	if json.Unmarshal(env.Data, &d) != nil || (len(d.Affected) > 0 && json.Unmarshal(d.Affected, &items) != nil) {
		return nil, &RequestError{Target: TargetAPI, Kind: KindInvalid, Status: http.StatusOK, Message: "the cluster's synchronization can't be read"}
	}
	out := map[string]bool{}
	for _, it := range items {
		out[it.Name] = it.Synced
	}
	return out, nil
}
