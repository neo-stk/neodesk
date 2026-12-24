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

// setAppMissing records or clears the "app deleted" mark of a device. A
// mark keeps the first time it was seen, so the device page can say since
// when; clearing writes only when this server knows of a mark, so the clear
// on each heartbeat is free for the many devices that carry none.
func (s *Server) setAppMissing(deviceID string, missing bool) {
	if missing {
		if s.appMissingMarks.has(deviceID) {
			return
		}
		// Another server may have set it while this one ran: keep its time.
		if cur, err := s.db.GetConfig(appMissingConfigPrefix + deviceID); err == nil && cur != "" {
			s.appMissingMarks.add(deviceID)
			return
		}
		if err := s.db.SetConfig(appMissingConfigPrefix+deviceID, httpx.ISOTime(time.Now())); err != nil {
			log.Printf("[app-missing] set %s: %v", deviceID, err)
			return
		}
		s.appMissingMarks.add(deviceID)
		return
	}
	if !s.appMissingMarks.has(deviceID) {
		return
	}
	if err := s.db.DeleteConfig(appMissingConfigPrefix + deviceID); err != nil {
		log.Printf("[app-missing] clear %s: %v", deviceID, err)
		return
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
