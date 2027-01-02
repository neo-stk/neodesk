package api

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/serverkey"
)

// SetServerKeyCheck sets the check whose count of devices without the
// server's key GET /api/server-key-check reports; nil reports none.
func (s *Server) SetServerKeyCheck(c *serverkey.Check) {
	s.keyCheck = c
}

// serverKeyCheckAnswer is the server key check: whether punch-hole and
// relay requests must carry the server's key, and how many devices
// connected without it since counting_since (while it is off).
type serverKeyCheckAnswer struct {
	Enforced          bool       `json:"enforced"`
	DevicesWithoutKey int        `json:"devices_without_key"`
	CountingSince     httpx.Time `json:"counting_since"`
}

func (s *Server) serverKeyCheckAnswer() serverKeyCheckAnswer {
	count, since := s.keyCheck.Recent()
	answer := serverKeyCheckAnswer{Enforced: s.cfg.ServerKeyCheck(), DevicesWithoutKey: count}
	if !since.IsZero() {
		answer.CountingSince = httpx.TimeOf(since)
	}
	return answer
}

// handleGetServerKeyCheck answers GET /api/server-key-check.
func (s *Server) handleGetServerKeyCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.serverKeyCheckAnswer())
}

// handleSetServerKeyCheck answers PUT /api/server-key-check with
// {enforced}: it stores the check and applies it at once.
func (s *Server) handleSetServerKeyCheck(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enforced *bool `json:"enforced"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enforced == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enforced must be true or false"})
		return
	}
	value := "off"
	if *req.Enforced {
		value = "on"
	}
	if err := s.db.SetConfig(config.ServerKeyCheckKey, value); err != nil {
		log.Printf("[API] SetConfig %s=%s: %v", config.ServerKeyCheckKey, value, err)
		writeInternalError(w, err, "SetConfig")
		return
	}
	s.cfg.SetServerKeyCheck(*req.Enforced)
	if s.auditLog != nil {
		s.auditLog.Log("server_key_check_changed", s.eventActor(r), "server_key_check", map[string]string{
			"enforced": strconv.FormatBool(*req.Enforced),
		})
	}
	writeJSON(w, http.StatusOK, s.serverKeyCheckAnswer())
}
