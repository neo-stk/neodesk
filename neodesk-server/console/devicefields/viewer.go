package devicefields

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Permissions of device fields.
const (
	// PermEdit sets and clears the values of the fields an account sees.
	PermEdit = "device.fields_edit"
	// PermRestricted sees the fields marked restricted and their values.
	PermRestricted = "device.fields_restricted"
)

// Viewer is what an account may see and do with fields.
type Viewer struct {
	// UserID is the account, 0 for the server itself.
	UserID int64
	// AllOrgs sees the fields of every organization: the server-level
	// roles, and the server itself.
	AllOrgs bool
	// Orgs are the organizations the account is a member of.
	Orgs map[string]bool
	// Restricted sees restricted fields (PermRestricted).
	Restricted bool
	// Edit sets values (PermEdit).
	Edit bool
	// ManageServer defines the fields of the whole server and of every
	// organization: an account with device.fields_edit and an admin role
	// or server.config, as Settings › Device fields asks.
	ManageServer bool
	// ManagedOrgs are the organizations where the account is an owner or
	// an admin (org_users.role): with device.fields_edit it defines the
	// fields of these, and no others.
	ManagedOrgs map[string]bool
}

// System sees and may do everything: the server's own jobs (alerts,
// backups, enrollment). Nothing it reads goes to an account.
var System = &Viewer{AllOrgs: true, Restricted: true, Edit: true, ManageServer: true}

// Outside is what may leave the server for a receiver that is no account
// (a webhook, a SIEM): the fields of the server and of every organization,
// an organization's only on its own devices (Service.Values), and never a
// restricted field. It edits nothing.
var Outside = &Viewer{AllOrgs: true}

// Sees reports whether the viewer sees the field and its values.
func (v *Viewer) Sees(f *Field) bool {
	if v == nil {
		return false
	}
	if f.Restricted && !v.Restricted {
		return false
	}
	return f.OrgID == "" || v.AllOrgs || v.Orgs[f.OrgID]
}

// Manages reports whether the viewer may define fields of the
// organization orgID ("" for the whole server). Every route that creates,
// changes, orders or deletes a definition asks it.
func (v *Viewer) Manages(orgID string) bool {
	if v == nil || !v.Edit {
		return false
	}
	return v.ManageServer || orgID != "" && v.ManagedOrgs[orgID]
}

// Memberships reads the organizations an account is a member of, and
// those where it is an owner or an admin, from org_users: the rows linked
// to the account (server_user_id), and on a database whose org_users has
// no such column the rows with its username. A database without
// org_users (the console's own tests) gives none.
func Memberships(ctx context.Context, db *store.DB, userID int64, username string) (orgs, managed map[string]bool) {
	orgs, managed = map[string]bool{}, map[string]bool{}
	if userID == 0 && username == "" {
		return orgs, managed
	}
	rows, err := db.Query(ctx, `SELECT org_id, role FROM org_users WHERE server_user_id = ? AND server_user_id > 0`, userID)
	if err != nil {
		// A name proves nothing while the accounts are linked: a read that
		// failed for another reason than the missing column gives none
		if linked, colErr := hasColumn(ctx, db, "org_users", "server_user_id"); colErr != nil || linked {
			return orgs, managed
		}
		rows, err = db.Query(ctx, `SELECT org_id, role FROM org_users WHERE username = ?`, username)
		if err != nil {
			return orgs, managed
		}
	}
	defer rows.Close()
	for rows.Next() {
		var org string
		var role *string
		if rows.Scan(&org, &role) != nil {
			continue
		}
		orgs[org] = true
		if role != nil {
			if r := strings.ToLower(*role); r == "owner" || r == "admin" {
				managed[org] = true
			}
		}
	}
	return orgs, managed
}

func hasColumn(ctx context.Context, db *store.DB, table, name string) (bool, error) {
	var n int
	err := db.QueryRow(ctx, db.Pick(
		`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`,
		`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?`), table, name).Scan(&n)
	return n > 0, err
}

// DeviceOrgs reads the organizations of devices from org_devices: every
// device when ids is nil. A database without org_devices gives none.
func DeviceOrgs(ctx context.Context, db *store.DB, ids []string) map[string]map[string]bool {
	out, _ := ReadDeviceOrgs(ctx, db, ids)
	return out
}

// ReadDeviceOrgs is DeviceOrgs that says when they couldn't all be read.
func ReadDeviceOrgs(ctx context.Context, db *store.DB, ids []string) (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{}
	query := `SELECT device_id, org_id FROM org_devices`
	var args []any
	if ids != nil {
		if len(ids) == 0 {
			return out, nil
		}
		if len(ids) <= 500 {
			query += ` WHERE device_id IN (` + placeholders(len(ids)) + `)`
			for _, id := range ids {
				args = append(args, id)
			}
		}
	}
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		if there, look := hasColumn(ctx, db, "org_devices", "device_id"); look == nil && !there {
			return out, nil
		}
		return out, fmt.Errorf("read the organizations of devices: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var device, org string
		if scan := rows.Scan(&device, &org); scan != nil {
			err = scan
			continue
		}
		if out[device] == nil {
			out[device] = map[string]bool{}
		}
		out[device][org] = true
	}
	return out, errors.Join(err, rows.Err())
}

// applies reports whether the field applies to a device in the
// organizations orgs: a field of the server applies to every device, a
// field of an organization to that organization's devices.
func applies(f *Field, orgs map[string]bool) bool {
	return f.OrgID == "" || orgs[f.OrgID]
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?, ", n-1) + "?"
}
