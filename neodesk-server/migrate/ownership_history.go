package migrate

import (
	"errors"
	"fmt"
	"math"
	"strconv"
)

// historyGroup is a set of history records that share a source table, an
// organization recorded at the time of the event and a disposition. History
// tables can hold millions of rows, so the preview reports them grouped with
// the range of record IDs instead of one finding per row.
type historyGroup struct {
	Source         string               `json:"source"`
	Disposition    ownershipDisposition `json:"disposition"`
	Reason         string               `json:"reason_code"`
	OrganizationID string               `json:"organization_id,omitempty"`
	Records        int64                `json:"records"`
	FirstID        string               `json:"first_record_id"`
	LastID         string               `json:"last_record_id"`
	Related        []ownershipRef       `json:"related,omitempty"`
}

// historySources are the event tables the preview groups. Each keeps the
// organization of the event in org_id when the table has that column.
var historySources = []string{
	"audit_log", "audit_connections", "audit_files", "audit_alarms", "peer_connection_sessions",
	"relay_sessions", "id_change_history", "peer_availability_events", "activity_sessions",
	"activity_summaries", "dlp_events", "integration_events", "billing_period_totals", "billing_sessions",
}

// historical decides who owns a history record from the organization stamped
// on it when it was written. An unstamped record belongs to the default
// organization only when the snapshot has no explicit ownership at all.
func (p *ownershipPreview) historical(orgID string) (ownershipDisposition, string, []ownershipRef) {
	switch {
	case orgID == "" && p.report.DefaultOrganization:
		return ownershipDirect, "default_organization_history", nil
	case orgID == "":
		return ownershipHold, "historical_ownership_unproven", nil
	case !p.orgs[orgID]:
		return ownershipHold, "missing_historical_organization", []ownershipRef{{Source: "organizations", ID: orgID}}
	default:
		return ownershipDirect, "preserve_recorded_organization", nil
	}
}

func (p *ownershipPreview) addHistory(g historyGroup) {
	if g.Records == 0 {
		return
	}
	p.report.Counts.add(g.Disposition, int(g.Records))
	p.report.History = append(p.report.History, g)
}

func (p *ownershipPreview) history() error {
	for _, source := range historySources {
		table := p.cat.tables[source]
		if table == nil {
			continue
		}
		if !table.has("id") {
			return fmt.Errorf("inspect %s: missing column id", source)
		}
		org := "''"
		if table.has("org_id") {
			org = "COALESCE(CAST(org_id AS TEXT), '')"
		}
		q := "SELECT " + org + ", COUNT(*), COALESCE(CAST(MIN(id) AS TEXT), ''), COALESCE(CAST(MAX(id) AS TEXT), '') FROM " +
			p.qualified(source) + " GROUP BY 1 ORDER BY 1"
		if err := p.groups(source, q, func(orgID string, _ bool) (ownershipDisposition, string, string, []ownershipRef) {
			disposition, reason, related := p.historical(orgID)
			return disposition, reason, orgID, related
		}); err != nil {
			return err
		}
	}

	// Ledger entries and work reports belong to the billing session they
	// were written for.
	if p.cat.tables["billing_sessions"] != nil {
		for _, source := range []string{"billing_session_ledger", "billing_work_reports"} {
			if p.cat.tables[source] == nil {
				continue
			}
			q := "SELECT COALESCE(CAST(b.org_id AS TEXT), ''), CASE WHEN b.id IS NULL THEN 1 ELSE 0 END, COUNT(*), " +
				"COALESCE(CAST(MIN(r.id) AS TEXT), ''), COALESCE(CAST(MAX(r.id) AS TEXT), '') FROM " + p.qualified(source) +
				" r LEFT JOIN " + p.qualified("billing_sessions") + " b ON CAST(b.id AS TEXT) = CAST(r.session_id AS TEXT)" +
				" GROUP BY 1, 2 ORDER BY 1, 2"
			if err := p.groups(source, q, func(orgID string, missingParent bool) (ownershipDisposition, string, string, []ownershipRef) {
				if missingParent {
					return ownershipHold, "missing_billing_session", "", nil
				}
				disposition, reason, related := p.historical(orgID)
				return disposition, reason, orgID, related
			}); err != nil {
				return err
			}
		}
	}
	return p.recordings()
}

// groups runs a grouping query and adds a history group per row. The query
// returns the organization, optionally a 0/1 flag for a missing parent, the
// record count and the first and last record ID.
func (p *ownershipPreview) groups(source, q string, decide func(orgID string, missingParent bool) (ownershipDisposition, string, string, []ownershipRef)) error {
	rows, err := p.tx.QueryContext(p.ctx, q)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", source, err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return fmt.Errorf("inspect %s: %w", source, err)
	}
	withParent := len(columns) == 5
	for rows.Next() {
		var g historyGroup
		var missing int
		dest := []any{&g.OrganizationID, &g.Records, &g.FirstID, &g.LastID}
		if withParent {
			dest = []any{&g.OrganizationID, &missing, &g.Records, &g.FirstID, &g.LastID}
		}
		if err := rows.Scan(dest...); err != nil {
			return fmt.Errorf("read %s: %w", source, err)
		}
		g.Source = source
		g.Disposition, g.Reason, g.OrganizationID, g.Related = decide(g.OrganizationID, missing == 1)
		p.addHistory(g)
	}
	return rows.Err()
}

func (p *ownershipPreview) recordings() error {
	recordings := make(map[string]bool)
	if err := p.scan("recording_recordings", []string{"id", "org_id", "?head_len"}, func(row []string) error {
		recordings[row[0]] = true
		if row[2] != "" && row[2] != "0" {
			bytes, err := strconv.ParseInt(row[2], 10, 64)
			if err != nil || bytes < 0 || bytes > math.MaxInt64-p.report.Recordings.HeaderBytes {
				return errors.New("invalid or overflowing header byte count")
			}
			p.report.Recordings.Headers++
			p.report.Recordings.HeaderBytes += bytes
		}
		f := finding("recording_recordings", row[0], ownershipHold, "")
		f.Disposition, f.Reason, f.Related = p.historical(row[1])
		if f.Disposition == ownershipDirect && row[1] != "" {
			f.OrganizationID = row[1]
		}
		p.add(f)
		return nil
	}); err != nil {
		return err
	}
	p.report.Recordings.Recordings = len(recordings)
	return p.scan("recording_pieces", []string{"recording_id", "pos", "stored"}, func(row []string) error {
		p.report.Recordings.Pieces++
		bytes, err := strconv.ParseInt(row[2], 10, 64)
		if err != nil || bytes < 0 || bytes > math.MaxInt64-p.report.Recordings.StoredBytes {
			return errors.New("invalid or overflowing stored byte count")
		}
		p.report.Recordings.StoredBytes += bytes
		if !recordings[row[0]] {
			p.report.Recordings.Orphaned++
			f := finding("recording_pieces", row[0]+"/"+row[1], ownershipHold, "missing_recording_metadata")
			f.Related = []ownershipRef{{Source: "recording_recordings", ID: row[0]}}
			p.add(f)
		}
		return nil
	})
}
