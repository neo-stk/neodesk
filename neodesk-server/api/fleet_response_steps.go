package api

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// The response steps of a workflow: each takes its action on the devices
// that reach it (the alert's device in a run an alert started) or on the
// devices it names, through RunAutoResponse: the account the workflow
// runs for needs the action's permission at every run, a device that
// can't take it is skipped, and isolation is fenced.
var wfResponseKinds = map[string]string{
	"action_end_sessions":   db.ResponseEndSessions,
	"action_block_sessions": db.ResponseBlockSessions,
	"action_lock":           db.ResponseLockScreen,
	"action_isolate":        db.ResponseIsolate,
	"action_release":        db.ResponseRelease,
	"action_wazuh_ar":       wazuhARKind,
}

// wazuhARKind is the kind of the step that runs Wazuh's active response.
const wazuhARKind = "wazuh_ar"

// wazuhARCommand is a stock command's name as a step names it.
var wazuhARCommand = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// wfResponse is a response step a run reached.
type wfResponse struct {
	step    string
	kind    string
	devices []string
	dryRun  bool
	hours   int
	// command and fields of Wazuh's active response
	command string
	fields  map[string]string
}

// responseStepProblem checks a response step's settings; "" when fine.
func responseStepProblem(n *wfNode) string {
	if wfResponseKinds[n.Type] == "" {
		return ""
	}
	switch strings.ToLower(n.Config["dry_run"]) {
	case "", "true", "false":
	default:
		return "dry run is true or false"
	}
	if n.Type == "action_wazuh_ar" {
		cmd := n.Config["command"]
		if !wazuhARCommand.MatchString(cmd) {
			return "choose the command Wazuh runs"
		}
		if !wazuhAROneShot[cmd] {
			return "Wazuh doesn't end " + cmd + " when NeoDesk sends it: a workflow runs only commands that leave nothing to end (restart-wazuh)"
		}
		// The commands a workflow may run read no field: one it carries
		// would be refused at every run
		if n.Config["srcip"] != "" || n.Config["dstuser"] != "" {
			return cmd + " reads no address or account: leave them empty"
		}
	}
	if v := n.Config["until_hours"]; v != "" {
		if n.Type != "action_isolate" && n.Type != "action_block_sessions" {
			return "only an isolation or a block has an end"
		}
		if h, err := strconv.Atoi(v); err != nil || h < 1 || h > AutoIsolateHoursMax {
			return fmt.Sprintf("an isolation or a block ends after 1 to %d hours", AutoIsolateHoursMax)
		}
	}
	return ""
}

// responseStep plans a response step: on the devices it names, else on
// the ones that reach it.
func (p *wfPlan) responseStep(n *wfNode, kind string, devices []string, delay, depth int) ([]string, int, bool) {
	label := stepName(n)
	if problem := responseStepProblem(n); problem != "" {
		p.problem(depth, "%s: %s", label, problem)
		return nil, delay, true
	}
	on := devices
	if named := n.Config["devices"]; named != "" {
		resolved, terr := p.s.resolveFleetTargets(p.r, named, fleetTargetOptions{org: p.hold})
		if terr != nil {
			p.problem(depth, "%s: %s", label, terr.message)
			return nil, delay, true
		}
		var outside []string
		on, outside = splitByScope(resolved.Devices, p.allowed)
		if len(outside) > 0 {
			p.say(depth+1, "Left out, %s: %s", p.outside, strings.Join(outside, ", "))
		}
	}
	if len(on) == 0 {
		p.say(depth, "%s: no devices, skipped", label)
		return devices, delay, false
	}
	hours := 0
	if kind == db.ResponseIsolate || kind == db.ResponseBlockSessions {
		hours = AutoIsolateHoursDefault
		if h, err := strconv.Atoi(n.Config["until_hours"]); err == nil {
			hours = h
		}
	}
	r := wfResponse{step: label, kind: kind, devices: on, dryRun: strings.EqualFold(n.Config["dry_run"], "true"), hours: hours}
	if kind == wazuhARKind {
		r.command, r.fields = n.Config["command"], map[string]string{}
		for _, f := range []string{"srcip", "dstuser"} {
			if v := n.Config[f]; v != "" {
				r.fields[f] = v
			}
		}
	}
	p.responses = append(p.responses, r)
	what := map[string]string{
		db.ResponseEndSessions: "ends the sessions", db.ResponseBlockSessions: fmt.Sprintf("blocks new sessions for %d hours", hours),
		db.ResponseLockScreen: "locks the screen", db.ResponseRelease: "releases the isolation",
		db.ResponseIsolate: fmt.Sprintf("isolates for %d hours", hours),
		wazuhARKind:        "has Wazuh run " + n.Config["command"],
	}[kind]
	mode := ""
	if r.dryRun {
		mode = " (dry run: recorded, nothing sent)"
	}
	if delay > 0 {
		p.say(depth, "%s: %s on %s when the run starts (a wait before it delays tasks only)%s", label, what, countDevices(on), mode)
	} else {
		p.say(depth, "%s: %s on %s%s", label, what, countDevices(on), mode)
	}
	return devices, delay, false
}

// workflowSource names a workflow in the log of automatic actions.
func workflowSource(wf *db.FleetWorkflow) string {
	if wf == nil || wf.ID <= 0 {
		return "workflow:draft"
	}
	return "workflow:" + strconv.FormatInt(wf.ID, 10)
}

// takeWorkflowResponses takes the response steps of a run, as the account
// the run is for.
func (s *Server) takeWorkflowResponses(actor string, wf *db.FleetWorkflow, name string, p *wfPlan) {
	if len(p.responses) == 0 {
		return
	}
	source := workflowSource(wf)
	alert := ""
	if p.event != nil {
		alert = eventWhat(*p.event)
	}
	account := fleetAccount(actor, "")
	for _, r := range p.responses {
		counts := map[string][]string{}
		reasons := map[string]string{}
		for _, device := range r.devices {
			auto := AutoResponse{req: p.r, DeviceID: device, Kind: r.kind, Account: account, Source: source,
				SourceName: name, Alert: alert, DryRun: r.dryRun, UntilHours: r.hours}
			var res AutoResult
			if r.kind == wazuhARKind {
				res = s.RunAutoWazuhAR(auto, r.command, r.fields)
			} else {
				res = s.RunAutoResponse(auto)
			}
			counts[res.Outcome] = append(counts[res.Outcome], device)
			if res.Reason != "" {
				reasons[res.Outcome+"/"+device] = res.Reason
			}
		}
		for _, outcome := range []string{db.ResponseAutoIssued, db.ResponseAutoDryRun, db.ResponseAutoSkipped, db.ResponseAutoRefused, db.ResponseAutoCapped} {
			ids := counts[outcome]
			if len(ids) == 0 {
				continue
			}
			switch outcome {
			case db.ResponseAutoIssued:
				p.say(0, "%s: sent to %s", r.step, countDevices(ids))
			case db.ResponseAutoDryRun:
				p.say(0, "%s: dry run, recorded for %s", r.step, countDevices(ids))
			default:
				for _, id := range ids {
					p.say(0, "%s: %s on %s: %s", r.step, outcome, id, reasons[outcome+"/"+id])
				}
			}
		}
	}
}
