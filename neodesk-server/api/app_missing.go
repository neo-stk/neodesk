package api

import (
	"log"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// appMissingConfigPrefix holds, per device, the time its NeoDesk app was
// found gone while the background service kept running (#1285). It is set
// only from an approved service's root channel and cleared the moment the
// service says the app is back or the app sends its own heartbeat.
const appMissingConfigPrefix = "app_missing_"

// appMissingMarks remembers which devices are marked app-deleted, so the
// clear on every heartbeat touches the database only for a device that
// actually carries a mark. Another server on the same database may hold a
// mark this one doesn't know; such a mark is cleared by the service's own
// "app is back" report, which always writes, not by a heartbeat here.
type appMissingMarks struct {
	mu     sync.Mutex
	marked map[string]bool
}

func (m *appMissingMarks) has(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.marked[id]
}

func (m *appMissingMarks) add(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.marked == nil {
		m.marked = map[string]bool{}
	}
	m.marked[id] = true
}

func (m *appMissingMarks) remove(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.marked, id)
}

func (m *appMissingMarks) load(ids []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.marked == nil {
		m.marked = map[string]bool{}
	}
	for _, id := range ids {
		m.marked[id] = true
	}
}

// loadAppMissing reads the marks left in the database into memory, so a
// restarted server knows which heartbeats have a mark to clear.
func (s *Server) loadAppMissing() {
	rows, err := s.db.ListConfigByPrefix(appMissingConfigPrefix)
	if err != nil {
		log.Printf("[app-missing] load: %v", err)
		return
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, strings.TrimPrefix(row.Key, appMissingConfigPrefix))
	}
	s.appMissingMarks.load(ids)
}

// clearAppMissingOnHeartbeat drops a device's mark when the app's own
// sealed heartbeat arrives. It writes only when this server holds the mark,
// so the clear on every heartbeat is free for the many devices that carry
// none. A mark another server set is not in this server's memory; it is
// cleared instead by the service's own "app is back" report
// (reportAppMissing), which looks in the database.
func (s *Server) clearAppMissingOnHeartbeat(deviceID string) {
	if !s.appMissingMarks.has(deviceID) {
		return
	}
	if err := s.db.DeleteConfig(appMissingConfigPrefix + deviceID); err != nil {
		log.Printf("[app-missing] clear %s: %v", deviceID, err)
		return
	}
	s.appMissingMarks.remove(deviceID)
}

// reportAppMissing records or clears the mark from an approved service's
// root-channel report. It reads the database first (one read per report),
// so it is right whichever server set the mark: a mark set on one server is
// cleared here on another, and a stale in-memory mark never makes a set
// skip a write it still owes. A mark keeps the first time it was seen.
func (s *Server) reportAppMissing(deviceID string, missing bool) {
	key := appMissingConfigPrefix + deviceID
	cur, err := s.db.GetConfig(key)
	if err != nil {
		log.Printf("[app-missing] read %s: %v", deviceID, err)
		return
	}
	if missing {
		if cur == "" {
			if err := s.db.SetConfig(key, httpx.ISOTime(time.Now())); err != nil {
				log.Printf("[app-missing] set %s: %v", deviceID, err)
				return
			}
		}
		s.appMissingMarks.add(deviceID)
		return
	}
	if cur != "" {
		if err := s.db.DeleteConfig(key); err != nil {
			log.Printf("[app-missing] clear %s: %v", deviceID, err)
			return
		}
	}
	s.appMissingMarks.remove(deviceID)
}

// appMissing reports whether a device's app is marked gone, and since when.
// It reads the database, so it is right whichever server set the mark.
func (s *Server) appMissing(deviceID string) (bool, string) {
	since, err := s.db.GetConfig(appMissingConfigPrefix + deviceID)
	if err != nil || since == "" {
		return false, ""
	}
	return true, since
}
