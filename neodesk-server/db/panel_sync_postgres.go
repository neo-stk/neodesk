package db

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
)

// PostgresDB implements PanelSyncStore when panel tables are in the consolidated database.
var _ PanelSyncStore = (*PostgresDB)(nil)

// hasTables reports whether all the tables are in the connection's current
// schema, where Migrate and the console create their tables. A check that
// fails is an error, never a missing table.
func (pg *PostgresDB) hasTables(names ...string) (bool, error) {
	for _, name := range names {
		var exists bool
		if err := pg.pool.QueryRow(pg.ctx,
			`SELECT EXISTS (
				SELECT 1 FROM information_schema.tables
				WHERE table_schema = current_schema() AND table_name = $1
			)`, name).Scan(&exists); err != nil {
			return false, fmt.Errorf("db: look for the table %s: %w", name, err)
		}
		if !exists {
			return false, nil
		}
	}
	return true, nil
}

// GetUserIDByUsername returns the user id from the consolidated users table.
func (pg *PostgresDB) GetUserIDByUsername(username string) (int64, error) {
	var id int64
	err := pg.pool.QueryRow(pg.ctx,
		`SELECT id FROM users WHERE username = $1`, strings.TrimSpace(username)).Scan(&id)
	if err == pgx.ErrNoRows {
		return 0, err
	}
	return id, err
}

// ListPanelDeviceGroups returns custom device groups (excludes folder_* mirror guids).
func (pg *PostgresDB) ListPanelDeviceGroups() ([]PanelDeviceGroup, error) {
	if ok, err := pg.hasTables("device_groups"); err != nil || !ok {
		return nil, err
	}
	rows, err := pg.pool.Query(pg.ctx, `
		SELECT id, guid, name, COALESCE(note,''), COALESCE(source_type,'manual'), COALESCE(tag_filter,'')
		FROM device_groups
		WHERE guid NOT LIKE 'folder_%'
		ORDER BY name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []PanelDeviceGroup
	var ids []int64
	for rows.Next() {
		var g PanelDeviceGroup
		if err := rows.Scan(&g.ID, &g.GUID, &g.Name, &g.Note, &g.SourceType, &g.TagFilter); err != nil {
			return nil, err
		}
		if g.SourceType == "" {
			g.SourceType = "manual"
		}
		out = append(out, g)
		ids = append(ids, g.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Open rows keep their connection: the next query must not wait for
	// another one while they do
	rows.Close()

	users, groupGUIDs, err := pg.loadDeviceGroupAccess(ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].AllowedUsers, out[i].AllowedGroupGUIDs = users[out[i].ID], groupGUIDs[out[i].ID]
	}
	return out, nil
}

// loadDeviceGroupAccess returns the usernames and the user-group GUIDs
// allowed to see each of the device groups, by the group's id and ordered
// by name.
func (pg *PostgresDB) loadDeviceGroupAccess(deviceGroupIDs []int64) (users, groupGUIDs map[int64][]string, err error) {
	if len(deviceGroupIDs) == 0 {
		return nil, nil, nil
	}
	if ok, err := pg.hasTables("device_group_user_access"); err != nil {
		return nil, nil, err
	} else if ok {
		if users, err = pg.textsByID(`
			SELECT a.device_group_id, u.username FROM device_group_user_access a
			INNER JOIN users u ON u.id = a.user_id
			WHERE a.device_group_id = ANY($1)
			ORDER BY u.username ASC`, deviceGroupIDs); err != nil {
			return nil, nil, err
		}
	}
	if ok, err := pg.hasTables("device_group_user_group_access", "user_groups"); err != nil {
		return nil, nil, err
	} else if ok {
		if groupGUIDs, err = pg.textsByID(`
			SELECT a.device_group_id, ug.guid FROM device_group_user_group_access a
			INNER JOIN user_groups ug ON ug.id = a.user_group_id
			WHERE a.device_group_id = ANY($1)
			ORDER BY ug.name ASC`, deviceGroupIDs); err != nil {
			return nil, nil, err
		}
	}
	return users, groupGUIDs, nil
}

// textsByID runs a query for rows of an id and a text and returns the
// texts that are not empty by id, in the query's order.
func (pg *PostgresDB) textsByID(query string, args ...any) (map[int64][]string, error) {
	rows, err := pg.pool.Query(pg.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, err
		}
		if text != "" {
			out[id] = append(out[id], text)
		}
	}
	return out, rows.Err()
}

// ListDeviceGroupMemberPeerIDs returns peer IDs assigned to a device group.
func (pg *PostgresDB) ListDeviceGroupMemberPeerIDs(deviceGroupID int64) ([]string, error) {
	if ok, err := pg.hasTables("device_group_members"); err != nil || !ok {
		return nil, err
	}
	rows, err := pg.pool.Query(pg.ctx,
		`SELECT peer_id FROM device_group_members WHERE device_group_id = $1 ORDER BY peer_id ASC`,
		deviceGroupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		id = strings.TrimSpace(id)
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// ListDeviceGroupGUIDsForPeer returns device-group GUIDs that include the peer.
func (pg *PostgresDB) ListDeviceGroupGUIDsForPeer(peerID string) ([]string, error) {
	peerID = strings.TrimSpace(peerID)
	if peerID == "" {
		return nil, nil
	}
	if ok, err := pg.hasTables("device_group_members", "device_groups"); err != nil || !ok {
		return nil, err
	}
	rows, err := pg.pool.Query(pg.ctx, `
		SELECT g.guid FROM device_groups g
		INNER JOIN device_group_members m ON m.device_group_id = g.id
		WHERE m.peer_id = $1
		ORDER BY g.name ASC`, peerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var guids []string
	for rows.Next() {
		var guid string
		if err := rows.Scan(&guid); err != nil {
			return nil, err
		}
		guid = strings.TrimSpace(guid)
		if guid != "" {
			guids = append(guids, guid)
		}
	}
	return guids, rows.Err()
}

// ListUserGroupGUIDsForUser returns user-group GUIDs the user belongs to.
func (pg *PostgresDB) ListUserGroupGUIDsForUser(userID int64) ([]string, error) {
	if ok, err := pg.hasTables("user_group_members", "user_groups"); err != nil || !ok {
		return nil, err
	}
	rows, err := pg.pool.Query(pg.ctx, `
		SELECT ug.guid FROM user_groups ug
		INNER JOIN user_group_members ugm ON ug.id = ugm.user_group_id
		WHERE ugm.user_id = $1
		ORDER BY ug.name ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var guids []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return nil, err
		}
		if g != "" {
			guids = append(guids, g)
		}
	}
	return guids, rows.Err()
}

