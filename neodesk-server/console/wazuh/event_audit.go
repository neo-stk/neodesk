package wazuh

import (
	"context"

	"github.com/neo-stk/neodesk/neodesk-server/console/auditlog"
	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
)

// AuditTypes tells the audit feed which types to queue for server
// connections. Organization connections never subscribe to this feed.
func (k *eventSink) AuditTypes(ctx context.Context) ([]integrations.Type, error) {
	rows, err := k.wazuh.o.DB.Query(ctx, `SELECT event_settings FROM wazuh_connections
		WHERE event_enabled = 1 AND enabled = 1 AND scope = 'server'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []integrations.Type
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		st, err := readEventSettings(raw)
		if err != nil {
			return nil, err
		}
		if len(st.Events) == 0 {
			return integrations.Types, nil
		}
		out = append(out, st.Events...)
	}
	return out, rows.Err()
}

// ConnectionRefs is ctx with the references of an audit entry about a
// connection and, when set, a device: an organization's connection's entry
// is its organization's (and the device's); a connection of the server's
// is server-wide, with no device either, so that an organization's audit
// view and event target never get the server connection's name or host
// through one of its devices (W94).
func ConnectionRefs(ctx context.Context, c *Connection, deviceID string) context.Context {
	if c == nil || c.Scope != ScopeOrganization {
		return auditlog.WithRefs(ctx, "", "")
	}
	return auditlog.WithRefs(ctx, deviceID, c.OrgID)
}
