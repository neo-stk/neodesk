package migrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/google/uuid"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

type tenantOwnershipState struct {
	InstallationID string
	DefaultOrgID   string
	Digest         string
	Checkpoint     string
}

type tenantMapping struct {
	LegacyTenantID string `json:"legacy_tenant_id"`
	OrganizationID string `json:"organization_id"`
	EvidenceID     string `json:"evidence_id"`
	ReviewedBy     string `json:"reviewed_by"`
}

// platformMapping is a reviewed decision that a legacy account keeps one
// platform operation.
type platformMapping struct {
	UserID     string `json:"user_id"`
	Operation  string `json:"operation"`
	EvidenceID string `json:"evidence_id"`
	ReviewedBy string `json:"reviewed_by"`
}

type ownershipMappingFile struct {
	Tenants        []tenantMapping   `json:"legacy_tenants"`
	PlatformGrants []platformMapping `json:"platform_grants"`
}

func runOwnershipBackfill(ctx context.Context, source, mappingPath string, stdout, stderr io.Writer) error {
	var review ownershipMappingFile
	if mappingPath != "" {
		var err error
		review, err = readOwnershipMappingFile(mappingPath)
		if err != nil {
			return err
		}
	}
	var open func(context.Context, string) (*sql.DB, func(), error)
	pg := isPG(source)
	if pg {
		open = openOwnershipSource
	} else {
		open = func(_ context.Context, source string) (*sql.DB, func(), error) {
			return openOwnershipSQLite(source, true)
		}
	}
	handle, closeHandle, err := open(ctx, source)
	if err != nil {
		return err
	}
	defer closeHandle()

	backfill := ownershipBackfill{db: handle, pg: pg}
	plan, state, err := backfill.prepare(ctx, review)
	if err != nil {
		return err
	}
	if err := backfill.apply(ctx, plan, state, "prepared"); err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(struct {
		Checkpoint string `json:"checkpoint"`
		ownershipReport
	}{Checkpoint: "prepared", ownershipReport: plan.Report}); err != nil {
		return err
	}
	return plan.Report.summarize(stderr)
}

func readOwnershipMappingFile(path string) (ownershipMappingFile, error) {
	var review ownershipMappingFile
	f, err := os.Open(path)
	if err != nil {
		return review, err
	}
	defer f.Close()
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&review); err != nil {
		return review, fmt.Errorf("decode ownership mappings: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return review, errors.New("expected one JSON object in the ownership mapping file")
	}
	return review, nil
}

type ownershipBackfill struct {
	db *sql.DB
	pg bool
}

