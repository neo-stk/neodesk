package alerts

import (
	"context"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The settings of the fence of automatic isolation, in the console's
// settings table. Without a row automatic isolation is off.
const (
	FenceAutoIsolateKey   = "response_auto_isolate"
	FencePerHourKey       = "response_auto_isolate_per_hour"
	FencePerOrgHourKey    = "response_auto_isolate_per_org_hour"
	FencePerSourceHourKey = "response_auto_isolate_per_source_hour"
	// The caps of the other automatic actions (end sessions, block, lock,
	// message)
	FenceActionsPerHourKey       = "response_auto_actions_per_hour"
	FenceActionsPerOrgHourKey    = "response_auto_actions_per_org_hour"
	FenceActionsPerSourceHourKey = "response_auto_actions_per_source_hour"
	// The rule on the server itself: ban an address after many failed
	// sign-ins (Wazuh correlation rule 117900), off until switched on
	BanFailedSigninsKey = "response_ban_failed_signins"
	BanMinutesKey       = "response_ban_minutes"
)

// ResponseFence is the fence as stored: the switch and the caps (0 for
// the API server's defaults).
type ResponseFence struct {
	AutoIsolate          bool
	PerHour              int
	PerOrgHour           int
	PerSourceHour        int
	ActionsPerHour       int
	ActionsPerOrgHour    int
	ActionsPerSourceHour int
	// BanFailedSignins bans the address of many failed sign-ins for
	// BanMinutes (0 for 60)
	BanFailedSignins bool
	BanMinutes       int
}

// ReadResponseFence reads the fence. With an error it is the zero fence,
// which is off: who acts on it does nothing then, and who changes or shows
// it reports the error.
func ReadResponseFence(ctx context.Context, db *store.DB) (ResponseFence, error) {
	var f ResponseFence
	rows, err := db.Query(ctx, `SELECT key, value FROM settings WHERE key IN (?, ?, ?, ?, ?, ?, ?, ?, ?)`, FenceAutoIsolateKey, FencePerHourKey,
		FencePerOrgHourKey, FencePerSourceHourKey, FenceActionsPerHourKey, FenceActionsPerOrgHourKey, FenceActionsPerSourceHourKey, BanFailedSigninsKey, BanMinutesKey)
	if err != nil {
		return ResponseFence{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return ResponseFence{}, err
		}
		switch key {
		case FenceAutoIsolateKey:
			f.AutoIsolate = value == "true"
		case FencePerHourKey:
			f.PerHour, _ = strconv.Atoi(value)
		case FencePerOrgHourKey:
			f.PerOrgHour, _ = strconv.Atoi(value)
		case FencePerSourceHourKey:
			f.PerSourceHour, _ = strconv.Atoi(value)
		case FenceActionsPerHourKey:
			f.ActionsPerHour, _ = strconv.Atoi(value)
		case FenceActionsPerOrgHourKey:
			f.ActionsPerOrgHour, _ = strconv.Atoi(value)
		case FenceActionsPerSourceHourKey:
			f.ActionsPerSourceHour, _ = strconv.Atoi(value)
		case BanFailedSigninsKey:
			f.BanFailedSignins = value == "true"
		case BanMinutesKey:
			f.BanMinutes, _ = strconv.Atoi(value)
		}
	}
	if err := rows.Err(); err != nil {
		return ResponseFence{}, err
	}
	return f, nil
}

// values are the fence's rows in the settings table.
func (f ResponseFence) values() map[string]string {
	return map[string]string{
		FenceAutoIsolateKey:          strconv.FormatBool(f.AutoIsolate),
		FencePerHourKey:              strconv.Itoa(f.PerHour),
		FencePerOrgHourKey:           strconv.Itoa(f.PerOrgHour),
		FencePerSourceHourKey:        strconv.Itoa(f.PerSourceHour),
		FenceActionsPerHourKey:       strconv.Itoa(f.ActionsPerHour),
		FenceActionsPerOrgHourKey:    strconv.Itoa(f.ActionsPerOrgHour),
		FenceActionsPerSourceHourKey: strconv.Itoa(f.ActionsPerSourceHour),
		BanFailedSigninsKey:          strconv.FormatBool(f.BanFailedSignins),
		BanMinutesKey:                strconv.Itoa(f.BanMinutes),
	}
}

// ChangeResponseFence stores what to changes of the fence from, and leaves
// the other settings as they are.
func ChangeResponseFence(ctx context.Context, db *store.DB, from, to ResponseFence) error {
	stored := from.values()
	return db.InTx(ctx, func(tx *store.Tx) error {
		for key, value := range to.values() {
			if value == stored[key] {
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
				key, value); err != nil {
				return err
			}
		}
		return nil
	})
}
