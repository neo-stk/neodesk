package wstest

import (
	"encoding/json"
	"fmt"
	"testing"
)

// Fix is a step of a recording that a bug fix changed on purpose: what the
// Go service does there since the fix, as the oracle would have noted it.
// Events, when set, replaces what the step's events were; Result, when set,
// replaces what the step's call returned.
type Fix struct {
	Bug, Scenario string
	Step          int
	Events        string
	Result        string
}

// FixFor is the fix of a step, ok false for a step no fix changed.
func FixFor(fixes []Fix, scenario string, step int) (Fix, bool) {
	for _, f := range fixes {
		if f.Scenario == scenario && f.Step == step {
			return f, true
		}
	}
	return Fix{}, false
}

// Apply returns what the step looks like since the fix. A fix that changes
// nothing is stale and fails the test: key is the channel an event came on
// and what it says, and the events are compared in order per channel.
func (f Fix) Apply(t *testing.T, result json.RawMessage, events []json.RawMessage, key func(json.RawMessage) (channel, says string)) (json.RawMessage, []json.RawMessage) {
	t.Helper()
	keys := func(events []json.RawMessage) string {
		per := map[string][]string{}
		for _, raw := range events {
			channel, says := key(raw)
			per[channel] = append(per[channel], says)
		}
		return fmt.Sprint(per)
	}
	changed := false
	if f.Result != "" {
		changed = Canonical(f.Result) != Canonical(string(result))
		result = json.RawMessage(f.Result)
	}
	if f.Events != "" {
		var fixed []json.RawMessage
		if err := json.Unmarshal([]byte(f.Events), &fixed); err != nil {
			t.Fatalf("the %s fix of %q step %d: %v", f.Bug, f.Scenario, f.Step, err)
		}
		changed = changed || keys(fixed) != keys(events)
		events = fixed
	}
	if !changed {
		t.Errorf("the %s fix of %q step %d changes nothing", f.Bug, f.Scenario, f.Step)
	}
	return result, events
}

// Canonical writes a JSON text with sorted keys, for comparing results.
func Canonical(raw string) string {
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return raw
	}
	b, _ := json.Marshal(v)
	return string(b)
}
