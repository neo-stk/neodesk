package signal

import (
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// Refusals of unauthenticated requests are audited once per address, action
// and reason in a window; the ones in between are counted and the next
// recorded event carries their number. A budget per window bounds what
// packets with forged source addresses can write into the audit ring the
// API reads.
const (
	refusalAuditWindow     = time.Minute
	refusalAuditBudget     = 100
	maxTrackedRefusalHosts = 10000
)

type refusalWindow struct {
	start      time.Time
	suppressed int
}

// refusalCounter decides which refusals are written to the audit log.
type refusalCounter struct {
	mu           sync.Mutex
	window       time.Duration
	maxPerWindow int
	windowStart  time.Time
	recorded     int
	byKey        map[string]*refusalWindow
}

func newRefusalCounter(window time.Duration, maxPerWindow int) *refusalCounter {
	return &refusalCounter{window: window, maxPerWindow: maxPerWindow, byKey: make(map[string]*refusalWindow)}
}

// note counts a refusal under key and reports whether to record it, with
// the number of refusals under key left out since its last recorded one.
func (c *refusalCounter) note(key string, now time.Time) (record bool, suppressed int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.windowStart) >= c.window {
		c.windowStart, c.recorded = now, 0
	}
	e := c.byKey[key]
	if e != nil && now.Sub(e.start) < c.window {
		e.suppressed++
		return false, 0
	}
	if c.recorded >= c.maxPerWindow {
		if e != nil {
			e.suppressed++
		}
		return false, 0
	}
	c.recorded++
	if e == nil {
		if len(c.byKey) >= maxTrackedRefusalHosts {
			c.prune(now)
		}
		if len(c.byKey) < maxTrackedRefusalHosts {
			c.byKey[key] = &refusalWindow{start: now}
		}
		return true, 0
	}
	suppressed = e.suppressed
	e.start, e.suppressed = now, 0
	return true, suppressed
}

// prune drops keys whose window has passed.
func (c *refusalCounter) prune(now time.Time) {
	for key, e := range c.byKey {
		if now.Sub(e.start) >= c.window {
			delete(c.byKey, key)
		}
	}
}

// noteRefusal counts a refusal of action from host for details["reason"].
func (s *Server) noteRefusal(action audit.Action, host string, details map[string]string) (record bool, suppressed int) {
	return s.refusals.note(string(action)+"|"+host+"|"+details["reason"], time.Now())
}

// auditRefusal writes a refusal of an unauthenticated request to the audit
// log, once per address, action and reason in a window.
func (s *Server) auditRefusal(action audit.Action, host, target string, details map[string]string) {
	if s.auditLog == nil {
		return
	}
	record, suppressed := s.noteRefusal(action, host, details)
	if !record {
		return
	}
	s.auditLog.Log(action, host, target, withSuppressed(details, suppressed))
}

// publishRefusal tells the bus the signal server refused a controller's
// session request to targetID; the caller counted it (noteRefusal), so it
// comes once per address and reason in a window.
func (s *Server) publishRefusal(host, initiatorID, targetID, reason, feature string, suppressed int) {
	if s.eventBus == nil {
		return
	}
	if strings.EqualFold(initiatorID, panelWebRemoteInitiatorID) {
		initiatorID = "" // the server's name for the console's web client stays inside
	}
	s.eventBus.Publish(events.Event{Type: events.EventSessionRefused, Data: map[string]string{
		"target_id": targetID, "initiator_id": initiatorID, "ip": host, "reason": reason, "feature": feature,
		"suppressed": strconv.Itoa(suppressed),
	}})
}

// routeRefusalReasons name the refusals of admitRoute in session.refused.
var routeRefusalReasons = map[string]string{
	refuseBillingSuspended:    "billing_suspended",
	refuseBillingBlocked:      "billing_blocked",
	refuseRelayTicketRejected: "relay_ticket_rejected",
	refuseRelayUnavailable:    "relay_unavailable",
}

// noteRouteRefusal counts a relay the server didn't grant a controller
// and tells the bus, once per address and reason in a window.
func (s *Server) noteRouteRefusal(addr *net.UDPAddr, initiatorID, targetID, refusal string) {
	if s.eventBus == nil || s.refusals == nil {
		return
	}
	reason := routeRefusalReasons[refusal]
	if reason == "" {
		reason = "relay_refused"
	}
	host := s.operatorIP(addr)
	record, suppressed := s.refusals.note("session_refused|"+host+"|"+reason, time.Now())
	if record {
		s.publishRefusal(host, initiatorID, targetID, reason, "", suppressed)
	}
}

// securityEvent tells the bus about something the signal server refused
// that a SIEM should see: an address on the blocklist, a banned device,
// a key that doesn't match, a rate limit. The integrations cap them per
// address; nothing is counted here.
func (s *Server) securityEvent(kind, host, deviceID, reason string) {
	if s.eventBus == nil {
		return
	}
	s.eventBus.Publish(events.Event{Type: events.EventSecurity, Data: map[string]string{
		"kind": kind, "ip": host, "device_id": deviceID, "reason": reason,
	}})
}

// refuseBannedPeer refuses a banned device's heartbeat or registration,
// on whichever transport (what says which): the log line, the security
// event and the end of what the device still holds. Every transport's
// check of a ban ends here.
func (s *Server) refuseBannedPeer(what, id, host string) {
	log.Printf("[signal] Rejected banned peer %s: %s from %s", what, id, host)
	s.securityEvent(events.SecurityBannedDevice, host, id, "banned")
	s.revokeBannedPeerAccess(id, nil)
}

func withSuppressed(details map[string]string, suppressed int) map[string]string {
	if suppressed > 0 {
		details["suppressed_since_last"] = strconv.Itoa(suppressed)
	}
	return details
}

// A device that waits for approval, or that the enrollment mode refuses,
// tries again with every heartbeat. Its log lines are written once per
// device in a window; the next line says how many were left out.
const (
	enrollmentLogWindow = 10 * time.Minute
	enrollmentLogBudget = 200
)

// enrollmentLogf writes a log line about the enrollment of device id,
// at most one per device in enrollmentLogWindow.
func (s *Server) enrollmentLogf(id, format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	record, suppressed := s.enrollmentLines.note(id, time.Now())
	if !record {
		return
	}
	if suppressed > 0 {
		log.Printf("[signal] %s (%d more lines about %s left out since the last)", line, suppressed, id)
		return
	}
	log.Printf("[signal] %s", line)
}
