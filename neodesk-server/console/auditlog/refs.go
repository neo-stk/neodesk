package auditlog

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// An audit entry can name the device and the organization it is about.
// They live in audit_refs by the entry's chain number, written in the
// transaction that seals the entry, and stay outside the chain: an
// entry's references can be added to later without breaking the chain.
// The device is also in the entry itself (chain_device), where the hash
// covers it: that one decides who sees the entry (view.go).
// The integrations send them with the entry's event (device and
// organization), so a SIEM and an organization's connection can tell
// which device and customer an entry belongs to. The details stay free
// text.
//
// Only an entry written while the chain is there gets references; an
// entry written another way (the server's own writer, a database without
// the chain's columns) has none.

// Refs are the device and organization of an entry, and the source of
// its data; each may be empty.
type Refs struct {
	DeviceID string
	OrgID    string
	// Source is "" for NeoDesk's own, "wazuh" for an entry that follows
	// from an alert raised from Wazuh (WithSource): its event is never
	// sent to a Wazuh target.
	Source string
}

func (r Refs) empty() bool { return r.DeviceID == "" && r.OrgID == "" && r.Source == "" }

type sourceKey struct{}

// WithSource marks everything written and emitted with ctx as following
// from another system's data: audit entries keep it in audit_refs, and
// the integrations give their events the source (integrations.Event's
// Source), so nothing that follows from a Wazuh alert goes back to Wazuh.
func WithSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, sourceKey{}, source)
}

// SourceOf is the source WithSource put on ctx, "" for none.
func SourceOf(ctx context.Context) string {
	s, _ := ctx.Value(sourceKey{}).(string)
	return s
}

type refsKey struct{}

// ForDevice is WithRefs for an entry about one device.
func ForDevice(ctx context.Context, deviceID string) context.Context {
	return WithRefs(ctx, deviceID, "")
}

// WithRefs gives every entry written with ctx (and no references of its
// own) the device and organization: a route of one device sets them once
// for all its entries.
func WithRefs(ctx context.Context, deviceID, orgID string) context.Context {
	return context.WithValue(ctx, refsKey{}, Refs{DeviceID: strings.TrimSpace(deviceID), OrgID: strings.TrimSpace(orgID)})
}

// refsOf are the references of an entry: its own, else those of ctx, with
// the device's organization (org_devices) when only the device is known.
func refsOf(ctx context.Context, db *store.DB, e Entry) Refs {
	r := Refs{DeviceID: strings.TrimSpace(e.DeviceID), OrgID: strings.TrimSpace(e.OrgID)}
	if r.empty() {
		r, _ = ctx.Value(refsKey{}).(Refs)
	}
	r.Source = SourceOf(ctx)
	if r.OrgID == "" && r.DeviceID != "" {
		var org sql.NullString
		// a console without organizations has no table: no organization
		if err := db.QueryRow(ctx, `SELECT org_id FROM org_devices WHERE device_id = ? ORDER BY org_id LIMIT 1`, r.DeviceID).Scan(&org); err == nil {
			r.OrgID = org.String
		}
	}
	return r
}

// RefsOf returns the references of the entry at chain number seq; none
// when it has none.
func RefsOf(ctx context.Context, db store.Querier, seq int64) (Refs, error) {
	var r Refs
	err := db.QueryRow(ctx, `SELECT device_id, org_id, source FROM audit_refs WHERE seq = ?`, seq).Scan(&r.DeviceID, &r.OrgID, &r.Source)
	if errors.Is(err, sql.ErrNoRows) {
		return Refs{}, nil
	}
	return r, err
}
