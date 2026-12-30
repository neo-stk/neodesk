package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/cron"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// The step types of the workflow builder (web-ui/src/lib/canvas/workflow.ts).
var fleetStepTypes = map[string]string{
	"trigger_manual": "trigger", "trigger_schedule": "trigger", "trigger_event": "trigger", "trigger_wazuh_alert": "trigger",
	"cond_os": "condition", "cond_threshold": "condition", "cond_time_window": "condition",
	"action_script": "action", "action_install": "action", "action_restart": "action",
	"action_file_deploy": "action", "action_message": "action",
	"action_end_sessions": "action", "action_block_sessions": "action", "action_lock": "action",
	"action_isolate": "action", "action_release": "action", "action_wazuh_ar": "action",
	"result_log": "result", "result_alert": "result", "result_chain": "result",
	"transform_parse": "transform", "transform_filter": "transform", "transform_delay": "transform",
}

const (
	fleetMaxSteps       = 200
	fleetMaxConnections = 400
	fleetMaxActions     = 50
	fleetMaxChain       = 3
)

// wfNode is a workflow step as the builder saves it.
type wfNode struct {
	ID     string
	Type   string
	Label  string
	Config map[string]string
}

type wfConn struct{ From, To string }

// wfGraph is a workflow's steps and connections, with the raw JSON kept
// for saving.
type wfGraph struct {
	nodes    []wfNode
	byID     map[string]*wfNode
	next     map[string][]string
	rawNodes json.RawMessage
	rawConns json.RawMessage
}

func wfText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}

// parseWorkflow reads and checks steps and connections: known step types,
// each id once, connections between steps that exist and never into a
// trigger.
func parseWorkflow(nodesRaw, connsRaw json.RawMessage) (*wfGraph, error) {
	if len(nodesRaw) == 0 || string(nodesRaw) == "null" {
		nodesRaw = json.RawMessage(`[]`)
	}
	if len(connsRaw) == 0 || string(connsRaw) == "null" {
		connsRaw = json.RawMessage(`[]`)
	}
	var nodes []map[string]any
	if err := json.Unmarshal(nodesRaw, &nodes); err != nil {
		return nil, fmt.Errorf("the steps are no list")
	}
	var conns []map[string]any
	if err := json.Unmarshal(connsRaw, &conns); err != nil {
		return nil, fmt.Errorf("the connections are no list")
	}
	if len(nodes) > fleetMaxSteps {
		return nil, fmt.Errorf("a workflow has at most %d steps", fleetMaxSteps)
	}
	if len(conns) > fleetMaxConnections {
		return nil, fmt.Errorf("a workflow has at most %d connections", fleetMaxConnections)
	}
	g := &wfGraph{byID: map[string]*wfNode{}, next: map[string][]string{}}
	for _, n := range nodes {
		node := wfNode{ID: wfText(n["id"]), Type: wfText(n["type"]), Label: wfText(n["label"]), Config: map[string]string{}}
		if node.ID == "" {
			return nil, fmt.Errorf("a step has no id")
		}
		if fleetStepTypes[node.Type] == "" {
			return nil, fmt.Errorf("step %s has the unknown type %q", node.ID, node.Type)
		}
		if _, dup := g.byID[node.ID]; dup {
			return nil, fmt.Errorf("two steps have the id %s", node.ID)
		}
		if config, ok := n["config"].(map[string]any); ok {
			for k, v := range config {
				node.Config[k] = strings.TrimSpace(wfText(v))
			}
		}
		g.nodes = append(g.nodes, node)
		g.byID[node.ID] = nil
	}
	for i := range g.nodes {
		g.byID[g.nodes[i].ID] = &g.nodes[i]
	}
	for _, c := range conns {
		from, to := wfText(c["from"]), wfText(c["to"])
		if g.byID[from] == nil || g.byID[to] == nil {
			return nil, fmt.Errorf("a connection joins a step that does not exist")
		}
		if fleetStepTypes[g.byID[to].Type] == "trigger" {
			return nil, fmt.Errorf("a connection leads into a trigger")
		}
		g.next[from] = append(g.next[from], to)
	}
	g.rawNodes, _ = json.Marshal(nodes)
	g.rawConns, _ = json.Marshal(conns)
	if nodes == nil {
		g.rawNodes = json.RawMessage(`[]`)
	}
	if conns == nil {
		g.rawConns = json.RawMessage(`[]`)
	}
	return g, nil
}

// ── Planning ───────────────────────────────────────────────────────────

// wfActionKey is what makes one task of a run: the step itself, not its ID,
// which another workflow of the chain may use too.
type wfActionKey struct {
	step    *wfNode
	variant string
	delay   int
}

// wfAction is a task a workflow run makes.
type wfAction struct {
	name     string
	taskType string
	script   string
	devices  []string
	have     map[string]bool
	delay    int
}

// wfNotice is a "Send alert" or "Send message" step a run reached: what
// goes to the notification channels.
type wfNotice struct {
	alert    bool
	step     string
	message  string
	severity string
	channels []string
	devices  []string
}

// wfPlan is what a workflow run would do: lines to show, problems that
// stop it, and the tasks it makes.
type wfPlan struct {
	s        *Server
	r        *http.Request
	now      time.Time
	lines    []string
	problems []string
	actions  []*wfAction
	notices  []wfNotice
	// responses are the response steps the run reached
	responses []wfResponse
	byKey     map[wfActionKey]*wfAction
	seen      map[int64]bool
	orgID     string
	// hold is the organization a run without a request is held to: the
	// workflow's own, so its schedule reaches no other one's devices
	hold string
	// allowed are the devices in the device scope of the account the run
	// is for (nil for all), outside why the others are left out
	allowed func(string) bool
	outside string
	// event is the alert that started the run, nil for a run a person or
	// a schedule started
	event *WorkflowEvent
}

func (p *wfPlan) say(depth int, format string, args ...any) {
	p.lines = append(p.lines, strings.Repeat("  ", depth)+fmt.Sprintf(format, args...))
}

func (p *wfPlan) problem(depth int, format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	p.problems = append(p.problems, text)
	p.say(depth, "Problem: %s", text)
}

