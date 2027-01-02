package migrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

type ownershipDisposition string

const (
	ownershipDirect   ownershipDisposition = "direct"
	ownershipDecision ownershipDisposition = "operator_decision"
	ownershipHold     ownershipDisposition = "hold"
)

type ownershipRef struct {
	Source string `json:"source"`
	ID     string `json:"record_id"`
}

type ownershipFinding struct {
	ownershipRef
	Disposition    ownershipDisposition `json:"disposition"`
	Reason         string               `json:"reason_code"`
	Additional     []string             `json:"additional_reason_codes,omitempty"`
	OrganizationID string               `json:"organization_id,omitempty"`
	Related        []ownershipRef       `json:"related,omitempty"`
}

type ownershipCounts struct {
	Direct            int `json:"direct"`
	OperatorDecisions int `json:"operator_decisions"`
	Hold              int `json:"hold"`
}

// add counts n records with the disposition.
func (c *ownershipCounts) add(disposition ownershipDisposition, n int) {
	switch disposition {
	case ownershipDirect:
		c.Direct += n
	case ownershipDecision:
		c.OperatorDecisions += n
	case ownershipHold:
		c.Hold += n
	}
}

type recordingAssetCounts struct {
	Recordings  int   `json:"recordings"`
	Pieces      int   `json:"pieces"`
	Headers     int   `json:"headers"`
	Orphaned    int   `json:"orphaned_pieces"`
	StoredBytes int64 `json:"stored_bytes_in_piece_metadata"`
	HeaderBytes int64 `json:"logical_bytes_in_header_metadata"`
}

type ownershipReport struct {
	Version             int                  `json:"version"`
	DefaultOrganization bool                 `json:"propose_default_organization"`
	Counts              ownershipCounts      `json:"counts"`
	Recordings          recordingAssetCounts `json:"recording_assets"`
	Findings            []ownershipFinding   `json:"findings"`
	History             []historyGroup       `json:"history"`
}

func runOwnershipPreview(ctx context.Context, source string, jsonOut, summaryOut io.Writer) error {
	handle, closeHandle, err := openOwnershipSource(ctx, source)
	if err != nil {
		return err
	}
	defer closeHandle()

	pg := isPG(source)
	options := &sql.TxOptions{ReadOnly: true}
	if pg {
		options.Isolation = sql.LevelRepeatableRead
	}
	tx, err := handle.BeginTx(ctx, options)
	if err != nil {
		return fmt.Errorf("begin a read-only snapshot: %w", err)
	}
	defer tx.Rollback()

	p, err := readOwnershipSnapshot(ctx, tx, pg, "")
	if err != nil {
		return err
	}
	if err := tx.Rollback(); err != nil {
		return fmt.Errorf("close the read-only snapshot: %w", err)
	}
	report := &p.report
	if err := json.NewEncoder(jsonOut).Encode(report); err != nil {
		return fmt.Errorf("write ownership report: %w", err)
	}
	return report.summarize(summaryOut)
}

func readOwnershipSnapshot(ctx context.Context, tx *sql.Tx, pg bool, migrationDefault string) (*ownershipPreview, error) {
	schema := "main"
	if pg {
		// Fail if policies would hide rows from the migration reader.
		if _, err := tx.ExecContext(ctx, "SET LOCAL row_security = off"); err != nil {
			return nil, fmt.Errorf("disable PostgreSQL row filtering for the preview: %w", err)
		}
		if err := tx.QueryRowContext(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
			return nil, fmt.Errorf("read the PostgreSQL source schema: %w", err)
		}
	}
	cat, err := readCatalog(ctx, tx, pg)
	if err != nil {
		return nil, err
	}
	if cat.tables["users"] == nil || (cat.tables["peer"] == nil && cat.tables["peers"] == nil) {
		return nil, errors.New("expected a NeoDesk database with users and a device registry")
	}
	p := ownershipPreview{
		ctx: ctx, tx: tx, cat: cat, schema: quoteIdent(schema), migrationDefault: migrationDefault,
		report:  ownershipReport{Version: 1, Findings: []ownershipFinding{}, History: []historyGroup{}},
		orgs:    make(map[string]bool),
		tenants: make(map[string]bool),
	}
	if err := p.inspect(); err != nil {
		return nil, err
	}
	return &p, nil
}

