package integrations

import (
	"context"
	"fmt"
	"strings"
)

// A webhook or channel limited to one organization or device group gets
// what concerns the devices in it and nothing else, whether it subscribes
// to an event or an alert rule or a workflow step names it. Alerts,
// summaries and the messages of workflow steps are held to the limit as
// they are handed out (Targets) and again as they go out (Deliver), so a
// limit set meanwhile counts for what still waits.

// limited are the events part cuts to a target's devices.
func limited(ty Type) bool {
	switch ty {
	case AlertRaised, AlertSummary, WorkflowAlert, WorkflowMessage:
		return true
	}
	return false
}

// part is what of ev the target may get: ev itself for a target without a
// limit, an alert about one of its devices (or about none, of its own
// organization), the lines of its devices of a
// summary, a workflow step's message with the devices that are its own. ok
// is false when nothing is left. An error means it can't be told, and then
// nothing goes out.
func (s *Service) part(ctx context.Context, t *Target, ev Event) (out Event, ok bool, err error) {
	if t.ScopeType == ScopeAll || !limited(ev.Type) {
		return ev, true, nil
	}
	if t.ScopeType == ScopeOrganization && ev.OrganizationID != "" && !ev.In(t.ScopeID) {
		// a step of another organization's workflow, also about a device
		// that both have
		return ev, false, nil
	}
	devices, err := s.scopeDevices(ctx, t)
	if err != nil {
		return ev, false, err
	}
	switch ev.Type {
	case AlertRaised:
		if ev.Device == nil || ev.Device.ID == "" {
			// about no device, such as a Wazuh agent linked to none: its
			// organization's, when it names one
			return ev, t.ScopeType == ScopeOrganization && ev.In(t.ScopeID), nil
		}
		return ev, devices[ev.Device.ID], nil
	case AlertSummary:
		return summaryPart(ev, devices)
	}
	named, _ := ev.Data["devices"].(string)
	if strings.TrimSpace(named) == "" {
		// a step without devices is its workflow's organization's
		return ev, t.ScopeType == ScopeOrganization && ev.In(t.ScopeID), nil
	}
	var kept []string
	for _, id := range strings.Split(named, ",") {
		if id = strings.TrimSpace(id); devices[id] {
			kept = append(kept, id)
		}
	}
	ev.Data, ev.rawData = copied(ev.Data), nil
	ev.Data["devices"] = strings.Join(kept, ", ")
	return ev, len(kept) > 0, nil
}

// Takes reports whether a target that ev names gets it, or a part of it.
func (s *Service) Takes(ctx context.Context, t *Target, ev Event) (bool, error) {
	_, ok, err := s.part(ctx, t, ev)
	return ok, err
}

// summaryPart is a summary with the alerts about the devices only.
func summaryPart(ev Event, devices map[string]bool) (Event, bool, error) {
	items, err := summaryAlerts(ev.Data["alerts"])
	if err != nil {
		return ev, false, err
	}
	kept, lines := []any{}, []string{}
	for _, item := range items {
		id, _ := item["device_id"].(string)
		if !devices[id] {
			continue
		}
		kept = append(kept, item)
		if message, _ := item["message"].(string); message != "" && len(lines) < CollectListed {
			lines = append(lines, message)
		}
	}
	ev.Data, ev.rawData = copied(ev.Data), nil
	if collected, _ := ev.Data["collected"].(bool); collected {
		// a list names the first alerts and counts the rest, which
		// collectedList held to the limit already
		count, _ := ev.Data["count"].(float64)
		ev.Data["count"] = count - float64(len(items)-len(kept))
	} else {
		ev.Data["count"] = float64(len(kept))
		if len(kept) > len(lines) {
			lines = append(lines, "…")
		}
		ev.Data["text"] = strings.Join(lines, "\n")
	}
	ev.Data["alerts"] = kept
	return ev, len(kept) > 0, nil
}

// summaryAlerts reads the alerts of a summary, as the queue stored them or
// as the event was made.
func summaryAlerts(v any) ([]map[string]any, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("the alerts of a summary can't be read (%T)", v)
	}
	out := make([]map[string]any, 0, len(list))
	for _, entry := range list {
		item, ok := entry.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("an alert of a summary can't be read (%T)", entry)
		}
		out = append(out, item)
	}
	return out, nil
}

func copied(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// scopeDevices are the devices of a target's organization or device group
// now.
func (s *Service) scopeDevices(ctx context.Context, t *Target) (map[string]bool, error) {
	query := `SELECT device_id FROM org_devices WHERE org_id = ?`
	if t.ScopeType == ScopeDeviceGroup {
		query = `SELECT peer_id FROM device_group_members WHERE device_group_id = ?`
	} else if t.ScopeType != ScopeOrganization {
		return nil, fmt.Errorf("the integration has an unknown limit %q", t.ScopeType)
	}
	rows, err := s.o.DB.Query(ctx, query, t.ScopeID)
	if err != nil {
		return nil, fmt.Errorf("read the devices an integration is limited to: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read the devices an integration is limited to: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}