func stepName(n *wfNode) string {
	if n.Label != "" {
		return n.Label
	}
	return n.Type
}

func countDevices(devices []string) string {
	if len(devices) == 1 {
		return "1 device (" + devices[0] + ")"
	}
	shown := devices
	if len(shown) > 10 {
		shown = shown[:10]
	}
	more := ""
	if len(devices) > len(shown) {
		more = fmt.Sprintf(" and %d more", len(devices)-len(shown))
	}
	return fmt.Sprintf("%d devices (%s%s)", len(devices), strings.Join(shown, ", "), more)
}

// planGraph walks a workflow from its triggers (only the one named
// trigger when onlyTrigger is set) and notes what each step does.
func (p *wfPlan) planGraph(name string, g *wfGraph, onlyTrigger string, depth int) {
	triggers := 0
	for i := range g.nodes {
		n := &g.nodes[i]
		if fleetStepTypes[n.Type] != "trigger" || (onlyTrigger != "" && n.ID != onlyTrigger) {
			continue
		}
		triggers++
		targets := n.Config["targets"]
		if isEventTrigger(n.Type) {
			if problem := eventTriggerProblem(n); problem != "" {
				p.problem(depth, "%s: %s", stepName(n), problem)
				continue
			}
			// Only the trigger the event started runs, on the event's
			// device; the others wait for their own alerts
			if p.event == nil || onlyTrigger == "" || n.ID != onlyTrigger {
				p.say(depth, "%s: starts when its alert is raised, on the device the alert is about; not started by this run", stepName(n))
				continue
			}
			p.say(depth, "%s: started by the %s", stepName(n), eventWhat(*p.event))
			targets = p.event.DeviceID
		}
		if targets == "" {
			p.problem(depth, "%s: set the devices it runs on", stepName(n))
			continue
		}
		// A scheduled run has no request: the workflow's organization
		// holds it, as a caller held to it would be
		resolved, terr := p.s.resolveFleetTargets(p.r, targets, fleetTargetOptions{org: p.hold})
		if terr != nil {
			p.problem(depth, "%s: %s", stepName(n), terr.message)
			continue
		}
		switch n.Type {
		case "trigger_schedule":
			if _, err := cron.Parse(n.Config["cron"]); err != nil {
				p.problem(depth, "%s: the cron expression cannot be read (%v)", stepName(n), err)
				continue
			}
		}
		devices, outside := splitByScope(resolved.Devices, p.allowed)
		p.say(depth, "%s: %s", stepName(n), countDevices(devices))
		for _, id := range resolved.Skipped {
			p.say(depth+1, "Left out %s. %s.", id, resolved.SkipReasons[id])
		}
		if len(outside) > 0 {
			p.say(depth+1, "Left out, %s: %s", p.outside, strings.Join(outside, ", "))
		}
		if p.orgID == "" {
			p.orgID = resolved.singleOrg()
		}
		p.walk(name, g, n, devices, 0, depth+1, map[string]bool{n.ID: true})
	}
	if triggers == 0 && onlyTrigger == "" {
		p.problem(depth, "%s has no trigger to start from", name)
	}
}

// walk plans the steps after node for devices.
func (p *wfPlan) walk(name string, g *wfGraph, from *wfNode, devices []string, delay, depth int, path map[string]bool) {
	for _, id := range g.next[from.ID] {
		n := g.byID[id]
		if path[id] {
			p.say(depth, "%s: already on this path, not run twice", stepName(n))
			continue
		}
		next, nextDelay, stop := p.step(name, n, devices, delay, depth)
		if stop {
			continue
		}
		inner := make(map[string]bool, len(path)+1)
		for k := range path {
			inner[k] = true
		}
		inner[id] = true
		p.walk(name, g, n, next, nextDelay, depth+1, inner)
	}
}

const networkThresholdProblem = "network thresholds are unavailable. Choose CPU, RAM or disk."

