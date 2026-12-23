package integrations

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/clientaudit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/openapi"
)

// webhookCases are payloads the producers build, by event type: each
// webhook openapi.json publishes needs at least one, made through the
// producer's own function, so the published schema is held against what
// goes out.
func webhookCases(t *testing.T, s *Service) map[Type][]Event {
	t.Helper()
	ctx := context.Background()
	start := time.Unix(1_800_000_000, 0).UTC()
	end := start.Add(21 * time.Minute)
	relayed := sessionRow{id: 41, host: "111111111", peer: "222222222", peerName: "OPS-PC", peerIP: "198.51.100.7", user: "olga",
		transport: "request_relay", relayUUID: "u-1", relayVia: "nodes:fra-1,ams-2", connKind: "remote", unattended: "no",
		endReason: "closed", started: start, ended: &end}
	web := sessionRow{id: 42, host: "111111111", peer: webRemotePeer, peerName: "Web Remote", user: webRemoteUser,
		transport: "punch_hole", connKind: "file", started: start, ended: &end, endReason: "host_offline"}
	bus := func(ty events.EventType, data map[string]string) Event {
		t.Helper()
		ev, ok := s.translate(ctx, events.Event{Type: ty, Timestamp: httpx.TimeOf(start), Data: data})
		if !ok {
			t.Fatalf("%s was not taken: %v", ty, data)
		}
		return ev
	}
	cases := map[Type][]Event{}
	for action, ty := range signInTypes {
		if len(cases[ty]) == 0 {
			cases[ty] = append(cases[ty], s.AuditEvent(ctx, auditlog.Stored{ID: 9, Seq: 9, Hash: "ab", PrevHash: "cd", Action: action,
				Details: ptr("Username: j***e; method: totp"), IP: ptr("198.51.100.7"), CreatedAt: "2026-12-05T10:15:00.123000Z"}))
		}
	}
	user := int64(7)
	cases[AuditEntry] = []Event{
		s.AuditEvent(ctx, auditlog.Stored{ID: 1, Seq: 1, Hash: "ab", PrevHash: "", Action: "settings_update", CreatedAt: "2026-12-05T10:15:00.123000Z"}),
		s.AuditEvent(ctx, auditlog.Stored{ID: 2, Seq: 2, Hash: "cd", PrevHash: "ab", Action: "user_disabled", UserID: &user, TargetUserID: &user,
			Details: ptr("Disabled"), IP: ptr("198.51.100.7"), CreatedAt: "2026-12-05T10:15:00.123000Z"}),
	}
	for ty, evs := range map[Type][]Event{
		SessionStarted: {s.sessionStartEvent(ctx, relayed), s.sessionStartEvent(ctx, web)},
		SessionEnded:   {s.sessionEndEvent(ctx, relayed), s.sessionEndEvent(ctx, web)},
		SessionFileTransfer: {
			bus(events.EventFileTransfer, clientaudit.File{HostID: "111111111", PeerID: "222222222", PeerName: "OPS-PC", IP: "198.51.100.7",
				Path: `C:\Users\ann`, NumFiles: 0}.Event().Data),
			bus(events.EventFileTransfer, map[string]string{"host_id": "111111111", "direction": "upload", "path": "/tmp", "file_name": "a",
				"file_count": "2", "size": "12"}),
		},
		SessionAlarm: {bus(events.EventSessionAlarm, clientaudit.Alarm{HostID: "111111111", Type: 10, Details: `{"ip":"203.0.113.9"}`}.Event().Data)},
		SessionRefused: {
			bus(events.EventSessionRefused, map[string]string{"target_id": "111111111", "initiator_id": "", "ip": "198.51.100.8",
				"reason": "billing_suspended", "feature": "", "suppressed": "3"}),
			bus(events.EventSessionRefused, map[string]string{"target_id": "", "initiator_id": "222222222", "ip": "203.0.113.9",
				"reason": "initiator_feature_off", "feature": "file_transfer"}),
		},
		FleetTaskStarted: {bus(events.EventFleetTaskStarted, map[string]string{"task_id": "7", "task": "Disk", "type": "script", "batch": "2",
			"started_by": "olga", "script_sha256": strings.Repeat("ab", 32), "device_count": "3", "skipped_count": "0", "org_id": "org-a"})},
		FleetRunFinished: {bus(events.EventFleetRunFinished, map[string]string{"task_id": "7", "task": "Disk", "type": "script", "batch": "2",
			"run_id": "41", "attempt": "1", "status": "failed", "exit_code": "0", "script_sha256": strings.Repeat("ab", 32), "device_id": "111111111"})},
		SecurityAddressBlocked: {securityBus(t, s, "address_blocked", "ip_blocked")},
		SecurityBannedDevice:   {securityBus(t, s, "banned_device", "banned")},
		SecurityKeyMismatch:    {securityBus(t, s, "key_mismatch", "uuid_mismatch")},
		SecurityRateLimited: {securityBus(t, s, "rate_limited", "registration"),
			securityEventOf(summaryOf(Security{Type: SecurityRateLimited, Address: "198.51.100.7", Reason: "registration"}, false), 37)},
		SecurityRelayRefused: {securityBus(t, s, "relay_refused", "unknown_session"),
			bus(events.EventSecurity, map[string]string{"kind": "relay_refused", "reason": "node_no_ticket", "node_id": "fra-1", "count": "4", "reported_by": "node"})},
		SecurityNewDevice: {securityEventOf(Security{Type: SecurityNewDevice, DeviceID: "222222222", Subject: "OFFICE-PC", Reason: "new_device", Key: "k"}, 0)},
		SecurityJoinRequestWaiting: {securityEventOf(Security{Type: SecurityJoinRequestWaiting, ClaimedID: "333333333", Reason: "join_request",
			WaitingS: 3720, Key: "k2"}, 0)},
		SecurityDeviceTokenRefused: {securityEventOf(Security{Type: SecurityDeviceTokenRefused, Address: "203.0.113.9", Count: 10, Reason: "limit_reached"}, 0),
			securityEventOf(summaryOf(Security{Type: SecurityDeviceTokenRefused, Reason: "limit_reached"}, true), 5)},
		SecurityRaisedRoleUsed: {securityEventOf(Security{Type: SecurityRaisedRoleUsed, UserID: 7, Username: "olga", FromRole: "viewer", ToRole: "admin",
			Reason: "server.config", Key: "k3"}, 0)},
		SecuritySessionSweep: {securityEventOf(Security{Type: SecuritySessionSweep, UserID: 7, Username: "olga", Count: 20, Minutes: 15,
			Reason: "many_devices", Key: "k4"}, 0)},
		SecurityFirstFleetTask: {securityEventOf(Security{Type: SecurityFirstFleetTask, UserID: 7, Username: "olga", Count: 40, TaskID: "7", Task: "Disk check",
			Reason: "first_task", Key: "k5"}, 0)},
		SecurityAuditChainBroken: {securityEventOf(Security{Type: SecurityAuditChainBroken, Seq: 4711, Reason: "went_back", Key: "k6"}, 0)},
	} {
		cases[ty] = evs
	}
	return cases
}

