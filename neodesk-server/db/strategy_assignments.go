package db

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
)

const (
	StrategyTargetPeer        = "peer"
	StrategyTargetUser        = "user"
	StrategyTargetDeviceGroup = "device_group"
)

// StrategyAssignmentSummary counts direct Pro-style strategy assignments.
type StrategyAssignmentSummary struct {
	PeerCount        int      `json:"peer_count"`
	UserCount        int      `json:"user_count"`
	DeviceGroupCount int      `json:"device_group_count"`
	Peers            []string `json:"peers,omitempty"`
	Users            []string `json:"users,omitempty"`
	Groups           []string `json:"groups,omitempty"`
}

// ProDeviceRef is the minimal device record for RustDesk Pro admin scripts.
type ProDeviceRef struct {
	ID   string `json:"id"`
	GUID string `json:"guid"`
}

func isUUIDLike(s string) bool {
	s = strings.TrimSpace(s)
	return len(s) == 36 && strings.Count(s, "-") == 4
}

// add counts a direct assignment to the target.
func (s *StrategyAssignmentSummary) add(targetType, key string) {
	switch targetType {
	case StrategyTargetPeer:
		s.PeerCount++
		s.Peers = append(s.Peers, key)
	case StrategyTargetUser:
		s.UserCount++
		s.Users = append(s.Users, key)
	case StrategyTargetDeviceGroup:
		s.DeviceGroupCount++
		s.Groups = append(s.Groups, key)
	}
}

// The statements below are written with $1, $2, ...; SQLite runs them
// through sqlitePlaceholders. exec runs one statement and row reads one
// row, on the engine and in the transaction or lock of the caller.

// ensurePeerGUID is the device's GUID, made when it has none: its uuid, or
// a new one when the uuid is no GUID or another device has it.
func ensurePeerGUID(id string, row func(query string, args ...any) scanner, exec func(query string, args ...any) error) (string, error) {
	var peerUUID, peerGUID string
	err := row(`SELECT COALESCE(uuid, ''), COALESCE(guid, '') FROM peers WHERE id = $1`, id).
		Scan(&peerUUID, &peerGUID)
	if IsNoRows(err) {
		return "", fmt.Errorf("peer not found")
	}
	if err != nil {
		return "", err
	}
	if peerGUID != "" {
		return peerGUID, nil
	}
	free := false
	if isUUIDLike(peerUUID) {
		var others int
		if err := row(`SELECT COUNT(*) FROM peers
			WHERE id <> $1 AND (LOWER(guid) = $2 OR LOWER(uuid) = $2)`, id, strings.ToLower(peerUUID)).Scan(&others); err != nil {
			return "", err
		}
		free = others == 0
	}
	if free {
		peerGUID = strings.ToLower(peerUUID)
	} else {
		peerGUID = uuid.NewString()
	}
	return peerGUID, exec(`UPDATE peers SET guid = $1 WHERE id = $2`, peerGUID, id)
}

// ensureUserGUID is the account's GUID, made when it has none.
func ensureUserGUID(userID int64, row func(query string, args ...any) scanner, exec func(query string, args ...any) error) (string, error) {
	var userGUID string
	if err := row(`SELECT COALESCE(guid, '') FROM users WHERE id = $1`, userID).Scan(&userGUID); err != nil {
		return "", err
	}
	if userGUID != "" {
		return userGUID, nil
	}
	userGUID = uuid.NewString()
	return userGUID, exec(`UPDATE users SET guid = $1 WHERE id = $2`, userGUID, userID)
}

// peerOfReferenceQuery finds the devices whose id, guid or uuid is the
// reference, the best match first: id, then guid, then uuid.
const peerOfReferenceQuery = `
	SELECT id, CASE WHEN id = $1 THEN 0 WHEN guid = $1 THEN 1 ELSE 2 END AS hit
	FROM peers
	WHERE id = $1 OR guid = $1 OR uuid = $1
	ORDER BY hit
	LIMIT 2`

// peerOfReference is the device of peerOfReferenceQuery's rows: the best
// match, or "" when there is none or only the uuid matches and two devices
// have it. The uuid is the computer's, and NeoDesk Desktop and the
// Companion on one computer are two devices with the same one
// (neo-stk/neodesk#616). The caller closes the rows.
func peerOfReference(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}) (string, error) {
	var ids []string
	var hits []int
	for rows.Next() {
		var id string
		var hit int
		if err := rows.Scan(&id, &hit); err != nil {
			return "", err
		}
		ids, hits = append(ids, id), append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(ids) == 0 || (hits[0] == 2 && len(ids) > 1) {
		return "", nil
	}
	return ids[0], nil
}