var fleetServiceName = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,128}$`)

// osFamily is windows, linux or macos from what the device said it runs.
func osFamily(p *db.Peer) string {
	text := strings.ToLower(p.OS)
	switch {
	case strings.Contains(text, "windows"):
		return "windows"
	case strings.Contains(text, "mac") || strings.Contains(text, "darwin"):
		return "macos"
	case strings.Contains(text, "linux") || strings.Contains(text, "ubuntu") || strings.Contains(text, "debian") ||
		strings.Contains(text, "fedora") || strings.Contains(text, "centos") || strings.Contains(text, "suse"):
		return "linux"
	}
	return ""
}

func compare(value float64, op string, limit float64) bool {
	switch op {
	case ">":
		return value > limit
	case "<":
		return value < limit
	case ">=":
		return value >= limit
	case "<=":
		return value <= limit
	case "==":
		return value == limit
	}
	return false
}

func clockMinutes(text string) (int, bool) {
	h, m, ok := strings.Cut(text, ":")
	hour, err1 := strconv.Atoi(h)
	minute, err2 := strconv.Atoi(m)
	if !ok || err1 != nil || err2 != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, false
	}
	return hour*60 + minute, true
}

// step plans one step. It returns the devices and delay the steps after
// it get, and stop when nothing after it runs.
func (p *wfPlan) step(name string, n *wfNode, devices []string, delay, depth int) ([]string, int, bool) {
	label := stepName(n)
	if len(devices) == 0 {
		p.say(depth, "%s: no devices left, skipped", label)
		return nil, delay, true
	}
	peers, _ := p.s.db.GetPeersByIDs(devices)
	switch n.Type {
	case "cond_os":
		want := strings.ToLower(n.Config["os"])
		if want == "" || want == "any" {
			p.say(depth, "%s: any system, %s", label, countDevices(devices))
			return devices, delay, false
		}
		var kept []string
		for _, id := range devices {
			if peer := peers[id]; peer != nil && osFamily(peer) == want {
				kept = append(kept, id)
			}
		}
		if len(kept) == 0 {
			p.say(depth, "%s: no device runs %s", label, want)
			return nil, delay, true
		}
		p.say(depth, "%s: %s on %s", label, countDevices(kept), want)
		return kept, delay, false

	case "cond_threshold":
		metric, op := n.Config["metric"], n.Config["operator"]
		limit, err := strconv.ParseFloat(n.Config["value"], 64)
		if op == "" {
			op = ">"
		}
		if err != nil {
			p.problem(depth, "%s: the value %q is no number", label, n.Config["value"])
			return nil, delay, true
		}
		if strings.EqualFold(strings.TrimSpace(metric), "network") {
			p.problem(depth, "%s: %s", label, networkThresholdProblem)
			return nil, delay, true
		}
		var kept []string
		for _, id := range devices {
			m, err := p.s.db.GetLatestPeerMetric(id)
			if err != nil || m == nil {
				continue
			}
			var v *float64
			switch metric {
			case "cpu":
				v = m.CPU
			case "ram":
				v = m.Memory
			case "disk":
				v = m.Disk
			}
			if v != nil && compare(*v, op, limit) {
				kept = append(kept, id)
			}
		}
		if len(kept) == 0 {
			p.say(depth, "%s: no device has %s %s %s right now", label, metric, op, n.Config["value"])
			return nil, delay, true
		}
		p.say(depth, "%s: %s with %s %s %s", label, countDevices(kept), metric, op, n.Config["value"])
		return kept, delay, false

	case "cond_time_window":
		start, ok1 := clockMinutes(n.Config["start_time"])
		end, ok2 := clockMinutes(n.Config["end_time"])
		if !ok1 || !ok2 {
			p.problem(depth, "%s: From and Until are times like 08:00", label)
			return nil, delay, true
		}
		local := p.now.Add(time.Duration(delay) * time.Second).In(serverzone.Location())
		minute := local.Hour()*60 + local.Minute()
		inside := minute >= start && minute < end
		if start > end {
			inside = minute >= start || minute < end
		}
		if days := n.Config["days"]; days != "" {
			dayOK := false
			for _, d := range strings.Split(days, ",") {
				if v, err := strconv.Atoi(strings.TrimSpace(d)); err == nil && v == int(local.Weekday()) {
					dayOK = true
				}
			}
			inside = inside && dayOK
		}
		if !inside {
			p.say(depth, "%s: outside the time window now (%s), the steps after it do not run", label, humanize.System(serverzone.Location()).DateTimeZone(local))
			return nil, delay, true
		}
		p.say(depth, "%s: inside the time window", label)
		return devices, delay, false

	case "transform_delay":
		seconds, err := strconv.Atoi(n.Config["seconds"])
		if n.Config["seconds"] == "" {
			seconds, err = 10, nil
		}
		if err != nil || seconds < 0 || seconds > 86400 {
			p.problem(depth, "%s: wait 0 to 86400 seconds", label)
			return nil, delay, true
		}
		p.say(depth, "%s: the steps after it start %d seconds later", label, seconds)
		return devices, delay + seconds, false

	case "transform_parse", "transform_filter":
		p.say(depth, "%s: not run; it works on outputs, which come back later. The devices go on unchanged", label)
		return devices, delay, false

	case "result_log":
		p.say(depth, "%s: the output of each device is kept with its task", label)
		return devices, delay, false

	case "result_alert", "action_message":
		// Both go to the notification channels (Settings, Integrations):
		// the ones picked in the step, or without a pick every channel
		// that takes the workflows' alerts or messages.
		notice := wfNotice{alert: n.Type == "result_alert", step: label, message: strings.TrimSpace(n.Config["message"]),
			channels: wfChannelIDs(n.Config["channels"]), devices: devices}
		what := "a message"
		if notice.alert {
			what = "an alert"
			switch sev := strings.ToLower(strings.TrimSpace(n.Config["severity"])); sev {
			case "info", "warning", "critical":
				notice.severity = sev
			case "":
				notice.severity = "warning"
			default:
				p.problem(depth, "%s: the severity is info, warning or critical", label)
				return nil, delay, true
			}
		}
		if notice.message == "" {
			if !notice.alert {
				p.problem(depth, "%s: enter the message to send", label)
				return nil, delay, true
			}
			notice.message = label
		}
		if len(notice.message) > 2000 {
			p.problem(depth, "%s: the message has more than 2000 characters", label)
			return nil, delay, true
		}
		p.notices = append(p.notices, notice)
		to := "every notification channel that takes workflow " + map[bool]string{true: "alerts", false: "messages"}[notice.alert]
		if len(notice.channels) == 1 {
			to = "1 notification channel"
		} else if len(notice.channels) > 1 {
			to = fmt.Sprintf("%d notification channels", len(notice.channels))
		}
		if delay > 0 {
			p.say(depth, "%s: sends %s to %s when the run starts (a wait before it delays tasks only)", label, what, to)
		} else {
			p.say(depth, "%s: sends %s to %s", label, what, to)
		}
		return devices, delay, false

	case "result_chain":
		id, err := strconv.ParseInt(n.Config["workflow_id"], 10, 64)
		if err != nil || id <= 0 {
			p.problem(depth, "%s: set the ID of the workflow to start", label)
			return nil, delay, true
		}
		if p.seen[id] || len(p.seen) >= fleetMaxChain+1 {
			p.problem(depth, "%s: workflow %d is already running in this chain, or the chain is too long", label, id)
			return nil, delay, true
		}
		other, err := p.s.db.Fleet().GetFleetWorkflow(id)
		if err == nil && p.r != nil {
			var reach *fleetReach
			if reach, err = p.s.fleetReachOf(p.r); err == nil && !reach.workflow(other) {
				err = db.ErrFleetNotFound
			}
		}
		if err != nil {
			p.problem(depth, "%s: there is no workflow %d", label, id)
			return nil, delay, true
		}
		g, err := parseWorkflow(json.RawMessage(other.Nodes), json.RawMessage(other.Connections))
		if err != nil {
			p.problem(depth, "%s: workflow %d cannot be read (%v)", label, id, err)
			return nil, delay, true
		}
		p.seen[id] = true
		p.say(depth, "%s: starts workflow %d %q with its own triggers", label, id, other.Name)
		p.planGraph(other.Name, g, "", depth+1)
		return devices, delay, false
	}

	if kind := wfResponseKinds[n.Type]; kind != "" {
		return p.responseStep(n, kind, devices, delay, depth)
	}

	// Actions
	switch n.Type {
	case "action_script":
		if n.Config["script"] == "" {
			p.problem(depth, "%s: enter the script", label)
			return nil, delay, true
		}
		p.addAction(name, n, "", "script", n.Config["script"], devices, delay, depth)
	case "action_install":
		pkg := n.Config["package"]
		if pkg == "" {
			p.problem(depth, "%s: enter the package or the installer's address", label)
			return nil, delay, true
		}
		if strings.Contains(pkg, "://") && !strings.HasPrefix(strings.ToLower(pkg), "https://") {
			p.problem(depth, "%s: an installer is downloaded over https only", label)
			return nil, delay, true
		}
		p.addAction(name, n, "", "install", pkg, devices, delay, depth)
	case "action_file_deploy":
		src, dst := n.Config["source"], n.Config["destination"]
		if !strings.HasPrefix(strings.ToLower(src), "https://") {
			p.problem(depth, "%s: the source is an https address", label)
			return nil, delay, true
		}
		if !fleetAbsolutePath(dst) {
			p.problem(depth, "%s: the destination is an absolute path", label)
			return nil, delay, true
		}
		spec, _ := json.Marshal(map[string]string{"url": src, "path": dst})
		p.addAction(name, n, "", "file_deploy", string(spec), devices, delay, depth)
	case "action_restart":
		service := n.Config["service"]
		if !fleetServiceName.MatchString(service) {
			p.problem(depth, "%s: enter the service's name (letters, digits, . _ @ -)", label)
			return nil, delay, true
		}
		byFamily := map[string][]string{}
		var unknown []string
		for _, id := range devices {
			family := ""
			if peer := peers[id]; peer != nil {
				family = osFamily(peer)
			}
			if family == "" {
				unknown = append(unknown, id)
				continue
			}
			byFamily[family] = append(byFamily[family], id)
		}
		scripts := map[string]string{
			"windows": "Restart-Service -Name '" + service + "' -Force",
			"linux":   "systemctl restart '" + service + "'",
			"macos":   "launchctl kickstart -k 'system/" + service + "'",
		}
		for _, family := range []string{"windows", "linux", "macos"} {
			if ids := byFamily[family]; len(ids) > 0 {
				p.addAction(name, n, family, "script", scripts[family], ids, delay, depth)
			}
		}
		if len(unknown) > 0 {
			p.say(depth+1, "Left out, their system is not known: %s", strings.Join(unknown, ", "))
		}
	}
	return devices, delay, false
}

// addAction notes a task for the step, or adds devices to the one a
// second path to the same step made.
func (p *wfPlan) addAction(name string, n *wfNode, variant, taskType, script string, devices []string, delay, depth int) {
	key := wfActionKey{step: n, variant: variant, delay: delay}
	a := p.byKey[key]
	if a == nil {
		if len(p.actions) >= fleetMaxActions {
			p.problem(depth, "a run makes at most %d tasks", fleetMaxActions)
			return
		}
		taskName := name + ": " + stepName(n)
		if variant != "" {
			taskName += " (" + variant + ")"
		}
		a = &wfAction{name: taskName, taskType: taskType, script: script, delay: delay, have: map[string]bool{}}
		p.byKey[key] = a
		p.actions = append(p.actions, a)
	}
	for _, d := range devices {
		if !a.have[d] {
			a.have[d] = true
			a.devices = append(a.devices, d)
		}
	}
	when := "right away"
	if delay > 0 {
		when = fmt.Sprintf("after %d seconds", delay)
	}
	p.say(depth, "%s: a %s task on %s, %s", stepName(n), taskType, countDevices(devices), when)
}

// A group or organization may resolve to more IDs than a stored task accepts.
// Split before counting the dry run or performing any actions, including delayed tasks.
func (p *wfPlan) splitTargets() {
	var batches []*wfAction
	for _, a := range p.actions {
		for ids := range slices.Chunk(a.devices, fleetMaxTargets) {
			part := *a
			part.devices = ids
			batches = append(batches, &part)
		}
	}
	if len(batches) > fleetMaxActions {
		p.problem(0, "a run makes at most %d tasks", fleetMaxActions)
	}
	p.actions = batches
}

// runWorkflow plans the workflow and, unless dry, makes and starts its
// tasks. It returns the output text, the task ids and the problems. The
// run keeps to the device scope of actor ("schedule:<account>" for a
// schedule's run), workflows it starts included.
func (s *Server) runWorkflow(r *http.Request, actor string, wf *db.FleetWorkflow, g *wfGraph, onlyTrigger string, dry bool) (string, []int64, []string) {
	return s.runWorkflowFor(r, actor, wf, g, onlyTrigger, dry, nil)
}

// runWorkflowFor is runWorkflow for a run an event started: the trigger
// onlyTrigger runs on the event's device.
func (s *Server) runWorkflowFor(r *http.Request, actor string, wf *db.FleetWorkflow, g *wfGraph, onlyTrigger string, dry bool, event *WorkflowEvent) (string, []int64, []string) {
	now := s.now()
	p := &wfPlan{s: s, r: r, now: now, byKey: map[wfActionKey]*wfAction{}, seen: map[int64]bool{}, event: event}
	allowed, outside, err := s.fleetOutsideScope(fleetAccount(actor, ""))
	if err != nil {
		p.problem(0, "%v", err)
		p.say(0, "Nothing started because of the problems above.")
		return strings.Join(p.lines, "\n"), nil, p.problems
	}
	p.allowed, p.outside = allowed, outside
	if wf.ID > 0 {
		p.seen[wf.ID] = true
	}
	if r != nil {
		p.orgID = fleetOrgOf(r)
	} else {
		p.hold = wf.OrgID
	}
	if p.orgID == "" {
		p.orgID = wf.OrgID
	}
	name := wf.Name
	if name == "" {
		name = "Workflow"
	}
	p.planGraph(name, g, onlyTrigger, 0)
	p.splitTargets()
	if len(p.actions) == 0 && len(p.problems) == 0 && len(p.responses) == 0 {
		p.say(0, "Nothing to run: no step after the trigger makes a task.")
	}
	s.keepReachedChannels(actor, p)
	var ids []int64
	if dry || len(p.problems) > 0 {
		if dry {
			p.say(0, "Dry run: %d tasks would start. Nothing was sent to the devices.", len(p.actions))
		} else {
			p.say(0, "Nothing started because of the problems above.")
		}
		return strings.Join(p.lines, "\n"), ids, p.problems
	}
	s.sendWorkflowNotices(actor, wf, name, p)
	s.showWorkflowMessages(actor, wf, name, p)
	s.takeWorkflowResponses(actor, wf, name, p)
	fleet := s.db.Fleet()
	for _, a := range p.actions {
		task := &db.FleetTask{
			OrgID: p.orgID, Name: a.name, Type: a.taskType, Targets: strings.Join(a.devices, ", "),
			ScheduleType: "immediate", Script: a.script, Timeout: 300, CreatedBy: actor, WorkflowID: wf.ID,
		}
		if a.delay > 0 {
			at := now.Add(time.Duration(a.delay) * time.Second).UTC().Format(time.RFC3339)
			task.ScheduleType, task.ScheduleValue, task.NextRun = "once", at, at
		}
		if err := fleet.CreateFleetTask(task); err != nil {
			p.problem(0, "Could not make the task %q: %v", a.name, err)
			continue
		}
		ids = append(ids, task.ID)
		if a.delay > 0 {
			// The date and time in the server's time zone, with the zone's
			// short name: "starts at 15 Mar 2026, 00:30 NZDT."
			starts := now.Add(time.Duration(a.delay) * time.Second)
			p.say(0, "Task #%d %q starts at %s.", task.ID, a.name, humanize.System(serverzone.Location()).DateTimeZone(starts))
			continue
		}
		queued, _, err := s.runFleetTask(actor, task, "", nil)
		if err != nil {
			p.problem(0, "Task #%d %q could not start: %v", task.ID, a.name, err)
			continue
		}
		p.say(0, "Task #%d %q queued on %d devices; each runs it with its next check-in.", task.ID, a.name, queued)
	}
	return strings.Join(p.lines, "\n"), ids, p.problems
}

// wfChannelIDs reads the channels a step names: IDs separated by commas.
func wfChannelIDs(raw string) []string {
	var out []string
	for _, id := range strings.Split(raw, ",") {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// keepReachedChannels leaves out the picked channels the run's account may
// not send to, such as another organization's, and says so in the run's
// lines. When that can't be read, no picked channel gets anything. It names
// the channels whose limit doesn't take in the step as well: they would get
// nothing.
func (s *Server) keepReachedChannels(actor string, p *wfPlan) {
	account := fleetAccount(actor, "")
	for i := range p.notices {
		n := &p.notices[i]
		outside, err := s.fleetChannelsOutside(p.r, account, n.channels)
		if err != nil {
			log.Printf("[fleet] channels of the workflow step %q: %v", n.step, err)
			p.say(0, "%s: not sent to the picked channels: the server can't tell which ones %s reaches", n.step, account)
			n.channels = nil
			continue
		}
		if len(outside) > 0 {
			n.channels = without(n.channels, outside)
			p.say(0, "%s: not sent to %d of the picked channels: they are limited to devices %s has no access to", n.step, len(outside), account)
		}
		unfit, err := s.fleetChannelsUnfit(p.orgID, n.devices, n.channels)
		if err != nil {
			// The delivery reads the limits again
			log.Printf("[fleet] channels of the workflow step %q: %v", n.step, err)
			continue
		}
		if len(unfit) > 0 {
			n.channels = without(n.channels, unfit)
			p.say(0, "%s: not sent to %d of the picked channels: they are limited to an organization or devices this step isn't about", n.step, len(unfit))
		}
	}
}

// without is ids without the ones in out.
func without(ids, out []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return slices.Contains(out, id) })
}

// refuseOutsideChannels refuses steps that name a channel the caller may
// not send to, and reports whether it did. A channel the workflow had
// already stays; a run leaves it out (keepReachedChannels).
func (s *Server) refuseOutsideChannels(w http.ResponseWriter, r *http.Request, g *wfGraph, wf *db.FleetWorkflow) bool {
	had := map[string]bool{}
	if old, err := parseWorkflow(json.RawMessage(wf.Nodes), json.RawMessage(wf.Connections)); err == nil && wf.ID != 0 {
		for _, n := range old.nodes {
			for _, id := range stepChannels(n.Type, n.Config) {
				had[id] = true
			}
		}
	}
	for i := range g.nodes {
		n := &g.nodes[i]
		var picked []string
		for _, id := range stepChannels(n.Type, n.Config) {
			if !had[id] {
				picked = append(picked, id)
			}
		}
		outside, err := s.fleetChannelsOutside(r, actorFromCtx(r), picked)
		if err != nil {
			writeInternalError(w, err, "workflow step channels")
			return true
		}
		if len(outside) > 0 {
			writeJSON(w, http.StatusForbidden, map[string]any{"success": false, "code": "step_channel",
				"error": "The workflow cannot be saved: " + stepName(n) + ": a picked channel is limited to devices you have no access to"})
			return true
		}
	}
	return false
}

// stepChannels are the channels a step picks, none for a step that sends
// nothing to channels.
func stepChannels(kind string, config map[string]string) []string {
	if kind != "result_alert" && kind != "action_message" {
		return nil
	}
	return wfChannelIDs(config["channels"])
}

// sendWorkflowNotices publishes the "Send alert" and "Send message" steps
// of a run on the event bus. The console's integrations deliver them to
// the notification channels.
func (s *Server) sendWorkflowNotices(actor string, wf *db.FleetWorkflow, name string, p *wfPlan) {
	if s.eventBus == nil {
		if len(p.notices) > 0 {
			p.say(0, "Alerts and messages were not sent: this server has no notification channels.")
		}
		return
	}
	for _, n := range p.notices {
		ty := events.EventWorkflowMessage
		if n.alert {
			ty = events.EventWorkflowAlert
		}
		id := ""
		if wf.ID > 0 {
			id = strconv.FormatInt(wf.ID, 10)
		}
		s.eventBus.Publish(events.Event{Type: ty, Data: map[string]string{
			"workflow_id": id, "workflow": name, "step": n.step, "message": n.message, "severity": n.severity,
			"devices": strings.Join(n.devices, ", "), "channels": strings.Join(n.channels, ","),
			"org_id": p.orgID, "started_by": actor,
		}})
	}
}

// showWorkflowMessages shows each "Send message" step on its devices as
// well (docs/device-response.md 3.3): in a window the signed-in user
// confirms, titled with the workflow's name. A device whose NeoDesk can't
// show one is named in the run's lines, and gets nothing.
func (s *Server) showWorkflowMessages(actor string, wf *db.FleetWorkflow, name string, p *wfPlan) {
	account := fleetAccount(actor, "")
	may, err := s.fleetAccountHolds(p.r, account, auth.PermDeviceRespond)
	if err != nil || !may {
		for _, n := range p.notices {
			if !n.alert && len(n.devices) > 0 {
				p.say(0, "%s: not shown on the devices: %s may not message devices (%s)", n.step, account, auth.PermDeviceRespond)
			}
		}
		return
	}
	title := strings.TrimSpace(name)
	if r := []rune(title); len(r) > responseTitleMax {
		title = string(r[:responseTitleMax])
	}
	alert := ""
	if p.event != nil {
		alert = eventWhat(*p.event)
	}
	for _, n := range p.notices {
		if n.alert || len(n.devices) == 0 {
			continue
		}
		text := n.message
		if r := []rune(text); len(r) > responseTextMax {
			text = string(r[:responseTextMax])
		}
		// A message goes through the gate of automatic actions: the
		// account's device scope at this moment and the actions' caps
		shown, cannot := 0, []string{}
		for _, device := range n.devices {
			res := s.RunAutoResponse(AutoResponse{req: p.r, DeviceID: device, Kind: db.ResponseMessage, Account: account,
				Source: workflowSource(wf), SourceName: name, Alert: alert, Title: title, Text: text})
			switch {
			case res.Outcome == db.ResponseAutoIssued:
				shown++
			case res.Outcome == db.ResponseAutoSkipped && strings.HasPrefix(res.Reason, "capability missing"):
				cannot = append(cannot, device)
			default:
				p.say(0, "%s: not shown on %s: %s", n.step, device, res.Reason)
			}
		}
		if shown > 0 {
			p.say(0, "%s: the message is shown on %d devices", n.step, shown)
		}
		if len(cannot) > 0 {
			p.say(0, "%s: not shown on %s: their NeoDesk can't show messages", n.step, strings.Join(cannot, ", "))
		}
	}
}

// ── Routes ─────────────────────────────────────────────────────────────

func (s *Server) fleetWorkflowFor(w http.ResponseWriter, r *http.Request) *db.FleetWorkflow {
	id, ok := fleetPathID(w, r, "workflowId", "Workflow")
	if !ok {
		return nil
	}
	reach, ok := s.fleetReachFor(w, r)
	if !ok {
		return nil
	}
	wf, err := s.db.Fleet().GetFleetWorkflow(id)
	if errors.Is(err, db.ErrFleetNotFound) || (err == nil && !reach.workflow(wf)) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Workflow not found"})
		return nil
	}
	if err != nil {
		writeInternalError(w, err, "load fleet workflow")
		return nil
	}
	return wf
}

// fleetWorkflowJSON is a saved workflow with its steps as JSON.
func fleetWorkflowJSON(wf *db.FleetWorkflow) map[string]any {
	return map[string]any{
		"id": wf.ID, "org_id": wf.OrgID, "name": wf.Name, "created_by": wf.CreatedBy, "updated_by": wf.UpdatedBy,
		"created_at": wf.CreatedAt, "updated_at": wf.UpdatedAt,
		"nodes": json.RawMessage(wf.Nodes), "connections": json.RawMessage(wf.Connections),
	}
}

func (s *Server) handleListFleetWorkflows(w http.ResponseWriter, r *http.Request) {
	list, err := s.db.Fleet().ListFleetWorkflows(fleetOrgOf(r))
	if err != nil {
		writeInternalError(w, err, "list fleet workflows")
		return
	}
	reach, ok := s.fleetReachFor(w, r)
	if !ok {
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, wf := range list {
		if !reach.workflow(wf) {
			continue
		}
		var nodes []json.RawMessage
		_ = json.Unmarshal([]byte(wf.Nodes), &nodes)
		out = append(out, map[string]any{"id": wf.ID, "name": wf.Name, "created_by": wf.CreatedBy, "updated_by": wf.UpdatedBy,
			"created_at": wf.CreatedAt, "updated_at": wf.UpdatedAt, "steps": len(nodes)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "workflows": out})
}

// workflowBody reads name, nodes and connections.
type workflowBody struct {
	Name        *string         `json:"name"`
	Nodes       json.RawMessage `json:"nodes"`
	Connections json.RawMessage `json:"connections"`
	CreatedBy   string          `json:"created_by"`
	DryRun      bool            `json:"dry_run"`
}

func readWorkflowBody(w http.ResponseWriter, r *http.Request) (*workflowBody, bool) {
	var body workflowBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024*1024)).Decode(&body); err != nil {
		badFleetRequest(w, "The request needs a JSON object")
		return nil, false
	}
	return &body, true
}

// workflowResponseSteps are the step types that act on devices as a
// response action, with the permission each needs (W78).
var workflowResponseSteps = map[string]string{
	"action_message":        auth.PermDeviceRespond,
	"action_end_sessions":   auth.PermDeviceRespond,
	"action_block_sessions": auth.PermDeviceRespond,
	"action_lock":           auth.PermDeviceRespond,
	"action_isolate":        auth.PermDeviceIsolate,
	"action_release":        auth.PermDeviceIsolate,
	// Wazuh's stock commands drop traffic, cut routes or disable accounts
	"action_wazuh_ar": auth.PermDeviceIsolate,
}

// refuseResponseSteps refuses a workflow whose response steps account
// may not take, and reports whether it did.
func (s *Server) refuseResponseSteps(w http.ResponseWriter, r *http.Request, g *wfGraph, account, what string) bool {
	for _, n := range g.nodes {
		perm := workflowResponseSteps[n.Type]
		if perm == "" {
			continue
		}
		ok, err := s.fleetAccountHolds(r, account, perm)
		if err != nil {
			writeInternalError(w, err, "workflow step permission")
			return true
		}
		if !ok {
			writeJSON(w, http.StatusForbidden, map[string]any{"success": false, "code": "step_permission", "permission": perm,
				"error": "Only an account that may take this response action (" + perm + ") can " + what + " a workflow with this step"})
			return true
		}
	}
	return false
}

// refuseOutsideSteps refuses steps the caller sends when their triggers name
// devices outside its device scope, and reports whether it did.
func (s *Server) refuseOutsideSteps(w http.ResponseWriter, r *http.Request, g *wfGraph) bool {
	reach, ok := s.fleetReachFor(w, r)
	if ok && !reach.steps(g, true, map[int64]bool{}, fleetMaxChain) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Device is outside your device scope"})
		return true
	}
	return !ok
}

func (s *Server) saveWorkflowFrom(w http.ResponseWriter, r *http.Request, body *workflowBody, wf *db.FleetWorkflow) bool {
	if body.Name != nil || wf.ID == 0 {
		name := ""
		if body.Name != nil {
			name = strings.TrimSpace(*body.Name)
		}
		if name == "" {
			badFleetRequest(w, "Enter a name")
			return false
		}
		if len(name) > 120 {
			badFleetRequest(w, "The name is longer than 120 characters")
			return false
		}
		wf.Name = name
	}
	if body.Nodes == nil && body.Connections == nil && wf.ID != 0 {
		// Whoever changes a workflow becomes the account it runs as: a
		// new name alone needs its response steps' permissions too
		g, err := parseWorkflow(json.RawMessage(wf.Nodes), json.RawMessage(wf.Connections))
		if err == nil && s.refuseResponseSteps(w, r, g, actorFromCtx(r), "save") {
			return false
		}
	}
	if body.Nodes != nil || body.Connections != nil || wf.ID == 0 {
		nodes, conns := body.Nodes, body.Connections
		if nodes == nil {
			nodes = json.RawMessage(wf.Nodes)
		}
		if conns == nil {
			conns = json.RawMessage(wf.Connections)
		}
		g, err := parseWorkflow(nodes, conns)
		if err != nil {
			badFleetRequest(w, "The workflow cannot be saved: "+err.Error())
			return false
		}
		for i := range g.nodes {
			n := &g.nodes[i]
			if n.Type == "cond_threshold" && strings.EqualFold(strings.TrimSpace(n.Config["metric"]), "network") {
				badFleetRequest(w, "The workflow cannot be saved: "+stepName(n)+": "+networkThresholdProblem)
				return false
			}
			if problem := responseStepProblem(n); problem != "" {
				badFleetRequest(w, "The workflow cannot be saved: "+stepName(n)+": "+problem)
				return false
			}
			if isEventTrigger(n.Type) {
				if problem := eventTriggerProblem(n); problem != "" {
					badFleetRequest(w, "The workflow cannot be saved: "+stepName(n)+": "+problem)
					return false
				}
			}
		}
		// The account that saves is the session's or the token's, never
		// one the body names
		if s.refuseResponseSteps(w, r, g, actorFromCtx(r), "save") || s.refuseOutsideSteps(w, r, g) || s.refuseOutsideChannels(w, r, g, wf) {
			return false
		}
		wf.Nodes, wf.Connections = string(g.rawNodes), string(g.rawConns)
	}
	return true
}

func (s *Server) handleCreateFleetWorkflow(w http.ResponseWriter, r *http.Request) {
	body, ok := readWorkflowBody(w, r)
	if !ok {
		return
	}
	wf := &db.FleetWorkflow{OrgID: fleetOrgOf(r)}
	if !s.saveWorkflowFrom(w, r, body, wf) {
		return
	}
	wf.CreatedBy = fleetCreator(r, fleetBody{"created_by": body.CreatedBy})
	if err := s.db.Fleet().CreateFleetWorkflow(wf); err != nil {
		writeInternalError(w, err, "create fleet workflow")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"success": true, "id": wf.ID, "data": fleetWorkflowJSON(wf)})
}

func (s *Server) handleGetFleetWorkflow(w http.ResponseWriter, r *http.Request) {
	wf := s.fleetWorkflowFor(w, r)
	if wf == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": fleetWorkflowJSON(wf)})
}

func (s *Server) handleUpdateFleetWorkflow(w http.ResponseWriter, r *http.Request) {
	wf := s.fleetWorkflowFor(w, r)
	if wf == nil {
		return
	}
	body, ok := readWorkflowBody(w, r)
	if !ok {
		return
	}
	if !s.saveWorkflowFrom(w, r, body, wf) {
		return
	}
	wf.UpdatedBy = fleetEditor(r)
	if err := s.db.Fleet().UpdateFleetWorkflow(wf); err != nil {
		writeInternalError(w, err, "update fleet workflow")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "id": wf.ID, "data": fleetWorkflowJSON(wf)})
}

func (s *Server) handleDeleteFleetWorkflow(w http.ResponseWriter, r *http.Request) {
	wf := s.fleetWorkflowFor(w, r)
	if wf == nil {
		return
	}
	if err := s.db.Fleet().DeleteFleetWorkflow(wf.ID); err != nil {
		writeInternalError(w, err, "delete fleet workflow")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

// handleExecuteFleetWorkflow runs a workflow, or with dry_run says what it
// would run. The steps of the body count when it has them (the builder
// sends what is on the canvas, saved or not); "draft" is a workflow that
// was never saved.
func (s *Server) handleExecuteFleetWorkflow(w http.ResponseWriter, r *http.Request) {
	var wf *db.FleetWorkflow
	if r.PathValue("workflowId") == "draft" {
		wf = &db.FleetWorkflow{OrgID: fleetOrgOf(r), Nodes: "[]", Connections: "[]"}
	} else if wf = s.fleetWorkflowFor(w, r); wf == nil {
		return
	}
	body, ok := readWorkflowBody(w, r)
	if !ok {
		return
	}
	nodes, conns := json.RawMessage(wf.Nodes), json.RawMessage(wf.Connections)
	if body.Nodes != nil {
		nodes, conns = body.Nodes, body.Connections
	}
	if body.Name != nil && strings.TrimSpace(*body.Name) != "" && wf.ID == 0 {
		wf.Name = strings.TrimSpace(*body.Name)
	}
	g, err := parseWorkflow(nodes, conns)
	if err != nil {
		badFleetRequest(w, "The workflow cannot be run: "+err.Error())
		return
	}
	// The run is the session's or the token's account, never one the body
	// names: its permissions, and a token's own, decide the response steps
	// (W78, W95). Each step checks them again as it runs, chained
	// workflows' steps included
	actor := actorFromCtx(r)
	if !body.DryRun && s.refuseResponseSteps(w, r, g, actor, "run") || body.Nodes != nil && s.refuseOutsideSteps(w, r, g) {
		return
	}
	output, ids, problems := s.runWorkflow(r, actor, wf, g, "", body.DryRun)
	if ids == nil {
		ids = []int64{}
	}
	status := "ok"
	if len(problems) > 0 {
		status = "problems"
	}
	if wf.ID > 0 {
		taskIDs, _ := json.Marshal(ids)
		_ = s.db.Fleet().AddFleetWorkflowRun(&db.FleetWorkflowRun{WorkflowID: wf.ID, DryRun: body.DryRun, Status: status,
			Output: output, TaskIDs: string(taskIDs), StartedBy: actor})
	}
	if !body.DryRun && (len(problems) == 0 || len(ids) > 0) {
		taskIDs, _ := json.Marshal(ids)
		s.auditFleet(r, audit.ActionFleetWorkflowRun, strconv.FormatInt(wf.ID, 10), map[string]string{
			"name": wf.Name, "tasks": string(taskIDs)})
	}
	// Once a task was made the answer is no refusal, even with problems:
	// running the workflow again would send the started tasks twice
	if len(problems) > 0 && !body.DryRun && len(ids) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": strings.Join(problems, "; "), "output": output, "problems": problems})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "dry_run": body.DryRun, "output": output,
		"tasks": ids, "problems": nonNil(problems)})
}

func (s *Server) handleFleetWorkflowHistory(w http.ResponseWriter, r *http.Request) {
	wf := s.fleetWorkflowFor(w, r)
	if wf == nil {
		return
	}
	runs, err := s.db.Fleet().ListFleetWorkflowRuns(wf.ID, 50)
	if err != nil {
		writeInternalError(w, err, "fleet workflow history")
		return
	}
	out := make([]map[string]any, len(runs))
	for i, run := range runs {
		out[i] = map[string]any{"id": run.ID, "workflow_id": run.WorkflowID, "dry_run": run.DryRun, "status": run.Status,
			"output": run.Output, "tasks": json.RawMessage(run.TaskIDs), "started_by": run.StartedBy, "created_at": run.CreatedAt}
		// A run an alert started names its trigger and the alert's device
		if run.TriggerID != "" && !strings.HasPrefix(run.EventID, "schedule:") {
			out[i]["trigger_id"], out[i]["device_id"] = run.TriggerID, run.DeviceID
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "history": out})
}

// runScheduledWorkflows starts the branches of the schedule triggers whose
// cron expression matches this minute in the server's time zone, once
// per minute.
func (s *Server) runScheduledWorkflows(now time.Time) {
	list, err := s.db.Fleet().ListFleetWorkflows("")
	if err != nil {
		return
	}
	local := now.In(serverzone.Location())
	minute := local.Format("2006-01-02T15:04")
	for _, wf := range list {
		if !strings.Contains(wf.Nodes, "trigger_schedule") {
			continue
		}
		g, err := parseWorkflow(json.RawMessage(wf.Nodes), json.RawMessage(wf.Connections))
		if err != nil {
			continue
		}
		for _, n := range g.nodes {
			if n.Type != "trigger_schedule" {
				continue
			}
			sched, err := cron.Parse(n.Config["cron"])
			if err != nil || !sched.Due(local) {
				continue
			}
			actor := fleetSchedulePrefix + fleetAccount(wf.CreatedBy, wf.UpdatedBy)
			// The hour the clocks repeat in autumn starts a daily workflow
			// once, and one that runs in every hour again
			at := minute
			if sched.EveryHour() {
				at = local.Format("2006-01-02T15:04Z07:00")
			}
			run := &db.FleetWorkflowRun{WorkflowID: wf.ID, StartedBy: actor,
				TriggerID: n.ID, EventID: "schedule:" + at}
			if err := s.db.Fleet().ClaimFleetEventRun(run, now, func(int, int) string { return "" }); err != nil {
				if !errors.Is(err, db.ErrFleetRunExists) {
					log.Printf("[fleet] claim schedule %d: %v", wf.ID, err)
				}
				continue
			}
			output, ids, problems := s.runWorkflow(nil, actor, wf, g, n.ID, false)
			status := "ok"
			if len(problems) > 0 {
				status = "problems"
				log.Printf("[fleet] scheduled workflow %d: %s", wf.ID, strings.Join(problems, "; "))
			}
			if ids == nil {
				ids = []int64{}
			}
			taskIDs, _ := json.Marshal(ids)
			run.Status, run.Output, run.TaskIDs = status, output, string(taskIDs)
			if err := s.db.Fleet().FinishFleetEventRun(run); err != nil {
				log.Printf("[fleet] finish schedule %d: %v", wf.ID, err)
			}
		}
	}
}