// securityBus is the security event the bridge makes of a kind the
// signal server or the relay publishes.
func securityBus(t *testing.T, s *Service, kind, reason string) Event {
	t.Helper()
	ev, ok := s.translate(context.Background(), events.Event{Type: events.EventSecurity, Data: map[string]string{
		"kind": kind, "ip": "198.51.100.7", "device_id": "111111111", "reason": reason}})
	if !ok {
		t.Fatalf("%s was not taken", kind)
	}
	return ev
}

// TestWebhookSchemasHoldWhatTheProducersBuild: for every webhook of
// openapi.json, the payloads its producer builds have only members the
// schema names, every member it requires, and values of its types, value
// lists and patterns.
func TestWebhookSchemasHoldWhatTheProducersBuild(t *testing.T) {
	each(t, func(t *testing.T, sdb *store.DB) {
		s := newService(t, sdb, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		cases := webhookCases(t, s)
		var spec struct {
			Webhooks   map[string]json.RawMessage `json:"webhooks"`
			Components struct {
				Schemas map[string]map[string]any `json:"schemas"`
			} `json:"components"`
		}
		if err := json.Unmarshal(openapi.Raw(), &spec); err != nil {
			t.Fatal(err)
		}
		if len(spec.Webhooks) == 0 {
			t.Fatal("openapi.json publishes no webhooks")
		}
		var names []string
		for name := range spec.Webhooks {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			schema := spec.Components.Schemas["Webhook"+schemaName(name)+"Data"]
			if schema == nil {
				t.Errorf("%s: no schema Webhook%sData", name, schemaName(name))
				continue
			}
			evs := cases[Type(name)]
			if len(evs) == 0 {
				t.Errorf("%s: openapi.json publishes it and no producer case builds it", name)
				continue
			}
			for i, ev := range evs {
				if ev.Type != Type(name) {
					t.Errorf("%s case %d is a %s", name, i, ev.Type)
				}
				raw, _ := json.Marshal(ev.Data)
				var data any
				_ = json.Unmarshal(raw, &data)
				for _, p := range schemaProblems(schema, data, name) {
					t.Errorf("case %d: %s", i, p)
				}
			}
		}
	})
}

// TestTheWebhookSchemaCheckFindsProblems: a member the schema doesn't
// name, a missing required one, a wrong type, a value off the list and
// one off the pattern are each found.
func TestTheWebhookSchemaCheckFindsProblems(t *testing.T) {
	schema := map[string]any{"type": "object", "required": []any{"a"}, "properties": map[string]any{
		"a": map[string]any{"type": "string", "enum": []any{"x", "y"}},
		"n": map[string]any{"type": "integer"},
		"p": map[string]any{"type": "string", "pattern": "^node:[a-z]+$"},
	}}
	for _, c := range []struct {
		data string
		want string
	}{
		{`{"a":"x","extra":1}`, "extra is not in the schema"},
		{`{"n":1}`, "a is required"},
		{`{"a":"x","n":"1"}`, "n is a string, want integer"},
		{`{"a":"x","n":1.5}`, "n is 1.5, want integer"},
		{`{"a":"z"}`, `a is "z", not one of`},
		{`{"a":"x","p":"node:"}`, "does not match"},
	} {
		var data any
		_ = json.Unmarshal([]byte(c.data), &data)
		got := strings.Join(schemaProblems(schema, data, "t"), "; ")
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.data, got, c.want)
		}
	}
	var ok any
	_ = json.Unmarshal([]byte(`{"a":"y","n":2,"p":"node:fra"}`), &ok)
	if p := schemaProblems(schema, ok, "t"); len(p) != 0 {
		t.Errorf("a payload that fits: %v", p)
	}
}

