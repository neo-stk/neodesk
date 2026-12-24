package wazuh

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The content pack on a cluster (measured on two-node clusters of Wazuh
// 4.14.11 and 4.10.5, #916).
//
// Every read, write and check of a run is on the master, whichever node
// answers the API. The master hands the files to the workers within
// seconds, and each node goes on running its previous rules until someone
// reloads analysisd there (4.13 and later) or restarts it. Wazuh says
// nowhere which rules a node runs: it acknowledges a worker's reload when
// the request is queued, also when the reload fails later, and the worker
// reloads at the end of its next round of synchronization, 5 to 9 seconds
// later on an idle cluster. So a run doesn't reload. It waits until the
// workers have the files and ends restart_needed; the change then waits
// for every node.
//
// GET /cluster/ruleset/synchronization hashes the files each node has on
// disk when it is asked: over 12 writes and deletions it never said synced
// before the worker's disk had the change. Once it does, the run notes
// when analysisd started on each node (PendingRestart.Started). Another
// start on a node after that has loaded the files. The two are compared
// with each other only: a node's clock isn't NeoDesk's.
//
// A reload shows in the node's own log (4.13 and later): "Reloading
// ruleset", then "Ruleset reloaded successfully". A reload that fails
// writes neither there. The run notes the newest line of each node's log
// too, and a reload counts when both lines are newer (measured on 4.14.11,
// #1242). Wazuh answers from the last 2000 lines of the log, so a busy
// node can lose them before anyone looks: the admin can also say that
// every node loaded the change (ConfirmPackLoaded).
//
// A list counts only on a node whose own ossec.conf declares it, and
// Wazuh validates a node that lacks the line. A run reads the lines of
// every worker and names the ones missing.

// syncWait is how long a run waits for the workers to have the files,
// syncPoll how often it asks. Measured: 6 to 10 seconds.
const (
	syncWait = 90 * time.Second
	syncPoll = 3 * time.Second
)

// ErrNothingToLoad is a confirmation with no change of the pack waiting
// on a cluster.
var ErrNothingToLoad = errors.New("wazuh: no change of the content pack waits for the cluster's nodes")

// NodeLists are the pack's lists a worker of a cluster doesn't declare.
type NodeLists struct {
	Node  string   `json:"node"`
	Lists []string `json:"lists"`
}

// readCluster names the cluster's nodes for the run and points its client
// at the master.
func (r *packRun) readCluster() bool {
	nodes, lost, err := r.cl.ClusterNodes(r.ctx)
	for until := time.Now().Add(r.s.syncWait / 3); err == nil && lost > 0 && time.Now().Before(until) && r.ctx.Err() == nil; {
		// A node that just restarted is back within seconds
		time.Sleep(min(syncPoll, r.s.syncWait/3))
		nodes, lost, err = r.cl.ClusterNodes(r.ctx)
	}
	if err != nil {
		r.fail(PackStageVersion, "", "NeoDesk could not read the cluster's nodes", err)
		r.rec.Error = "NeoDesk could not read the cluster's nodes."
		return false
	}
	r.nodes = nodes
	r.cl = r.cl.at(nodes[0].Name)
	if lost > 0 {
		r.add(PackStage{ID: PackStageVersion, Subject: "cluster", State: StateWarning, Message: fmt.Sprintf(
			"%s not connected. It gets the files when it is back; reload or restart it then too.", englishCount(lost, "node of the cluster is", "nodes of the cluster are"))})
	}
	return true
}

// onCluster reports whether the run works on a cluster.
func (r *packRun) onCluster() bool { return len(r.nodes) > 0 }

// workersDeclare reads which of the lists the pack's rules use each
// worker declares, and names the lines missing. A worker without a line
// skips the rules that need the list; the others work there.
func (r *packRun) workersDeclare(need []string) []NodeLists {
	var out []NodeLists
	for _, n := range r.nodes {
		if n.Master || len(need) == 0 {
			continue
		}
		have, err := r.cl.at(n.Name).DeclaredLists(r.ctx)
		if err != nil {
			r.fail(PackStageDeclare, n.Name, "NeoDesk could not read which lists the worker declares", err)
			r.rec.Stages[len(r.rec.Stages)-1].State = StateWarning
			continue
		}
		var missing, lines []string
		for _, l := range need {
			if !slices.Contains(have, l) {
				missing = append(missing, l)
				lines = append(lines, "<list>etc/lists/"+l+"</list>")
			}
		}
		if len(missing) == 0 {
			r.add(PackStage{ID: PackStageDeclare, Subject: n.Name, State: StateOK, Message: "The worker declares the lists the pack's rules use."})
			continue
		}
		out = append(out, NodeLists{Node: n.Name, Lists: missing})
		r.add(PackStage{ID: PackStageDeclare, Subject: n.Name, State: StateWaiting, Message: fmt.Sprintf(
			"This worker skips the rules that need a list its own configuration doesn't declare. Add %s to the <ruleset> section of its /var/ossec/etc/ossec.conf before you reload or restart it.",
			strings.Join(lines, " "))})
	}
	return out
}

// loadOnCluster waits until every worker has the files on disk and leaves
// loading them to the admin.
func (r *packRun) loadOnCluster() {
	r.at(PackStageLoad)
	r.synced = r.waitSynced()
	r.started = r.nodesStarted()
	if r.synced && r.cl.CanReload(r.info.Version) {
		r.logged = r.nodesLogged()
	}
	if r.synced {
		r.add(PackStage{ID: PackStageLoad, State: StateOK, Message: "Every node has the files."})
	} else {
		r.add(PackStage{ID: PackStageLoad, State: StateWarning, Message: "Not every worker has the files yet. Wait until Wazuh has synchronized them before you reload or restart a node."})
	}
	how, sees := "Run "+RestartCommand+" on every node", "NeoDesk sees by itself when a node has restarted."
	if r.cl.CanReload(r.info.Version) {
		how = "Reload analysisd on every node (PUT /cluster/analysisd/reload as a Wazuh administrator), or run " + RestartCommand + " there"
		sees = "NeoDesk sees by itself when a node has restarted or reloaded. A worker reloads a few seconds after Wazuh took the request."
	}
	r.out.restartNeeded = true
	r.add(PackStage{ID: PackStageLoad, State: StateWaiting, Message: how +
		". Until then each node runs the rules of before. " + sees})
}

// nodesStarted reads when analysisd started on each node. A node that
// doesn't say, such as one that is just restarting, is asked twice more
// and then left out: its restart can't be told later.
func (r *packRun) nodesStarted() map[string]string {
	out := map[string]string{}
	for try := 0; ; try++ {
		for _, n := range r.nodes {
			if out[n.Name] == "" {
				if at, err := r.cl.at(n.Name).AnalysisdStarted(r.ctx); err == nil {
					out[n.Name] = at
				}
			}
		}
		if len(out) == len(r.nodes) || try == 2 {
			return out
		}
		select {
		case <-r.ctx.Done():
			return out
		case <-time.After(min(syncPoll, r.s.syncWait)):
		}
	}
}

// nodesLogged reads the time of the newest line in each node's log. A node
// whose log can't be read is left out: its reload can't be told later.
func (r *packRun) nodesLogged() map[string]time.Time {
	out := map[string]time.Time{}
	for _, n := range r.nodes {
		if at, err := r.cl.at(n.Name).LastLogged(r.ctx); err == nil && !at.IsZero() {
			out[n.Name] = at
		}
	}
	return out
}

func (r *packRun) waitSynced() bool {
	for until := time.Now().Add(r.s.syncWait); ; {
		synced, err := r.cl.RulesetSynced(r.ctx, r.nodes)
		if err == nil && !slices.ContainsFunc(r.nodes, func(n ClusterNode) bool { return !synced[n.Name] }) {
			return true
		}
		if time.Now().After(until) {
			return false
		}
		select {
		case <-r.ctx.Done():
			return false
		case <-time.After(min(syncPoll, r.s.syncWait)):
		}
	}
}

// NodeLoaded is whether a node of a cluster runs a change that waits:
// loaded, waiting, or unknown when its start can't be read.
type NodeLoaded struct {
	Node   string `json:"node"`
	Master bool   `json:"master"`
	Loaded string `json:"loaded"`
}

// changeLoaded says whether the change that waits is loaded: "loaded",
// "waiting", or "unknown" when it can't be told. A single manager has
// loaded it when analysisd started after the last write. On a cluster
// every node counts, and nodes says each: a node has loaded it when
// analysisd started again since the run noted its start, or its log says it
// reloaded since: both were noted after the node had the files. A node seen
// reloaded goes into w.Reloaded.
func changeLoaded(ctx context.Context, cl *v4, w *PendingRestart) (loaded string, nodes []NodeLoaded) {
	nodes = []NodeLoaded{}
	if len(w.Nodes) == 0 {
		ok, err := loadedSince(ctx, cl, w.LastWriteMS)
		switch {
		case err != nil:
			return "unknown", nodes
		case ok:
			return "loaded", nodes
		}
		return "waiting", nodes
	}
	loaded = "loaded"
	for _, n := range w.Nodes {
		s := "unknown"
		if slices.Contains(w.Reloaded, n.Name) {
			nodes = append(nodes, NodeLoaded{Node: n.Name, Master: n.Master, Loaded: "loaded"})
			continue
		}
		if at, err := cl.at(n.Name).AnalysisdStarted(ctx); err == nil && w.Started[n.Name] != "" {
			switch {
			case at == w.Started[n.Name]:
				s = "waiting"
				if since, ok := w.Logged[n.Name]; ok && w.Synced {
					if ok, err := cl.at(n.Name).ReloadedSince(ctx, since); err == nil && ok {
						s = "loaded"
						w.Reloaded = append(w.Reloaded, n.Name)
					}
				}
			case w.Synced:
				s = "loaded"
			}
			// Without Synced it may have started before it had the files
		}
		nodes = append(nodes, NodeLoaded{Node: n.Name, Master: n.Master, Loaded: s})
		if s == "waiting" || (s == "unknown" && loaded == "loaded") {
			loaded = s
		}
	}
	return loaded, nodes
}

// ConfirmPackLoaded takes an admin's word that every node of the cluster
// loaded the change that waits, and answers the change.
func (s *Service) ConfirmPackLoaded(ctx context.Context, id string) (*PendingRestart, error) {
	c, err := s.usableConnection(ctx, id)
	if err != nil {
		return nil, err
	}
	if packInWork(c) {
		return nil, ErrPackBusy
	}
	w := c.Pack.Restart
	if w == nil || len(w.Nodes) == 0 {
		return nil, ErrNothingToLoad
	}
	return w, s.saveRestart(ctx, c, nil)
}
