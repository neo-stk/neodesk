package api

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"
)

// storedSettings are the settings of server_config under one prefix, with
// the values that are there.
type storedSettings map[string]string

// readSettings reads the settings under prefix in one read. A read that
// fails is an error and never settings nobody made: their defaults allow
// more than what was stored may.
func (s *Server) readSettings(prefix string) (storedSettings, error) {
	rows, err := s.db.ListConfigByPrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("read the %s settings: %w", prefix, err)
	}
	stored := make(storedSettings, len(rows))
	for _, row := range rows {
		stored[row.Key] = row.Value
	}
	return stored, nil
}

// writeSettingsUnread answers a request that needs settings which can't be
// read now.
func writeSettingsUnread(w http.ResponseWriter, err error) {
	log.Printf("[api] %v", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "The stored settings could not be read, so nothing was changed. Try again in a moment."})
}

// text sets into to the value of key; an empty one or none leaves it.
func (st storedSettings) text(key string, into *string) {
	if v := st[key]; v != "" {
		*into = v
	}
}

// flag sets into to the value of key; an empty one or none leaves it.
func (st storedSettings) flag(key string, into *bool) {
	if v := st[key]; v != "" {
		*into = v == "true"
	}
}

// number sets into to the value of key; an empty one or none leaves it.
func (st storedSettings) number(key string, into *int) {
	if v := st[key]; v != "" {
		*into, _ = strconv.Atoi(v)
	}
}

// settingsRetry is how long after a failed read the settings of a sign-in
// provider are read again.
var settingsRetry = 5 * time.Second

// loadProvider runs load, and again until it works: a short database error
// at the start or at a change on another instance does not leave a provider
// off, or with old settings, until the next restart.
func (s *Server) loadProvider(name string, load func() error) {
	if err := load(); err != nil {
		log.Printf("[%s] The settings could not be read, trying again: %v", name, err)
		time.AfterFunc(settingsRetry, func() {
			if s.stopping.Load() {
				return
			}
			s.loadProvider(name, load)
		})
	}
}