// schemaName is the part of a schema's name an event type gives:
// session.file_transfer is SessionFileTransfer.
func schemaName(t string) string {
	var b strings.Builder
	for _, part := range regexp.MustCompile(`[._]`).Split(t, -1) {
		if part != "" {
			b.WriteString(strings.ToUpper(part[:1]) + part[1:])
		}
	}
	return b.String()
}

// schemaProblems checks value against a schema of openapi.json's
// webhooks: object members, required members, types, enums and patterns.
func schemaProblems(schema map[string]any, value any, where string) []string {
	var out []string
	if !typeFits(schema["type"], value) {
		return []string{fmt.Sprintf("%s is %s, want %v", where, describe(value), schema["type"])}
	}
	if enum, ok := schema["enum"].([]any); ok {
		found := false
		for _, e := range enum {
			if e == value {
				found = true
			}
		}
		if !found {
			out = append(out, fmt.Sprintf("%s is %q, not one of %v", where, value, enum))
		}
	}
	if pattern, ok := schema["pattern"].(string); ok {
		if text, isText := value.(string); isText && !regexp.MustCompile(pattern).MatchString(text) {
			out = append(out, fmt.Sprintf("%s is %q and does not match %s", where, text, pattern))
		}
	}
	obj, isObj := value.(map[string]any)
	props, hasProps := schema["properties"].(map[string]any)
	if !isObj || !hasProps {
		return out
	}
	for _, r := range asList(schema["required"]) {
		if _, has := obj[r]; !has {
			out = append(out, fmt.Sprintf("%s.%s is required", where, r))
		}
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		sub, ok := props[k].(map[string]any)
		if !ok {
			out = append(out, fmt.Sprintf("%s.%s is not in the schema", where, k))
			continue
		}
		out = append(out, schemaProblems(sub, obj[k], where+"."+k)...)
	}
	return out
}

func asList(v any) []string {
	var out []string
	for _, x := range toAnyList(v) {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func toAnyList(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return nil
}

// typeFits reports whether value is of the schema type t (a name, a list
// of names, or none).
func typeFits(t any, value any) bool {
	names := asList(t)
	if s, ok := t.(string); ok {
		names = []string{s}
	}
	if len(names) == 0 {
		return true
	}
	for _, n := range names {
		switch n {
		case "string":
			if _, ok := value.(string); ok {
				return true
			}
		case "integer":
			if f, ok := value.(float64); ok && f == math.Trunc(f) {
				return true
			}
		case "number":
			if _, ok := value.(float64); ok {
				return true
			}
		case "boolean":
			if _, ok := value.(bool); ok {
				return true
			}
		case "object":
			if _, ok := value.(map[string]any); ok {
				return true
			}
		case "array":
			if _, ok := value.([]any); ok {
				return true
			}
		case "null":
			if value == nil {
				return true
			}
		}
	}
	return false
}

func describe(v any) string {
	switch x := v.(type) {
	case string:
		return "a string"
	case float64:
		return fmt.Sprint(x)
	case nil:
		return "null"
	}
	return fmt.Sprintf("%T", v)
}
