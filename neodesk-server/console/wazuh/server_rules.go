package wazuh

import (
	"context"
	"encoding/json"
	"sync/atomic"
)

// Responses on the server itself (PLAN D4): an alert of NeoDesk's
// correlation rules about this installation's own events never raises a
// NeoDesk alert (W67), but two of them may act on the server: many
// failed sign-ins from one address (117900) ban the address, and many
// devices deleted or banned by one API token (117902) propose to revoke
// the token. Only a live alert counts, once, when it is first stored.

// ServerRules are the correlation rules a rule on the server acts on.
var ServerRules = map[string]bool{"117900": true, "117902": true}

// ServerAlert is such an alert as it was stored.
type ServerAlert struct {
	ConnectionID string
	RowID        int64
	RuleID       string
	Description  string
	Data         json.RawMessage
	// AgentID and Location say how the event reached the manager
	AgentID  string
	Location string
}

// Actor reads the alert's actor from its data (neodesk.actor).
func (a ServerAlert) Actor() (kind, id, name, ip string) {
	var d struct {
		NeoDesk struct {
			Actor struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
				Name string `json:"name"`
				IP   string `json:"ip"`
			} `json:"actor"`
		} `json:"neodesk"`
	}
	_ = json.Unmarshal(a.Data, &d)
	return d.NeoDesk.Actor.Kind, d.NeoDesk.Actor.ID, d.NeoDesk.Actor.Name, d.NeoDesk.Actor.IP
}

type serverHook struct {
	fn atomic.Pointer[func(context.Context, ServerAlert)]
}

// SetServerResponder names who acts on these alerts (the console); nil
// for nobody.
func (s *Service) SetServerResponder(fn func(context.Context, ServerAlert)) {
	if fn == nil {
		s.server.fn.Store(nil)
		return
	}
	s.server.fn.Store(&fn)
}

func (s *Service) serverAlert(ctx context.Context, a ServerAlert) {
	if fn := s.server.fn.Load(); fn != nil {
		(*fn)(context.WithoutCancel(ctx), a)
	}
}

// OwnTransport says whether a server alert came through this
// installation's own transport: the connection delivers NeoDesk's events
// in file mode, and the alert's agent and location are those of the
// heartbeat the connection's last delivery check found. Only a file read
// by NeoDesk's own agent says where a line came from (W95): anyone with a
// shell on a monitored device can write a NeoDesk event to a log its
// agent reads, which has another agent or location; through the
// manager's API every event is agent 000 at API-Webhook, whoever sent it;
// a syslog sender's address can be forged. The connection is one of the
// server, which gets the events of the whole installation. why says, for a
// false, whether the connection is an organization's ("organization"), its
// events aren't in file mode ("mode"), it can't tell yet (no heartbeat
// found: "unknown"), or the alert came another way ("elsewhere").
func (s *Service) OwnTransport(ctx context.Context, a ServerAlert) (ok bool, why string) {
	c, err := loadConnection(ctx, s.o.DB, a.ConnectionID)
	if err != nil {
		return false, "unknown"
	}
	if c.Scope != ScopeServer {
		return false, "organization"
	}
	st, err := s.eventSettings(ctx, a.ConnectionID)
	if err != nil {
		return false, "unknown"
	}
	if !st.Enabled || st.Mode != ModeFile {
		return false, "mode"
	}
	last, err := loadLoopback(ctx, s.o.DB, a.ConnectionID)
	if err != nil || last == nil || last.State != "found" || last.AgentID == "" || last.Location == "" {
		return false, "unknown"
	}
	if a.AgentID != last.AgentID || a.Location != last.Location {
		return false, "elsewhere"
	}
	return true, ""
}

// BanTransport says whether any connection of the server delivers NeoDesk's events in
// file mode, the only one the ban acts on: the console says so at the
// ban's switch.
func (s *Service) BanTransport(ctx context.Context) bool {
	conns, err := s.Connections(ctx)
	if err != nil {
		return false
	}
	for _, c := range conns {
		if c.Scope != ScopeServer {
			continue
		}
		if st, err := s.eventSettings(ctx, c.ID); err == nil && st.Enabled && st.Mode == ModeFile {
			return true
		}
	}
	return false
}
