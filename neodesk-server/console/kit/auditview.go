package kit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// AuditView is the entries of the audit log the account of the request may
// read (auditlog.View). Every route that shows entries asks it, and answers
// an error with an error: an account whose devices can't be read sees no
// entries, never all of them.
func (d *Deps) AuditView(r *http.Request) (auditlog.View, error) {
	return d.AuditViewOf(r.Context(), User(r))
}

// AuditViewOf is AuditView for an account, such as the one a report is
// made for.
func (d *Deps) AuditViewOf(ctx context.Context, user *session.User) (auditlog.View, error) {
	if user == nil || user.ID == 0 {
		return auditlog.View{}, nil
	}
	if SeesEveryDevice(user.Role) || d.DeviceGroups == nil || d.Backend == nil {
		return auditlog.View{All: true, UserID: user.ID}, nil
	}
	limited, err := d.DeviceGroups.DeviceScopeForUser(ctx, user, nil)
	if err != nil {
		return auditlog.View{}, fmt.Errorf("the account's devices: %w", err)
	}
	if limited == nil {
		return auditlog.View{All: true, UserID: user.ID}, nil
	}
	devices := d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{})
	if len(devices) == 0 && d.GoAPI != nil {
		// The list is empty too when the server didn't answer
		if _, err := d.GoAPI.Get(ctx, "/peers"); err != nil {
			return auditlog.View{}, fmt.Errorf("the list of devices: %w", err)
		}
	}
	scope, err := d.DeviceGroups.DeviceScopeForUser(ctx, user, devices)
	if err != nil {
		return auditlog.View{}, fmt.Errorf("the account's devices: %w", err)
	}
	if scope == nil {
		return auditlog.View{}, errors.New("the account's devices changed while they were read")
	}
	view := auditlog.View{UserID: user.ID}
	there := map[string]bool{}
	// Only what is there now: a grant can name a deleted device
	for _, device := range devicegroups.ScopeDevices(devices) {
		if there[device.ID] = true; device.ID != "" && scope.Has(device.ID) {
			view.Devices = append(view.Devices, device.ID)
		}
	}
	former, err := d.formerIDs(ctx, view.Devices, there)
	if err != nil {
		return auditlog.View{}, fmt.Errorf("the devices' former IDs: %w", err)
	}
	view.Devices = append(view.Devices, former...)
	if d.Store != nil {
		var name string
		var made store.Time
		err := store.SelectRow(ctx, d.Store, `SELECT username, created_at FROM users WHERE id = ?`, user.ID).Scan(&name, &made)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return auditlog.View{}, fmt.Errorf("the account: %w", err)
		}
		view.Account = name
		view.Since, _ = made.Instant()
	}
	return view, nil
}

// formerIDs are the IDs the devices had before theirs was changed, and that
// no device has now: entries keep the ID of their time.
func (d *Deps) formerIDs(ctx context.Context, ids []string, there map[string]bool) ([]string, error) {
	if d.Store == nil || len(ids) == 0 {
		return nil, nil
	}
	// The API server makes the table: a database without it has no changes
	var table string
	err := d.Store.QueryRow(ctx, d.Store.Pick(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'id_change_history'`,
		`SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'id_change_history'`)).Scan(&table)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(ids))
	for _, id := range ids {
		known[id] = true
	}
	var out []string
	// An ID can have changed more than once
	for next := ids; len(next) > 0; {
		list, _ := json.Marshal(next)
		rows, err := d.Store.Query(ctx, `SELECT DISTINCT old_id FROM id_change_history WHERE new_id `+
			d.Store.Pick("IN (SELECT value FROM json_each(?))", "= ANY(ARRAY(SELECT jsonb_array_elements_text(?::jsonb)))"), string(list))
		if err != nil {
			return nil, err
		}
		next = nil
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			if id != "" && !known[id] && !there[id] {
				known[id] = true
				next = append(next, id)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		rows.Close()
		out = append(out, next...)
	}
	return out, nil
}

// NumberEntries gives the rows of a limited view numbers of their own for
// their ids, from first for the newest down: the tables' ids would tell
// how many others there are.
func NumberEntries(view auditlog.View, rows []*goapi.Object, first float64) {
	if !view.Limited() {
		return
	}
	for i, row := range rows {
		row.Set("id", first-float64(i))
	}
}
