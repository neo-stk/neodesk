package wazuh

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/anylist"
)

// LevelBands counts imported alerts by the band of their Wazuh level:
// low 0 to 6, medium 7 to 11, high 12 to 14, critical 15 and up. A row
// counts each alert it holds (alert_count): nine failed logins in one
// row are nine alerts.
type LevelBands struct {
	Low      int64 `json:"low_count"`
	Medium   int64 `json:"medium_count"`
	High     int64 `json:"high_count"`
	Critical int64 `json:"critical_count"`
}

func (b *LevelBands) add(band int, n int64) {
	switch band {
	case 3:
		b.Critical += n
	case 2:
		b.High += n
	case 1:
		b.Medium += n
	default:
		b.Low += n
	}
}

// bandSQL is a row's band as LevelBands.add takes it.
const bandSQL = `CASE WHEN a.level >= 15 THEN 3 WHEN a.level >= 12 THEN 2 WHEN a.level >= 7 THEN 1 ELSE 0 END`

// AlertLevels counts the alerts of the rows whose last alert is in the
// last 24 hours and in the last 7 days, the same rows a list with from=
// that time shows.
type AlertLevels struct {
	LastDay  LevelBands `json:"last_day"`
	LastWeek LevelBands `json:"last_week"`
}

// DeviceAlerts is what a linked agent's entry in the device's answer says
// about the imported alerts of the device from its connection: whether
// the connection imports alerts, the counts by level band and how many
// rows are stored in all. It is null when the import is off and nothing
// is stored.
type DeviceAlerts struct {
	Importing bool `json:"importing"`
	AlertLevels
	Total int64 `json:"total_count"`
}

// alertLevelsWhere counts the alerts of the visible rows of linked
// devices by band, in the database; cond narrows them further (with
// args).
func (s *Service) alertLevelsWhere(ctx context.Context, out *AlertLevels, cond string, args ...any) error {
	now := s.o.Now()
	day := now.Add(-24 * time.Hour).UnixMilli()
	week := now.Add(-7 * 24 * time.Hour).UnixMilli()
	where := []string{visibleAlerts, `a.device_id <> ''`, `a.last_ms >= ?`}
	if !orgDevicesExist(ctx, s.o.DB) {
		where[0] = `1 = 1`
	}
	if cond != "" {
		where = append(where, cond)
	}
	rows, err := s.o.DB.Query(ctx, `SELECT `+bandSQL+` AS band, CASE WHEN a.last_ms >= ? THEN 1 ELSE 0 END AS recent, SUM(a.alert_count)
		FROM wazuh_alerts a JOIN wazuh_connections c ON c.id = a.connection_id
		WHERE `+strings.Join(where, " AND ")+` GROUP BY band, recent`, append([]any{day, week}, args...)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var band, recent int
		var n int64
		if err := rows.Scan(&band, &recent, &n); err != nil {
			return err
		}
		out.LastWeek.add(band, n)
		if recent == 1 {
			out.LastDay.add(band, n)
		}
	}
	return rows.Err()
}

// deviceAlerts is the summary of a device's alerts from one connection.
func (s *Service) deviceAlerts(ctx context.Context, c *Connection, deviceID string) (*DeviceAlerts, error) {
	out := &DeviceAlerts{Importing: alertImportOn(c)}
	cond := visibleAlerts
	if !orgDevicesExist(ctx, s.o.DB) {
		cond = `1 = 1`
	}
	// device_id <> '' is the condition of the index on a device's alerts:
	// without it the count reads every row of the connection
	if err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_alerts a JOIN wazuh_connections c ON c.id = a.connection_id
		WHERE a.connection_id = ? AND a.device_id = ? AND a.device_id <> '' AND `+cond, c.ID, deviceID).Scan(&out.Total); err != nil {
		return nil, err
	}
	if !out.Importing && out.Total == 0 {
		return nil, nil
	}
	if out.Total > 0 {
		if err := s.alertLevelsWhere(ctx, &out.AlertLevels, `a.connection_id = ? AND a.device_id = ?`, c.ID, deviceID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// levelChunk is how many device ids one count names.
const levelChunk = 500

// levelsCacheFor is how long a scope's counts are answered from memory:
// an open dashboard asks every minute, and counting every row of the last
// 7 days takes seconds on a large server.
const levelsCacheFor = time.Minute

// levelsCacheMax bounds the scopes kept; past it the cache starts empty.
const levelsCacheMax = 256

// levelsCache holds the counts of recent scopes.
type levelsCache struct {
	mu   sync.Mutex
	byID map[string]cachedLevels
}

type cachedLevels struct {
	at     time.Time
	levels AlertLevels
}

// scopeKey names a scope: every device, or the hash of the devices named.
func scopeKey(devices []string, limited bool) string {
	if !limited {
		return "all"
	}
	sorted := slices.Clone(devices)
	slices.Sort(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\x00")))
	return hex.EncodeToString(sum[:])
}

// AlertLevels counts the imported alerts of the linked devices over every
// connection, by level band, in the database: of every device when
// limited is false, else of the devices named. A scope's counts are kept
// for a minute.
//
// connections, when not nil, are the only connections whose alerts count:
// the ones the account reads (none counts nothing).
func (s *Service) AlertLevels(ctx context.Context, devices []string, limited bool, connections []string) (*AlertLevels, error) {
	key, now := scopeKey(devices, limited), s.o.Now()
	if connections != nil {
		key += "|" + scopeKey(connections, true)
	}
	c := &s.levels
	c.mu.Lock()
	if hit, ok := c.byID[key]; ok && now.Sub(hit.at) < levelsCacheFor && !now.Before(hit.at) {
		c.mu.Unlock()
		out := hit.levels
		return &out, nil
	}
	c.mu.Unlock()
	out, err := s.countAlertLevels(ctx, devices, limited, connections)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.byID == nil || len(c.byID) >= levelsCacheMax {
		c.byID = map[string]cachedLevels{}
	}
	c.byID[key] = cachedLevels{at: now, levels: *out}
	c.mu.Unlock()
	return out, nil
}

func (s *Service) countAlertLevels(ctx context.Context, devices []string, limited bool, connections []string) (*AlertLevels, error) {
	out := &AlertLevels{}
	connCond, connArgs := "1 = 1", []any(nil)
	if connections != nil {
		if len(connections) == 0 {
			return out, nil
		}
		connCond = `a.connection_id IN (?` + strings.Repeat(", ?", len(connections)-1) + `)`
		for _, id := range connections {
			connArgs = append(connArgs, id)
		}
	}
	if !limited {
		return out, s.alertLevelsWhere(ctx, out, connCond, connArgs...)
	}
	for start := 0; start < len(devices); start += levelChunk {
		part := devices[start:min(start+levelChunk, len(devices))]
		args := anylist.Of(part)
		if err := s.alertLevelsWhere(ctx, out, connCond+` AND a.device_id IN (?`+strings.Repeat(", ?", len(part)-1)+`)`, append(append([]any(nil), connArgs...), args...)...); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// AlertImportAvailable reports whether a connection imports alerts by
// the rule the reader and a device's answer use (alertImportOn): enabled,
// its import on, an indexer login, and on an organization's connection
// the agents sync and an agent group, with the organization still there.
func (s *Service) AlertImportAvailable(ctx context.Context) (bool, error) {
	conns, err := listConnections(ctx, s.o.DB)
	if err != nil {
		return false, err
	}
	for _, c := range conns {
		if alertImportOn(c) && !s.orgMissing(ctx, c) {
			return true, nil
		}
	}
	return false, nil
}
