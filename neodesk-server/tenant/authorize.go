// Package tenant authorizes a verified principal within an organization.
package tenant

import (
	"context"
	"database/sql"
	"errors"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

var (
	ErrDenied      = errors.New("tenant access denied")
	ErrUnavailable = errors.New("tenant ownership is unavailable")
)

const (
	SignInLocal     = "local"
	SignInFederated = "federated"
)

// Actor comes from verified authentication. OrganizationID is the scope
// of that proof. Authentication adapters must supply both IDs.
type Actor struct {
	PrincipalID, OrganizationID, SignInMethod string
}

// Request names the route organization and the optional target it acts on.
type Request struct {
	OrganizationID, Permission, DeviceID string
	Historical                           *HistoricalRecord
}

// HistoricalRecord is a history record a request reads: its table and the
// organization stamped on it when it was written, "" for none. A stamped
// record belongs to that organization; an unstamped one to the owner the
// migration recorded for its table, or to nobody while it is held.
type HistoricalRecord struct {
	Source, RecordedOrganizationID string
}

type Authorization struct {
	OrganizationID string
	Revision       int64
}

// Authorizer uses the same primary store as membership and ownership writes.
// Prepared ownership can be read in an explicitly enabled pilot.
type Authorizer struct {
	DB    *store.DB
	Pilot bool
}

// Within checks authority and runs work in the same transaction. Changes
// to grants must take the organization's row lock and advance its revision.
func (a Authorizer) Within(ctx context.Context, actor Actor, request Request, work func(*store.Tx, Authorization) error) error {
	return a.DB.InTx(ctx, func(tx *store.Tx) error {
		access, err := a.authorize(ctx, tx, actor, request)
		if err != nil {
			return err
		}
		return work(tx, access)
	})
}

func (a Authorizer) ready(ctx context.Context, tx *store.Tx) error {
	var checkpoint string
	err := tx.QueryRow(ctx, "SELECT checkpoint FROM tenant_ownership_migration WHERE id = 1").Scan(&checkpoint)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnavailable
	}
	if err != nil {
		return err
	}
	if checkpoint != "active" && !(a.Pilot && checkpoint == "prepared") {
		return ErrUnavailable
	}
	return nil
}

func (a Authorizer) authorize(ctx context.Context, tx *store.Tx, actor Actor, req Request) (Authorization, error) {
	var access Authorization
	if actor.PrincipalID == "" || req.OrganizationID == "" || actor.OrganizationID != req.OrganizationID || req.Permission == "" {
		return access, ErrDenied
	}
	if err := a.ready(ctx, tx); err != nil {
		return access, err
	}
	query := `SELECT o.status, o.sign_in_policy, o.auth_revision, p.status, m.status
		FROM tenant_organizations o
		JOIN tenant_memberships m ON m.org_id = o.org_id AND m.principal_id = ?
		JOIN tenant_principals p ON p.id = m.principal_id
		WHERE o.org_id = ?`
	if tx.Dialect() == store.Postgres {
		query += " FOR SHARE OF o, p, m"
	}
	var orgStatus, policy, actorStatus, membershipStatus string
	err := tx.QueryRow(ctx, query, actor.PrincipalID, req.OrganizationID).
		Scan(&orgStatus, &policy, &access.Revision, &actorStatus, &membershipStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return access, ErrDenied
	}
	if err != nil {
		return access, err
	}
	if orgStatus != "active" || actorStatus != "active" || membershipStatus != "active" || !acceptsSignIn(policy, actor.SignInMethod) {
		return access, ErrDenied
	}
	const permissions = `WITH actor_roles AS (
			SELECT role_id FROM tenant_role_assignments WHERE org_id = ? AND principal_id = ?
			UNION
			SELECT gr.role_id FROM tenant_group_assignments ga
			JOIN tenant_group_roles gr ON gr.org_id = ga.org_id AND gr.group_id = ga.group_id
			WHERE ga.org_id = ? AND ga.principal_id = ?
		)
		SELECT CASE WHEN COUNT(CASE WHEN p.effect = 'deny' THEN 1 END) = 0
			AND COUNT(CASE WHEN p.effect = 'allow' THEN 1 END) > 0 THEN 1 ELSE 0 END
		FROM tenant_role_permissions p JOIN actor_roles a ON a.role_id = p.role_id
		WHERE p.org_id = ? AND p.permission = ?`
	var permitted int
	err = tx.QueryRow(ctx, permissions, req.OrganizationID, actor.PrincipalID, req.OrganizationID,
		actor.PrincipalID, req.OrganizationID, req.Permission).Scan(&permitted)
	if err != nil {
		return access, err
	}
	if permitted != 1 {
		return access, ErrDenied
	}
	if req.DeviceID != "" {
		var owner string
		err := tx.QueryRow(ctx, "SELECT org_id FROM tenant_device_owners WHERE org_id = ? AND device_id = ?",
			req.OrganizationID, req.DeviceID).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			return access, ErrDenied
		}
		if err != nil {
			return access, err
		}
	}
	if target := req.Historical; target != nil {
		owner, err := historicalOwner(ctx, tx, *target)
		if err != nil {
			return access, err
		}
		if owner != req.OrganizationID {
			return access, ErrDenied
		}
	}
	access.OrganizationID = req.OrganizationID
	return access, nil
}

func acceptsSignIn(policy, method string) bool {
	switch method {
	case SignInLocal:
		return policy == "local" || policy == "local_or_federated"
	case SignInFederated:
		return policy == "federated" || policy == "local_or_federated"
	default:
		return false
	}
}

// historicalOwner is the organization a history record belongs to, "" when
// it is held.
func historicalOwner(ctx context.Context, tx *store.Tx, record HistoricalRecord) (string, error) {
	if record.Source == "" {
		return "", nil
	}
	if record.RecordedOrganizationID != "" {
		var n int
		err := tx.QueryRow(ctx, "SELECT COUNT(*) FROM tenant_organizations WHERE org_id = ?", record.RecordedOrganizationID).Scan(&n)
		if err != nil || n == 0 {
			return "", err
		}
		return record.RecordedOrganizationID, nil
	}
	var owner sql.NullString
	err := tx.QueryRow(ctx, "SELECT owner_org_id FROM tenant_history_owners WHERE source = ? AND disposition = 'direct'",
		record.Source).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return owner.String, nil
}

// AuthorizePlatform checks that an active principal holds an explicit grant
// for a platform operation. Tenant roles never grant one.
func (a Authorizer) AuthorizePlatform(ctx context.Context, principalID, operation string) error {
	if principalID == "" || !IsPlatformOperation(operation) {
		return ErrDenied
	}
	return a.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := a.ready(ctx, tx); err != nil {
			return err
		}
		var n int
		err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM tenant_platform_grants g
			JOIN tenant_principals p ON p.id = g.principal_id AND p.status = 'active'
			WHERE g.principal_id = ? AND g.operation = ?`, principalID, operation).Scan(&n)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrDenied
		}
		return nil
	})
}
