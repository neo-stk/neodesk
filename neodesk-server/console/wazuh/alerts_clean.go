package wazuh

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

// What an alert's members must look like before they are kept. An
// indexer can answer anything: huge documents, huge texts, other types,
// lists where a text belongs. Every member has a type, a pattern or a
// length here; one that fails is left out and counted (hidden_count). An
// alert without a usable level is not kept at all: the poller counts it
// as skipped and goes past it, so it can't hold the import up.
var (
	ruleIDPattern = regexp.MustCompile(`^[0-9]{1,9}$`)
	mitrePattern  = regexp.MustCompile(`^T[0-9]{4}(\.[0-9]{3})?$`)
	// alertIDPattern is Wazuh's alert id: seconds, a dot and an offset in
	// the node's log. Only shown; the key is the sort value as it came.
	alertIDPattern = regexp.MustCompile(`^[0-9]{1,12}\.[0-9]{1,15}$`)
)

// Limits of a kept alert.
const (
	maxDescription = 300 // runes
	maxGroups      = 32
	maxMITRE       = 16
	// The data: nesting, members per object, items per list, bytes per
	// text and per key, before the whole is cut to MaxAlertData
	maxDataDepth  = 5
	maxDataKeys   = 64
	maxDataItems  = 16
	maxDataText   = 256
	maxDataKey    = 64
	truncatedMark = "_truncated"
)

// cleanedAlert is an alert as the poller keeps it.
type cleanedAlert struct {
	Pos          AlertPos
	AgentID      string
	AgentName    string
	Level        int
	RuleID       string
	Description  string
	Groups       []string
	MITRE        []string
	Data         string
	Index, DocID string
	AboutNeoDesk bool
	OwnEvent     bool
	Hidden       int
	// Location is where the manager read the event (not stored): a rule
	// on the server acts only on its own transport's
	Location string
}

// cleanAlert checks an alert's members. ok is false for an alert that
// can't be kept: its level is missing or not a level.
func cleanAlert(doc AlertDoc, ownInstance string) (a cleanedAlert, ok bool) {
	a.Pos, a.Index, a.DocID = doc.Pos, doc.Index, doc.DocID
	level, ok := jsonInt(doc.Level)
	if !ok || level < 0 || level > 16 {
		return a, false
	}
	a.Level = int(level)
	hide := func(raw json.RawMessage) {
		if len(raw) > 0 && string(raw) != "null" {
			a.Hidden++
		}
	}
	if s, ok := jsonText(doc.AgentID); ok && agentIDPattern.MatchString(s) {
		a.AgentID = s
	} else {
		hide(doc.AgentID)
	}
	if s, ok := jsonText(doc.AgentName); ok && agentNamePattern.MatchString(s) {
		a.AgentName = s
	} else {
		hide(doc.AgentName)
	}
	if s, ok := jsonText(doc.RuleID); ok && ruleIDPattern.MatchString(s) {
		a.RuleID = s
	} else if n, ok := jsonInt(doc.RuleID); ok && n >= 0 && n < 1e9 {
		a.RuleID = strconv.FormatInt(n, 10)
	} else {
		hide(doc.RuleID)
	}
	if s, ok := jsonText(doc.Description); ok {
		a.Description = plainText(s, maxDescription)
	} else {
		hide(doc.Description)
	}
	a.Groups = []string{}
	for _, g := range jsonTexts(doc.Groups, &a.Hidden) {
		if wazuhName.MatchString(g) && len(a.Groups) < maxGroups && !contains(a.Groups, g) {
			a.Groups = append(a.Groups, g)
		} else {
			a.Hidden++
		}
	}
	a.MITRE = []string{}
	for _, m := range jsonTexts(doc.MITRE, &a.Hidden) {
		if mitrePattern.MatchString(m) && len(a.MITRE) < maxMITRE && !contains(a.MITRE, m) {
			a.MITRE = append(a.MITRE, m)
		} else {
			a.Hidden++
		}
	}
	a.Data = boundData(doc.Data)
	if loc, ok := jsonText(doc.Location); ok && len(loc) <= maxLocation {
		a.Location = loc
	}
	// The loop guard: an alert about an event NeoDesk sent. The rule
	// group alone says so too (a site's rule may hang on ours without
	// the field); the installation id says whose event it was. A line of
	// a device's own audit file (origin device) is about NeoDesk too, and
	// never this installation's own event: the server never sends it, so
	// it can't come back through the event target, and an installation
	// id written into such a line on the device must not silence it.
	// An endpoint rule's alert (catalogue.EndpointGroup: an unknown
	// server, a direct session, a change on the device soon after a
	// session) is a detection on the device, not an echo of an event
	// NeoDesk wrote, so it reaches the alert rules like any Wazuh alert
	// (W84); what it raises carries the source wazuh and never goes back
	integration, _ := jsonText(doc.Integration)
	origin, _ := jsonText(doc.Origin)
	a.AboutNeoDesk = (integration == "neodesk" || contains(a.Groups, "neodesk")) && !contains(a.Groups, catalogue.EndpointGroup)
	if instance, ok := jsonText(doc.Instance); ok && a.AboutNeoDesk && ownInstance != "" && instance == ownInstance && origin != "device" {
		a.OwnEvent = true
	}
	return a, true
}

