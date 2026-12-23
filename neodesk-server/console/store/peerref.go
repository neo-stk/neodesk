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