// ListFolders returns panel folder definitions.
func (pg *PostgresDB) ListFolders() ([]PanelFolder, error) {
	if ok, err := pg.hasTables("folders"); err != nil || !ok {
		return nil, err
	}
	rows, err := pg.pool.Query(pg.ctx,
		`SELECT id, name FROM folders ORDER BY sort_order ASC, name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PanelFolder
	for rows.Next() {
		var f PanelFolder
		if err := rows.Scan(&f.ID, &f.Name); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ListFolderAssignments returns device_id → folder_id.
func (pg *PostgresDB) ListFolderAssignments() (map[string]int64, error) {
	out := make(map[string]int64)
	if ok, err := pg.hasTables("device_folder_assignments"); err != nil || !ok {
		return out, err
	}
	rows, err := pg.pool.Query(pg.ctx, `SELECT device_id, folder_id FROM device_folder_assignments`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var deviceID string
		var folderID int64
		if err := rows.Scan(&deviceID, &folderID); err != nil {
			return nil, err
		}
		deviceID = strings.TrimSpace(deviceID)
		if deviceID != "" {
			out[deviceID] = folderID
		}
	}
	return out, rows.Err()
}

// ListPeerSysinfo returns peer_id → sysinfo from peer_sysinfo when present.
func (pg *PostgresDB) ListPeerSysinfo() (map[string]ConsolePeerSysinfo, error) {
	out := make(map[string]ConsolePeerSysinfo)
	if ok, err := pg.hasTables("peer_sysinfo"); err != nil || !ok {
		return out, err
	}
	rows, err := pg.pool.Query(pg.ctx,
		`SELECT peer_id, hostname, username, platform, version FROM peer_sysinfo`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var si ConsolePeerSysinfo
		if err := rows.Scan(&id, &si.Hostname, &si.Username, &si.Platform, &si.Version); err != nil {
			return nil, err
		}
		id = strings.TrimSpace(id)
		if id != "" {
			out[id] = si
		}
	}
	return out, rows.Err()
}

// FolderGroupAccess loads allowed_users / allowed_groups for folder_<id> mirror group.
func (pg *PostgresDB) FolderGroupAccess(folderID int64) ([]string, []string, error) {
	if ok, err := pg.hasTables("device_groups"); err != nil || !ok {
		return nil, nil, err
	}
	var id int64
	guid := fmt.Sprintf("folder_%d", folderID)
	err := pg.pool.QueryRow(pg.ctx, `SELECT id FROM device_groups WHERE guid = $1`, guid).Scan(&id)
	if err == pgx.ErrNoRows {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	users, groupGUIDs, err := pg.loadDeviceGroupAccess([]int64{id})
	return users[id], groupGUIDs[id], err
}

// ListUserPeerGrants returns peer IDs directly granted to a panel user.
func (pg *PostgresDB) ListUserPeerGrants(userID int64) ([]string, error) {
	if userID <= 0 {
		return nil, nil
	}
	if ok, err := pg.hasTables("user_peer_grants"); err != nil || !ok {
		return nil, err
	}
	rows, err := pg.pool.Query(pg.ctx, `
		SELECT peer_id FROM user_peer_grants WHERE user_id = $1 ORDER BY peer_id ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		id = strings.TrimSpace(id)
		if id != "" {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// DeviceScopeDefaultRestricted reads panel settings for default-deny device visibility.
func (pg *PostgresDB) DeviceScopeDefaultRestricted() bool {
	if ok, err := pg.hasTables("settings"); err != nil {
		return true // unknown: the strict one
	} else if ok {
		var value string
		err := pg.pool.QueryRow(pg.ctx, `SELECT value FROM settings WHERE key = 'device_scope_default' LIMIT 1`).Scan(&value)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return true // unknown: the strict one
		}
		if strings.TrimSpace(value) != "" {
			return strings.EqualFold(strings.TrimSpace(value), "restricted")
		}
	}
	return strings.EqualFold(strings.TrimSpace(os.Getenv("DEVICE_SCOPE_DEFAULT")), "restricted")
}
