package console

import (
	"context"
	"net"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// The response actions of "Wazuh alert" rules go to the API server's
// automatic responses, which the main package connects once both run
// (SetRuleResponder). Until then, and without an API server, a rule's
// actions are not taken.

type ruleResponderHook struct {
	fn atomic.Pointer[func(context.Context, alerts.RuleResponse)]
}

func (h *ruleResponderHook) respond(ctx context.Context, r alerts.RuleResponse) {
	if fn := h.fn.Load(); fn != nil {
		(*fn)(ctx, r)
	}
}

// SetRuleResponder names who takes the rules' response actions; nil for
// nobody.
func (s *Server) SetRuleResponder(fn func(context.Context, alerts.RuleResponse)) {
	if fn == nil {
		s.ruleResponder.fn.Store(nil)
		return
	}
	s.ruleResponder.fn.Store(&fn)
}

// ResponseFence is the fence in force now.
func (s *Server) ResponseFence() alerts.ResponseFence {
	return s.readFence(context.Background())
}

// readFence reads the fence for an automatic action. One that can't be read
// is off, and the log says so.
func (s *Server) readFence(ctx context.Context) alerts.ResponseFence {
	f, err := alerts.ReadResponseFence(ctx, s.deps.Store)
	if err != nil {
		logging.Logf("console", "WARN: the fence of automatic responses can't be read, none is taken now: %v", err)
	}
	return f
}

// ResponseCapHit raises the alert of a cap of automatic actions that was
// hit (group isolation or actions): an alert.raised about the device,
// which no workflow trigger takes (its kind is response_cap), and an
// audit entry is written by the API server with the refusal.
func (s *Server) ResponseCapHit(sourceName, source, deviceID, scope, group string, limit int) {
	in := s.deps.Integrations
	if in == nil {
		return
	}
	n := strconv.Itoa(limit)
	subject := "Automatic isolation stopped"
	message := sourceName + " reached its cap of " + n + " automatic isolations an hour; NeoDesk isolates no more devices for it within the hour."
	switch scope {
	case "installation":
		message = "The installation reached its cap of " + n + " automatic isolations an hour; NeoDesk isolates no more devices by rule or workflow within the hour."
	case "organization":
		message = "The device's organization reached its cap of " + n + " automatic isolations an hour; NeoDesk isolates no more of its devices by rule or workflow within the hour."
	}
	if group == "actions" {
		subject = "Automatic actions stopped"
		message = sourceName + " reached its cap of " + n + " automatic actions an hour (end sessions, block, lock, message); NeoDesk takes no more of them for it within the hour."
		switch scope {
		case "installation":
			message = "The installation reached its cap of " + n + " automatic actions an hour (end sessions, block, lock, message); NeoDesk takes no more of them by rule or workflow within the hour."
		case "organization":
			message = "The device's organization reached its cap of " + n + " automatic actions an hour (end sessions, block, lock, message); NeoDesk takes no more of them on its devices by rule or workflow within the hour."
		}
	}
	ev := integrations.Event{Type: integrations.AlertRaised, Subject: subject, Link: integrations.AlertsLink(),
		Data: map[string]any{"severity": "critical", "message": message, "metric": "response_cap", "source": source,
			"source_name": sourceName, "scope": scope, "limit": limit, "group": group}}
	if deviceID != "" {
		ev.Device = &integrations.Device{ID: deviceID}
	}
	in.Emit(context.Background(), ev)
}

// AddressBanRequest is a ban the rule on the server itself asks the API
// server for; AddressBanResult what became of it.
type AddressBanRequest struct {
	IP         string
	Minutes    int
	Source     string
	SourceName string
	Alert      string
	// Protected are addresses or ranges never banned, with their reason
	Protected map[string]string
}

type AddressBanResult struct {
	Outcome string
	Reason  string
}

type addressBannerHook struct {
	fn atomic.Pointer[func(AddressBanRequest) AddressBanResult]
}

// SetAddressBanner names who bans addresses (the API server's
// blocklist); nil for nobody, which bans nothing.
func (s *Server) SetAddressBanner(fn func(AddressBanRequest) AddressBanResult) {
	if fn == nil {
		s.banner.fn.Store(nil)
		return
	}
	s.banner.fn.Store(&fn)
}

// ServerAlert acts on a correlation alert about this installation's own
// events (wazuh.ServerRules) that came through its own transport (the
// agent and location of the heartbeat its connection's delivery check
// found): many failed sign-ins from one address ban it while the rule is
// switched on (BanByRule says which addresses it never bans and when it
// only proposes); many devices deleted or banned by one API token propose
// to revoke the token, which a person confirms by revoking it, never
// NeoDesk by itself. An alert that came another way, or one whose
// connection can't tell, acts on nothing; it stays an alert.
func (s *Server) ServerAlert(ctx context.Context, a wazuh.ServerAlert) {
	kind, id, name, ip := a.Actor()
	alert := "Wazuh alert of rule " + a.RuleID + " (" + a.Description + ")"
	trusted, why := false, "unknown"
	if w := s.deps.Wazuh; w != nil {
		trusted, why = w.OwnTransport(ctx, a)
	}
	switch a.RuleID {
	case "117900":
		f := s.readFence(ctx)
		fn := s.banner.fn.Load()
		if !f.BanFailedSignins || fn == nil || ip == "" {
			return
		}
		if !trusted {
			reason := "the alert didn't come through this installation's own transport (agent " + a.AgentID + ", " + a.Location + ")"
			switch why {
			case "organization":
				reason = "the ban acts only on alerts of a connection of the server: an organization's connection doesn't get the sign-ins"
			case "unknown":
				reason = "the connection can't tell how this installation's events reach its manager: run its delivery check"
			case "mode":
				reason = "the ban acts only when this installation's events reach the manager through the file its agent reads (file mode); " +
					"through the API or syslog anyone may send such an alert"
			}
			s.autoLog(ctx, "address_ban", "wazuh:117900", "Ban after many failed sign-ins", alert, "skipped", reason, "ip:"+ip)
			return
		}
		res := (*fn)(AddressBanRequest{IP: ip, Minutes: f.BanMinutes, Source: "wazuh:117900",
			SourceName: "Ban after many failed sign-ins", Alert: alert, Protected: s.banProtected(ctx)})
		_ = s.serverAudit(ctx, "address_banned_by_rule", "Address "+ip+" "+res.Outcome+" by the rule on many failed sign-ins: "+res.Reason+"; "+alert)
		if res.Outcome == "proposed" {
			if in := s.deps.Integrations; in != nil {
				in.Emit(ctx, integrations.Event{Type: integrations.AlertRaised, Subject: "Ban " + ip + "?",
					Link: "/automation?tab=responses", Data: map[string]any{"severity": "warning", "metric": "address_ban_proposed",
						"message": res.Reason}})
			}
		}
	case "117902":
		if kind != "api_token" || id == "" || !trusted {
			return
		}
		s.autoLog(ctx, "token_revoke", "wazuh:117902", "Revoke an API token after many deleted or banned devices", alert, "proposed",
			"API token "+name+" deleted or banned many devices: revoke it if that wasn't meant", "token:"+id)
		_ = s.serverAudit(ctx, "token_revoke_proposed", "Proposed to revoke API token "+id+" ("+name+"): "+alert)
		if in := s.deps.Integrations; in != nil {
			in.Emit(ctx, integrations.Event{Type: integrations.AlertRaised, Subject: "Revoke API token " + name + "?",
				Link: "/automation?tab=responses", Data: map[string]any{"severity": "critical", "metric": "token_revoke_proposed",
					"message": "API token " + name + " deleted or banned many devices. Revoke it if that wasn't meant.", "token_id": id}})
		}
	}
}

// autoLog writes a line of the log of automatic responses that no device
// is about.
func (s *Server) autoLog(ctx context.Context, kind, source, sourceName, alert, outcome, reason, actionID string) {
	if _, err := s.deps.Store.Exec(ctx, `INSERT INTO device_response_auto (created_at, device_id, org_id, kind, source, source_name, account,
		alert, outcome, reason, action_id, until) VALUES (?, '', '', ?, ?, ?, 'system', ?, ?, ?, ?, '')`,
		time.Now().UTC().Format(time.RFC3339Nano), kind, source, sourceName, alert, outcome, reason, actionID); err != nil {
		logging.Logf("console", "WARN: the log of automatic responses: %v", err)
	}
}

// banProtected are the addresses and ranges the console knows a ban
// never takes: its trusted proxies (TRUST_PROXY, when it names ranges)
// and the hosts of every Wazuh connection. The API server adds its own.
func (s *Server) banProtected(ctx context.Context) map[string]string {
	out := map[string]string{}
	if cfg := s.deps.Config; cfg != nil {
		for _, r := range cfg.TrustProxy.Ranges() {
			out[r] = "trusted_proxy"
		}
	}
	if w := s.deps.Wazuh; w != nil {
		for host := range (wazuhHosts{w}).hosts(ctx) {
			if ip := net.ParseIP(host); ip != nil {
				out[ip.String()] = "wazuh_manager"
				continue
			}
			resolveCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			addrs, err := net.DefaultResolver.LookupIPAddr(resolveCtx, host)
			cancel()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				out[a.IP.String()] = "wazuh_manager"
			}
		}
	}
	return out
}

// wazuhHosts are the hosts of every Wazuh connection: API, indexer and
// dashboard.
type wazuhHosts struct{ w *wazuh.Service }

func (h wazuhHosts) hosts(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	conns, err := h.w.Connections(ctx)
	if err != nil {
		return out
	}
	for _, c := range conns {
		for _, raw := range []string{c.APIURL, c.IndexerURL, c.DashboardURL} {
			if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
				out[u.Hostname()] = true
			}
		}
	}
	return out
}
