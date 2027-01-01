package pack

import (
	"fmt"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

// Sequence is a test of a correlation rule as the sequences file writes
// it: events sent in order through one logtest session of their own,
// each with the rule it must raise.
type Sequence struct {
	Name string `json:"name"`
	// Rule is the correlation rule's offset.
	Rule int `json:"rule"`
	// Fires says whether the last step raises the rule.
	Fires bool `json:"fires"`
	// Lists, when set, are the list files the sequence needs, by name,
	// each with exactly these lines; a list with no lines must be empty.
	// The install's check can't set lists on a site's manager and skips
	// such sequences; contrib/wazuh/check.sh sets them.
	Lists map[string][]string `json:"lists,omitempty"`
	// Modes, when set, are the only ways the steps are sent: json for
	// lines of a device audit file, which never come in a syslog frame.
	Modes []string `json:"modes,omitempty"`
	// Queue marks a sequence of an endpoint rule that goes through the
	// manager's event queue as the events of agents, not through logtest,
	// which can't decode Windows events (contrib/wazuh/endpoint.py).
	Queue bool `json:"queue,omitempty"`
	// MinWazuh, when set, is the first Wazuh version that has the rules
	// the endpoint rule hangs on; on an older one the rule never answers.
	MinWazuh string         `json:"min_wazuh,omitempty"`
	Steps    []SequenceStep `json:"steps"`
}

// SequenceStep is one event and what it must raise. The expectation is
// a vector's (offset, level, groups, compliance, MITRE).
type SequenceStep struct {
	Vector
	// Clocks are conditions of the manager's clock, tried in order; the
	// first that holds names the rule instead of the step's own.
	Clocks []ClockCase `json:"clocks,omitempty"`
	// For a sequence that goes through the queue: the agent of the step
	// within the sequence ("a", "b"), and the queue the event is sent on
	// with its location (Vector.Location) ("f" and EventChannel for a Windows event, "1" and the
	// file for a line of a file). StockRule, when set, is the rule of
	// Wazuh's own ruleset the step must raise, checked by its id alone.
	Agent     string `json:"agent,omitempty"`
	QueueType string `json:"queue_type,omitempty"`
	StockRule int    `json:"stock_rule,omitempty"`
}

// ClockCase is a condition of the manager's clock ("time !07:00 - 19:00",
// "weekday weekends") and the rule that holds under it.
type ClockCase struct {
	Clock string `json:"clock"`
	Vector
}

// buildSequences makes the sequences of the active correlation rules,
// each step with the full expectation of its rule.
func buildSequences(rules []rule) ([]Sequence, error) {
	at := rulesByOffset(rules, "sequences")
	var out []Sequence
	for _, c := range catalogue.Correlations() {
		if !c.Active() {
			continue
		}
		if _, err := at(c.Offset); err != nil {
			return nil, err
		}
		for _, s := range c.Sequences {
			seq := Sequence{Name: c.Key + ": " + s.Name, Rule: c.Offset, Fires: s.Fires, Lists: s.Lists, Queue: c.Queue, MinWazuh: c.MinWazuh}
			if s.JSONOnly {
				seq.Modes = []string{ModeJSON}
			}
			for i, st := range s.Steps {
				name := fmt.Sprintf("step %d", i+1)
				var step SequenceStep
				switch {
				case st.Stock != nil && st.Offset == catalogue.NoParent:
					step = SequenceStep{Vector: Vector{Name: name, Case: "sequence", Offset: NoRule, Groups: []string{}, Event: st.Stock.Message},
						StockRule: st.StockRule}
				default:
					r, err := at(st.Offset)
					if err != nil {
						return nil, err
					}
					event := string(st.Event)
					if st.Stock != nil {
						event = st.Stock.Message
					}
					step = SequenceStep{Vector: expect(Vector{Name: name, Case: "sequence", Event: event}, r)}
				}
				if st.Stock != nil {
					step.QueueType, step.Location = st.Stock.Queue, st.Stock.Location
				} else {
					step.Decoder = DeviceDecoder
					if jsonDecoder(step.Event) != DeviceDecoder {
						step.Decoder = ""
					}
					// a line of the device audit file comes from the file
					if deviceLine(step.Event) {
						step.Location = catalogue.DeviceAuditPath
						if c.Queue {
							step.QueueType = "1"
						}
					}
				}
				if c.Queue {
					if st.Agent == "" {
						return nil, fmt.Errorf("sequences: %s: %s has no agent", seq.Name, name)
					}
					step.Agent = st.Agent
				}
				for _, cc := range st.Clocks {
					cr, err := at(cc.Offset)
					if err != nil {
						return nil, err
					}
					if !strings.HasPrefix(cc.Clock, "time ") && !strings.HasPrefix(cc.Clock, "weekday ") {
						return nil, fmt.Errorf("sequences: %s: clock %q", seq.Name, cc.Clock)
					}
					step.Clocks = append(step.Clocks, ClockCase{Clock: cc.Clock, Vector: expect(Vector{Name: step.Name, Case: "sequence"}, cr)})
				}
				seq.Steps = append(seq.Steps, step)
			}
			out = append(out, seq)
		}
	}
	return out, nil
}