func (b ownershipBackfill) inTransaction(ctx context.Context, fn func(*ownershipTx) error) error {
	opts := &sql.TxOptions{}
	if b.pg {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := b.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(&ownershipTx{Tx: tx, ctx: ctx, pg: b.pg}); err != nil {
		return err
	}
	return tx.Commit()
}

type ownershipTx struct {
	*sql.Tx
	ctx context.Context
	pg  bool
}

func (t ownershipTx) bind(query string) string {
	if t.pg {
		return store.Rebind(query)
	}
	return query
}

func (t ownershipTx) exec(query string, args ...any) error {
	_, err := t.ExecContext(t.ctx, t.bind(query), args...)
	return err
}

func (t ownershipTx) migrationState() (tenantOwnershipState, error) {
	query := `SELECT installation_id, COALESCE(default_org_id, ''), snapshot_digest, checkpoint
		FROM tenant_ownership_migration WHERE id = 1`
	if t.pg {
		query += " FOR UPDATE"
	}
	var state tenantOwnershipState
	err := t.QueryRowContext(t.ctx, query).Scan(&state.InstallationID, &state.DefaultOrgID, &state.Digest, &state.Checkpoint)
	return state, err
}

func (b ownershipBackfill) prepare(ctx context.Context, review ownershipMappingFile) (ownershipBackfillPlan, tenantOwnershipState, error) {
	var plan ownershipBackfillPlan
	var state tenantOwnershipState
	err := b.inTransaction(ctx, func(tx *ownershipTx) error {
		cat, err := readCatalog(ctx, tx, b.pg)
		if err != nil {
			return err
		}
		if cat.tables["organizations"] == nil || cat.tables["peers"] == nil || cat.tables["users"] == nil {
			return errors.New("the backfill requires a current NeoDesk server schema with organizations, peers, and users")
		}
		// The server installs these tables at start; a database last opened
		// by an older version gets them here.
		if err := db.EnsureTenantSchema(func(query string) error { return tx.exec(query) }); err != nil {
			return err
		}

		if err := tx.exec(`INSERT INTO tenant_ownership_migration (id, installation_id)
			VALUES (1, ?) ON CONFLICT (id) DO NOTHING`, uuid.NewString()); err != nil {
			return err
		}
		state, err = tx.migrationState()
		if err != nil {
			return err
		}
		if state.Checkpoint == "active" {
			return errors.New("tenant ownership is active for this installation")
		}
		snapshot, err := readOwnershipSnapshot(ctx, tx.Tx, b.pg, state.DefaultOrgID)
		if err != nil {
			return err
		}
		plan, err = makeBackfillPlan(snapshot, state, review)
		if err != nil {
			return err
		}
		digest, err := plan.digest()
		if err != nil {
			return err
		}
		if digest == state.Digest {
			return nil
		}
		// These are staging projections. The durable cross-reference and the
		// canonical organization records survive reconciliation.
		for _, table := range []string{
			"tenant_history_owners", "tenant_migration_records", "tenant_device_owners", "tenant_platform_grants",
			"tenant_role_assignments", "tenant_group_assignments", "tenant_memberships", "tenant_group_roles",
			"tenant_role_permissions", "tenant_groups", "tenant_roles", "tenant_principal_sources", "tenant_principals",
		} {
			if err := tx.exec("DELETE FROM " + table); err != nil {
				return err
			}
		}
		state.Digest, state.Checkpoint = digest, "plan"
		if plan.DefaultOrgID != "" {
			state.DefaultOrgID = plan.DefaultOrgID
		}
		return tx.exec(`UPDATE tenant_ownership_migration SET snapshot_digest = ?, checkpoint = ?, default_org_id = ? WHERE id = 1`,
			state.Digest, state.Checkpoint, store.NullIfEmpty(state.DefaultOrgID))
	})
	if err != nil {
		return plan, state, fmt.Errorf("prepare ownership backfill: %w", err)
	}
	return plan, state, nil
}

func (b ownershipBackfill) apply(ctx context.Context, plan ownershipBackfillPlan, expected tenantOwnershipState, through string) error {
	stages := []struct {
		from, to string
		write    func(*ownershipTx) error
	}{
		{"plan", "organizations", plan.writeOrganizations},
		{"organizations", "principals", plan.writePrincipals},
		{"principals", "devices", plan.writeDeviceOwners},
		{"devices", "prepared", func(tx *ownershipTx) error {
			if err := plan.writeRecords(tx); err != nil {
				return err
			}
			return plan.verify(tx)
		}},
	}
	for _, stage := range stages {
		err := b.inTransaction(ctx, func(tx *ownershipTx) error {
			current, err := tx.migrationState()
			if err != nil {
				return err
			}
			if current.Digest != expected.Digest || current.Checkpoint == "active" {
				return errors.New("ownership migration changed while preparing this snapshot")
			}
			if current.Checkpoint != stage.from {
				return nil
			}
			if err := stage.write(tx); err != nil {
				return err
			}
			return tx.exec("UPDATE tenant_ownership_migration SET checkpoint = ? WHERE id = 1", stage.to)
		})
		if err != nil {
			return fmt.Errorf("checkpoint %s: %w", stage.to, err)
		}
		if stage.to == through {
			return nil
		}
	}
	return fmt.Errorf("unknown ownership checkpoint %q", through)
}