func (r *ownershipReport) summarize(out io.Writer) error {
	var summary strings.Builder
	fmt.Fprintf(&summary, "Ownership preview: %d direct mappings, %d operator decisions, %d held records.\n",
		r.Counts.Direct, r.Counts.OperatorDecisions, r.Counts.Hold)
	if r.DefaultOrganization {
		summary.WriteString("Proposed default organization requires approval of the installation's ownership history.\n")
	}
	fmt.Fprintf(&summary, "Recording metadata: %d recordings, %d pieces (%d orphaned), %d stored bytes, %d headers (%d logical bytes).\n",
		r.Recordings.Recordings, r.Recordings.Pieces, r.Recordings.Orphaned, r.Recordings.StoredBytes, r.Recordings.Headers, r.Recordings.HeaderBytes)

	review := make(map[string]int)
	for _, finding := range r.Findings {
		if finding.Disposition != ownershipDirect {
			review[finding.Reason]++
		}
	}
	for _, group := range r.History {
		if group.Disposition != ownershipDirect {
			review[group.Reason] += int(group.Records)
		}
	}
	reasons := make([]string, 0, len(review))
	for reason := range review {
		reasons = append(reasons, reason)
	}
	slices.Sort(reasons)
	for _, reason := range reasons {
		fmt.Fprintf(&summary, "  %s: %d\n", reason, review[reason])
	}
	_, err := io.WriteString(out, summary.String())
	return err
}

func openOwnershipSource(ctx context.Context, source string) (*sql.DB, func(), error) {
	if isPG(source) {
		handle, closeHandle, err := openPostgres(ctx, source)
		if err != nil {
			// A parse or connect error can contain the supplied DSN.
			return nil, nil, errors.New("open PostgreSQL source: check the DSN and database access")
		}
		return handle, closeHandle, nil
	}
	return openOwnershipSQLite(source, false)
}

func openOwnershipSQLite(source string, write bool) (*sql.DB, func(), error) {
	path, err := filepath.Abs(source)
	if err != nil {
		return nil, nil, err
	}
	if err := requireFile(path); err != nil {
		return nil, nil, err
	}
	uriPath := filepath.ToSlash(path)
	if filepath.VolumeName(path) != "" && !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	query := "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"
	if write {
		query = "mode=rw&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"
	}
	uri := url.URL{Scheme: "file", Path: uriPath, RawQuery: query}
	handle, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, nil, err
	}
	return handle, func() { _ = handle.Close() }, nil
}

type ownershipPreview struct {
	ctx              context.Context
	tx               *sql.Tx
	cat              *catalog
	schema           string
	migrationDefault string
	report           ownershipReport
	orgs             map[string]bool
	tenants          map[string]bool
}

// scan selects only fields needed to examine ownership. Optional legacy
// tables are skipped, but a missing required column in a present table fails
// the preview. A "?" prefix allows a column absent on older releases.
func (p *ownershipPreview) scan(tableName string, columns []string, visit func([]string) error) error {
	table := p.cat.tables[tableName]
	if table == nil {
		return nil
	}
	expressions := make([]string, len(columns))
	for i, name := range columns {
		columnName, optional := strings.CutPrefix(name, "?")
		switch {
		case table.has(columnName):
			expressions[i] = "COALESCE(CAST(" + quoteIdent(columnName) + " AS TEXT), '')"
		case optional:
			expressions[i] = "''"
		default:
			return fmt.Errorf("inspect %s: missing column %s", tableName, columnName)
		}
	}
	rows, err := p.tx.QueryContext(p.ctx, "SELECT "+strings.Join(expressions, ", ")+" FROM "+p.qualified(tableName))
	if err != nil {
		return fmt.Errorf("inspect %s: %w", tableName, err)
	}
	defer rows.Close()

	fields := make([]string, len(columns))
	dest := make([]any, len(columns))
	for i := range fields {
		dest[i] = &fields[i]
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return fmt.Errorf("read %s: %w", tableName, err)
		}
		if err := visit(fields); err != nil {
			return fmt.Errorf("inspect %s: %w", tableName, err)
		}
	}
	return rows.Err()
}

func (p *ownershipPreview) qualified(table string) string {
	return p.schema + "." + quoteIdent(table)
}