// jsonText reads a JSON text, ok false for anything else.
func jsonText(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// jsonInt reads a whole number, also one Wazuh wrote as text ("7").
func jsonInt(raw json.RawMessage) (int64, bool) {
	if s, ok := jsonText(raw); ok {
		if len(s) > 12 {
			return 0, false
		}
		n, err := strconv.ParseInt(s, 10, 64)
		return n, err == nil
	}
	if len(raw) == 0 || len(raw) > 24 {
		return 0, false
	}
	var n json.Number
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&n) != nil {
		return 0, false
	}
	v, err := n.Int64()
	return v, err == nil
}

// jsonTexts reads a list of texts or a single text; members of another
// type are counted in hidden.
func jsonTexts(raw json.RawMessage, hidden *int) []string {
	if s, ok := jsonText(raw); ok {
		return []string{s}
	}
	var list []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &list) != nil {
		if len(raw) > 0 && string(raw) != "null" {
			*hidden++
		}
		return nil
	}
	var out []string
	for i, item := range list {
		if i >= 4*maxGroups {
			*hidden += len(list) - i
			break
		}
		if s, ok := jsonText(item); ok {
			out = append(out, s)
		} else {
			*hidden++
		}
	}
	return out
}

// plainText makes a text safe to keep and show: valid UTF-8, control
// bytes as spaces, at most n runes.
func plainText(s string, n int) string {
	if len(s) > 4*n {
		s = s[:4*n]
	}
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == ' ' || r == ' ' {
			return ' '
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return strings.TrimSpace(s)
}

// boundData keeps at most MaxAlertData bytes of an alert's data as JSON:
// texts cut, lists and objects shortened, nesting bounded; when the
// whole is still larger, members are left out in the order of their
// names and "_truncated" says so. Anything that is not a JSON object is
// kept as nothing.
func boundData(raw json.RawMessage) string {
	if len(raw) == 0 || raw[0] != '{' {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v map[string]any
	if dec.Decode(&v) != nil {
		return ""
	}
	cut := false
	bounded, _ := boundValue(v, 0, &cut).(map[string]any)
	out, _ := json.Marshal(bounded)
	if len(out) <= MaxAlertData && !cut {
		return string(out)
	}
	// Member by member in the order of their names, as long as they fit
	// with the mark
	keys := make([]string, 0, len(bounded))
	for k := range bounded {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	kept := map[string]any{truncatedMark: true}
	for _, k := range keys {
		kept[k] = bounded[k]
		if b, _ := json.Marshal(kept); len(b) > MaxAlertData {
			delete(kept, k)
		}
	}
	out, _ = json.Marshal(kept)
	return string(out)
}

func boundValue(v any, depth int, cut *bool) any {
	switch x := v.(type) {
	case string:
		t := plainData(x)
		if t != x {
			*cut = true
		}
		return t
	case json.Number:
		if len(x) > 32 {
			*cut = true
			return nil
		}
		return x
	case bool, nil:
		return x
	case []any:
		if depth >= maxDataDepth {
			*cut = true
			return nil
		}
		if len(x) > maxDataItems {
			*cut = true
			x = x[:maxDataItems]
		}
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = boundValue(item, depth+1, cut)
		}
		return out
	case map[string]any:
		if depth >= maxDataDepth {
			*cut = true
			return nil
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := map[string]any{}
		for _, k := range keys {
			if len(out) >= maxDataKeys {
				*cut = true
				break
			}
			key := plainData(k)
			if len(key) > maxDataKey || key != k || key == "" {
				*cut = true
				continue
			}
			out[key] = boundValue(x[k], depth+1, cut)
		}
		return out
	}
	*cut = true
	return nil
}

// plainData is plainText for the data's texts, which keep line breaks
// and tabs: Wazuh's full_log style values have them.
func plainData(s string) string {
	if len(s) > maxDataText {
		s = s[:maxDataText]
	}
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return s
}
