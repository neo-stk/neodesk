package store

import (
	"context"
	"strings"
)

// PeerOfReference returns the id of the device among the signal server's
// whose id, guid or uuid is key: a device with that id first, then one with
// that guid, then the one device with that uuid. "" when there is none, or
// when only the uuid matches and more than one device has it: the uuid is
// the computer's, and NeoDesk Desktop and the Companion on one computer are
// two devices with the same one (neo-stk/neodesk#616).
func PeerOfReference(ctx context.Context, db *DB, key string) (string, error) {
	rows, err := db.Query(ctx, `
		SELECT id, CASE WHEN id = ? THEN 0 WHEN guid = ? THEN 1 ELSE 2 END AS hit
		FROM peers
		WHERE id = ? OR guid = ? OR uuid = ?
		ORDER BY hit
		LIMIT 2`, key, key, key, key, key)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	type match struct {
		id  string
		hit int
	}
	var found []match
	for rows.Next() {
		var m match
		if err := rows.Scan(&m.id, &m.hit); err != nil {
			return "", err
		}
		found = append(found, m)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	switch {
	case len(found) == 0:
		return "", nil
	case found[0].hit < 2 || len(found) == 1:
		return found[0].id, nil
	default:
		return "", nil
	}
}

// GUIDFreeFor reports whether the device id may take guid, its uuid in
// lower case, as the key of its assignments: no other device has that guid
// or that uuid. Another app on the same computer has the same uuid
// (neo-stk/neodesk#616), and the two must not share assignments.
func GUIDFreeFor(ctx context.Context, db *DB, id, guid string) (bool, error) {
	var others int
	err := db.QueryRow(ctx, `
		SELECT COUNT(*) FROM peers
		WHERE id <> ? AND (LOWER(guid) = ? OR LOWER(uuid) = ?)`,
		id, strings.ToLower(guid), strings.ToLower(guid)).Scan(&others)
	return others == 0, err
}

// UserOfReference returns the id and the guid ("" when it has none) of the
// account whose guid, user name or id is ref, the best match first: guid,
// then user name, then id. No such account is sql.ErrNoRows.
func UserOfReference(ctx context.Context, q Querier, ref string) (id int64, guid string, err error) {
	err = q.QueryRow(ctx, `SELECT id, COALESCE(guid, '') AS guid FROM users
		WHERE guid = ? OR username = ? OR CAST(id AS TEXT) = ?
		ORDER BY CASE WHEN guid = ? THEN 0 WHEN username = ? THEN 1 ELSE 2 END
		LIMIT 1`, ref, ref, ref, ref, ref).Scan(&id, &guid)
	return id, guid, err
}

// DeviceGroupOfReference returns the guid of the device group whose guid or
// name is ref, the guid first. No such group is sql.ErrNoRows.
func DeviceGroupOfReference(ctx context.Context, q Querier, ref string) (guid string, err error) {
	err = q.QueryRow(ctx, `SELECT guid FROM device_groups WHERE guid = ? OR name = ?
		ORDER BY CASE WHEN guid = ? THEN 0 ELSE 1 END, id LIMIT 1`, ref, ref, ref).Scan(&guid)
	return guid, err
}