func (p *ownershipPreview) add(f ownershipFinding) {
	if f.ID == "" {
		f.Disposition, f.Reason, f.OrganizationID = ownershipHold, "missing_record_identifier", ""
	}
	p.report.Counts.add(f.Disposition, 1)
	p.report.Findings = append(p.report.Findings, f)
}

func finding(source, id string, disposition ownershipDisposition, reason string) ownershipFinding {
	return ownershipFinding{ownershipRef: ownershipRef{Source: source, ID: id}, Disposition: disposition, Reason: reason}
}

func (p *ownershipPreview) inspect() error {
	explicitOrganizations := 0
	for _, tableName := range []string{"organizations", "tenants"} {
		if err := p.scan(tableName, []string{"id"}, func(row []string) error {
			if tableName == "organizations" {
				p.orgs[row[0]] = row[0] != ""
				if p.migrationDefault != "" && row[0] == p.migrationDefault {
					return nil
				}
				explicitOrganizations++
				f := finding(tableName, row[0], ownershipDirect, "preserve_organization_id")
				f.OrganizationID = row[0]
				p.add(f)
			} else {
				p.tenants[row[0]] = row[0] != ""
			}
			return nil
		}); err != nil {
			return err
		}
	}

	if explicitOrganizations == 0 && len(p.tenants) == 0 {
		hasExplicitScope, err := p.hasOwnershipReferences()
		if err != nil {
			return err
		}
		p.report.DefaultOrganization = !hasExplicitScope
	}
	if p.report.DefaultOrganization {
		p.add(finding("installation", "default", ownershipDecision, "create_default_organization"))
	}
	if err := p.devices(p.tenants); err != nil {
		return err
	}
	if err := p.accounts(p.tenants); err != nil {
		return err
	}
	if err := p.history(); err != nil {
		return err
	}
	sort.Slice(p.report.Findings, func(i, j int) bool {
		a, b := p.report.Findings[i], p.report.Findings[j]
		return a.Source < b.Source || a.Source == b.Source && a.ID < b.ID
	})
	return nil
}

