package api

import (
	"log"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// appMissingConfigPrefix holds, per device, the time its NeoDesk app was
// found gone while the background service kept running (#1285). It is set
// only from an approved service's root channel and cleared the moment the
// service says the app is back or the app sends its own heartbeat.
const appMissingConfigPrefix = "app_missing_"

// setAppMissing records or clears the "app deleted" mark of a device. When
// missing is true it keeps the first time it was seen, so the device page
// can say since when; when false it removes the mark.
func (s *Server) setAppMissing(deviceID string, missing bool) {
	if !missing {
		if err := s.db.DeleteConfig(appMissingConfigPrefix + deviceID); err != nil {
			log.Printf("[app-missing] clear %s: %v", deviceID, err)
		}
		return
	}
	// Keep the first time: a later report doesn't push it forward.
	if cur, err := s.db.GetConfig(appMissingConfigPrefix + deviceID); err == nil && cur != "" {
		return
	}
	if err := s.db.SetConfig(appMissingConfigPrefix+deviceID, httpx.ISOTime(time.Now())); err != nil {
		log.Printf("[app-missing] set %s: %v", deviceID, err)
	}
}

// appMissing reports whether a device's app is marked gone, and since when.
func (s *Server) appMissing(deviceID string) (bool, string) {
	since, err := s.db.GetConfig(appMissingConfigPrefix + deviceID)
	if err != nil || since == "" {
		return false, ""
	}
	return true, since
}
