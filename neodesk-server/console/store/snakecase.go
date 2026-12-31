package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/storedjson"
)

// The settings stored as JSON whose members NeoDesk 4.0.0 renamed from
// camelCase to snake_case. The migration renames them at every start and
// changes nothing where the names are new already; a restore runs it again
// on what it put back (package backup).
var snakeCaseSettings = []struct {
	key, step string
	names     []string
}{
	{"scheduled_backup_config", "name the scheduled backup's settings in snake_case", []string{
		"intervalHours", "retentionCount", "destinationType", "destinationPath", "timeOfDay", "changedAt",
	}},
	{"scheduled_backup_status", "name the scheduled backup's state in snake_case", []string{
		"lastAttemptAt", "lastSuccessAt", "lastFile", "lastSha256", "lastValidation", "lastError", "lastPruned", "sizeBytes",
	}},
	// after "name the units of the attestation result", which gives the
	// units their camelCase names first
	{"server_attestation_result", "name the attestation result in snake_case", []string{
		"maxConnections", "signalConnections", "relaySessions", "thresholdPercent", "testedAt", "completedAt",
		"durationMs", "metricsHost", "finalMetrics", "rampSteps", "probeLog", "errorPercent", "diskBaselineHigh",
		"wsResolved", "cpuPercent", "memPercent", "diskPercent", "cpuCount", "memTotalBytes", "goStats",
		"signalPort", "relayPort",
	}},
	{"server_attestation_badge_config", "name the attestation badge's settings in snake_case", []string{
		"badgeTitle", "tierLabels", "tierLabel",
	}},
}

var upperLetter = regexp.MustCompile(`[A-Z]`)

// snakeCase is a camelCase name in snake_case: lastSha256 is last_sha256.
func snakeCase(name string) string {
	return upperLetter.ReplaceAllStringFunc(name, func(c string) string { return "_" + strings.ToLower(c) })
}

// snakeCaseChanges is the storedjson change of each name to its snake_case
// form.
func snakeCaseChanges(names []string) map[string]storedjson.Change {
	out := make(map[string]storedjson.Change, len(names))
	for _, name := range names {
		out[name] = storedjson.Change{Name: snakeCase(name)}
	}
	return out
}

// snakeCaseNamesInSettings renames the members of snakeCaseSettings in the
// stored settings.
func snakeCaseNamesInSettings() []step {
	var steps []step
	for _, setting := range snakeCaseSettings {
		changes := snakeCaseChanges(setting.names)
		steps = append(steps, step{
			name: setting.step,
			run: func(ctx context.Context, tx *Tx, m *migration) error {
				var text sql.NullString
				err := tx.QueryRow(ctx, "SELECT value FROM settings WHERE key = ?", setting.key).Scan(&text)
				if errors.Is(err, sql.ErrNoRows) || err == nil && !text.Valid {
					return nil
				}
				if err != nil {
					return err
				}
				renamed, changed, err := storedjson.Rename(text.String, changes)
				if err != nil || !changed {
					return nil
				}
				if _, err := tx.Exec(ctx, "UPDATE settings SET value = ? WHERE key = ?", renamed, setting.key); err != nil {
					return err
				}
				m.note("Migration: named the members of the setting %s in snake_case", setting.key)
				return nil
			},
		})
	}
	return steps
}

// snakeCaseColumns are the JSON columns whose members NeoDesk 4.0.0
// renamed from camelCase to snake_case, in every row.
var snakeCaseColumns = []struct {
	table, id, column, step string
	names                   []string
}{
	{"user_preferences", "user_id", "accessibility", "name the accessibility settings in snake_case", []string{
		"reduceMotion", "moreContrast", "underlineLinks", "readableFont", "noSingleKeyShortcuts", "pauseLiveUpdates",
	}},
	// the wires' ports and the nodes' settings of a CDAP Studio flow
	{"studio_flows", "id", "flow_json", "name the CDAP Studio flows in snake_case", []string{
		"fromPort", "toPort", "authToken", "bodyTemplate", "bufferSize", "commandType", "dataType", "deviceId",
		"fieldMapping", "jmesPath", "payloadTemplate", "serialPort", "slaveId", "unitId", "valueField", "widgetId",
	}},
}

// snakeCaseNamesInColumns renames the members of snakeCaseColumns in every
// row that holds one of the old names.
func snakeCaseNamesInColumns() []step {
	var steps []step
	for _, col := range snakeCaseColumns {
		changes := snakeCaseChanges(col.names)
		steps = append(steps, step{
			name: col.step,
			rows: col.table,
			run: func(ctx context.Context, tx *Tx, m *migration) error {
				rows, err := tx.Query(ctx, "SELECT "+col.id+", "+col.column+" FROM "+col.table)
				if err != nil {
					return err
				}
				type row struct {
					id, text string
				}
				var found []row
				for rows.Next() {
					var r row
					var text sql.NullString
					if err := rows.Scan(&r.id, &text); err != nil {
						rows.Close()
						return err
					}
					if text.Valid {
						r.text = text.String
						found = append(found, r)
					}
				}
				rows.Close()
				if err := rows.Err(); err != nil {
					return err
				}
				n := 0
				for _, r := range found {
					renamed, changed, err := storedjson.Rename(r.text, changes)
					if err != nil || !changed {
						continue
					}
					if _, err := tx.Exec(ctx, "UPDATE "+col.table+" SET "+col.column+" = ? WHERE "+col.id+" = ?", renamed, r.id); err != nil {
						return err
					}
					n++
				}
				if n > 0 {
					m.note("Migration: named the members of %s.%s in snake_case in %d rows", col.table, col.column, n)
				}
				return nil
			},
		})
	}
	return steps
}