func (p *ownershipPreview) hasOwnershipReferences() (bool, error) {
	// Some tables identify the kind of target separately from the owner ID.
	scopes := map[string]struct{ kind, id string }{
		"billing_contracts": {"target_type", "target_key"},
		"recording_rules":   {"scope", "scope_id"},
		"resource_policies": {"scope", "scope_id"},
	}
	for _, name := range p.cat.names() {
		table := p.cat.tables[name]
		conditions := make([]string, 0, 3)
		var args []any
		organizationReference := func(column string) string {
			id := "CAST(" + quoteIdent(column) + " AS TEXT)"
			args = append(args, p.migrationDefault)
			return id + " <> '' AND " + id + " <> ?"
		}
		for _, column := range []string{"org_id", "tenant_id"} {
			if table.has(column) {
				if column == "org_id" {
					conditions = append(conditions, "("+organizationReference(column)+")")
				} else {
					conditions = append(conditions, "CAST("+quoteIdent(column)+" AS TEXT) <> ''")
				}
			}
		}
		if scope, ok := scopes[name]; ok && table.has(scope.kind) && table.has(scope.id) {
			conditions = append(conditions, "("+quoteIdent(scope.kind)+" = 'org' AND "+organizationReference(scope.id)+")")
		}
		if len(conditions) == 0 {
			continue
		}
		q := "SELECT EXISTS (SELECT 1 FROM " + p.qualified(name) + " WHERE " + strings.Join(conditions, " OR ") + ")"
		if p.cat.pg {
			q = store.Rebind(q)
		}
		var found bool
		if err := p.tx.QueryRowContext(p.ctx, q, args...).Scan(&found); err != nil {
			return false, fmt.Errorf("check ownership references in %s: %w", name, err)
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

type deviceOwnership struct {
	registered bool
	orgs       []string
	// tokenOrgs are the organizations of the enrollment tokens the device
	// used, one entry per organization.
	tokenOrgs   []string
	assignments []ownershipRef
	tenants     []string
}

func (p *ownershipPreview) devices(tenants map[string]bool) error {
	devices := make(map[string]*deviceOwnership)
	device := func(id string) *deviceOwnership {
		if devices[id] == nil {
			devices[id] = new(deviceOwnership)
		}
		return devices[id]
	}
	for _, source := range []string{"peer", "peers"} {
		if err := p.scan(source, []string{"id"}, func(row []string) error {
			device(row[0]).registered = true
			return nil
		}); err != nil {
			return err
		}
	}
	if err := p.scan("org_devices", []string{"device_id", "org_id"}, func(row []string) error {
		d := device(row[0])
		d.orgs = append(d.orgs, row[1])
		return nil
	}); err != nil {
		return err
	}
	if err := p.scan("device_tokens", []string{"peer_id", "org_id"}, func(row []string) error {
		if row[0] == "" || row[1] == "" {
			return nil
		}
		d := device(row[0])
		if !slices.Contains(d.tokenOrgs, row[1]) {
			d.tokenOrgs = append(d.tokenOrgs, row[1])
		}
		return nil
	}); err != nil {
		return err
	}
	if err := p.scan("tenant_devices", []string{"device_id", "tenant_id", "id"}, func(row []string) error {
		d := device(row[0])
		d.tenants = append(d.tenants, row[1])
		d.assignments = append(d.assignments, ownershipRef{Source: "tenant_devices", ID: row[2]})
		return nil
	}); err != nil {
		return err
	}

	tenantCandidates := make(map[string]map[string]bool)
	for id, d := range devices {
		f := finding("device", id, ownershipHold, "device_owner_undetermined")
		switch {
		case !d.registered:
			f.Reason = "missing_device"
		case len(d.orgs) > 1 || len(d.tenants) > 1:
			f.Reason = "multiple_device_assignments"
		case len(d.tokenOrgs) > 1 || len(d.tokenOrgs) == 1 && len(d.orgs) == 1 && d.tokenOrgs[0] != d.orgs[0]:
			f.Reason = "enrollment_token_owner_disagrees"
		case len(d.tokenOrgs) == 1 && !p.orgs[d.tokenOrgs[0]]:
			f.Reason = "missing_assignment_owner"
		case (len(d.orgs) == 1 && !p.orgs[d.orgs[0]]) || (len(d.tenants) == 1 && !tenants[d.tenants[0]]):
			f.Reason = "missing_assignment_owner"
		case len(d.orgs) == 1 && len(d.tenants) == 1:
			f.Reason = "cross_model_device_assignment_unverified"
			legacy := d.tenants[0]
			if tenantCandidates[legacy] == nil {
				tenantCandidates[legacy] = make(map[string]bool)
			}
			tenantCandidates[legacy][d.orgs[0]] = true
		case len(d.tenants) == 1:
			f.Reason = "legacy_tenant_mapping_required"
		case len(d.orgs) == 1:
			f.Disposition, f.Reason, f.OrganizationID = ownershipDirect, "explicit_device_owner", d.orgs[0]
		case len(d.tokenOrgs) == 1:
			f.Disposition, f.Reason, f.OrganizationID = ownershipDirect, "enrollment_token_owner", d.tokenOrgs[0]
		case p.report.DefaultOrganization:
			f.Disposition, f.Reason = ownershipDirect, "default_organization_device"
		}
		slices.Sort(d.tenants)
		orgs := append(slices.Clone(d.orgs), d.tokenOrgs...)
		slices.Sort(orgs)
		for _, org := range slices.Compact(orgs) {
			f.Related = append(f.Related, ownershipRef{Source: "organizations", ID: org})
		}
		for _, tenant := range d.tenants {
			f.Related = append(f.Related, ownershipRef{Source: "tenants", ID: tenant})
		}
		sort.Slice(d.assignments, func(i, j int) bool { return d.assignments[i].ID < d.assignments[j].ID })
		f.Related = append(f.Related, d.assignments...)
		p.add(f)
	}
	for id := range tenants {
		f := finding("tenants", id, ownershipDecision, "legacy_tenant_mapping_required")
		if len(tenantCandidates[id]) > 1 {
			f.Reason = "legacy_tenant_spans_organizations"
		}
		for org := range tenantCandidates[id] {
			f.Related = append(f.Related, ownershipRef{Source: "organizations", ID: org})
		}
		sort.Slice(f.Related, func(i, j int) bool { return f.Related[i].ID < f.Related[j].ID })
		p.add(f)
	}
	return nil
}
