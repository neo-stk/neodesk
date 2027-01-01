package dashboard

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/weburl"
)

// probeTimeout is how long a port probe waits for the connection.
const probeTimeout = 2 * time.Second

// service is the state of one part of the server: "running", "stopped"
// or "unknown".
type service struct {
	Status string `json:"status"`
}

type statusData struct {
	Backend string `json:"backend"`
	// Uptime is the console's own, in whole seconds.
	UptimeSeconds int64   `json:"uptime_seconds"`
	Hbbs          service `json:"hbbs"`
	Hbbr          service `json:"hbbr"`
	Signal        service `json:"signal"`

	APIPort                int  `json:"api_port"`
	SignalPort             int  `json:"signal_port"`
	RelayPort              int  `json:"relay_port"`
	NATPort                int  `json:"nat_port"`
	WSSignalPort           int  `json:"ws_signal_port"`
	WSRelayPort            int  `json:"ws_relay_port"`
	ClientAPIPort          int  `json:"client_api_port"`
	ConsolePort            int  `json:"console_port"`
	WazuhAgentSync         bool `json:"wazuh_agent_sync,omitempty"`
	WazuhVulnerabilitySync bool `json:"wazuh_vulnerability_sync,omitempty"`
	// WazuhAlertImport: an enabled connection imports alerts; said to
	// accounts with device.security_view or server.config
	WazuhAlertImport bool `json:"wazuh_alert_import,omitempty"`
	// ApplianceHealth is populated only on VM appliance installs for admins
	// with server.config so non-appliance responses stay unchanged.
	ApplianceHealth *ApplianceHealth `json:"appliance_health,omitempty"`
	// KeyFileProblem is what is wrong with the server's .device_vault_key,
	// "unreadable" or "differs" (from the one of another server of the
	// installation); said to accounts with server.config
	KeyFileProblem string `json:"key_file_problem,omitempty"`
	// SignOnAccountsWaiting counts the accounts that need an email address
	// before they can sign in with single sign-on, of those the caller may
	// change; said to accounts with user.edit
	SignOnAccountsWaiting int `json:"signon_accounts_waiting_count,omitempty"`
}

// serverStatus answers GET /api/server/status: whether the API, the
// signal server and the relay run, and the ports of the install.
//
// The three are one program: when the API answers its health check, the
// other two run as well. Only when it does not are the signal and relay
// ports probed, the relay first, each for up to two seconds.
func (h *handlers) serverStatus(w http.ResponseWriter, r *http.Request) {
	cfg := h.d.Config
	health := h.backend.GetHealth(r.Context())
	api := service{"stopped"}
	relay, signal := service{"running"}, service{"running"}
	if health.Get("status") == "running" {
		api.Status = "running"
	} else {
		relay = h.probe(r, cfg.RelayHost, cfg.RelayPort)
		signal = h.probe(r, cfg.SignalHost, cfg.SignalPort)
	}

	// An API address that cannot be read fails the request, after the
	// probes
	address, ok := weburl.Parse(cfg.APIURL)
	if !ok {
		h.log.Error("Server status error: the API address is not a URL")
		serverError(w, r)
		return
	}
	apiPort, _ := strconv.Atoi(address.Port)
	if apiPort == 0 {
		apiPort = cfg.GoAPIPort
	}
	if apiPort == 0 {
		apiPort = 21114
	}
	clientAPIPort := apiPort
	if cfg.APIEnabled {
		clientAPIPort = cfg.APIPort
	}

	var wazuhAgentSync, wazuhVulnerabilitySync, wazuhAlertImport bool
	if h.d.Wazuh != nil && (kit.HasPermission(r, "device.security_view") || kit.HasPermission(r, "server.config")) {
		wazuhAlertImport, _ = h.d.Wazuh.AlertImportAvailable(r.Context())
	}
	if h.d.Wazuh != nil && kit.HasPermission(r, "device.security_view") {
		wazuhVulnerabilitySync, _ = h.d.Wazuh.VulnerabilitySyncAvailable(r.Context())
		wazuhAgentSync, _ = h.d.Wazuh.AgentSyncAvailable(r.Context())
	}
	var applianceHealth *ApplianceHealth
	if cfg.Appliance && kit.HasPermission(r, "server.config") {
		applianceHealth = h.applianceHealth(cfg)
	}
	keyFileProblem := ""
	if kit.HasPermission(r, "server.config") {
		keyFileProblem, _ = health.Get("key_file_problem").(string)
	}
	kit.OK(w, r, statusData{
		KeyFileProblem:         keyFileProblem,
		SignOnAccountsWaiting:  h.signOnAccountsWaiting(r),
		WazuhAgentSync:         wazuhAgentSync,
		WazuhVulnerabilitySync: wazuhVulnerabilitySync,
		WazuhAlertImport:       wazuhAlertImport,
		ApplianceHealth:        applianceHealth,
		Backend:                "neodesk",
		UptimeSeconds:          int64(h.now().Sub(h.started) / time.Second),
		Hbbs:                   api,
		Hbbr:                   relay,
		Signal:                 signal,
		APIPort:                apiPort,
		SignalPort:             cfg.SignalPort,
		RelayPort:              cfg.RelayPort,
		NATPort:                cfg.SignalPort - 1,
		WSSignalPort:           cfg.SignalPort + 2,
		WSRelayPort:            cfg.RelayPort + 2,
		ClientAPIPort:          clientAPIPort,
		ConsolePort:            cfg.Port,
	})
}

// signOnAccountsWaiting counts the accounts waiting for an email address
// (kit.Deps.SignOnWaiting) that the caller may change. A failure is logged,
// and the status goes out without them.
func (h *handlers) signOnAccountsWaiting(r *http.Request) int {
	caller := kit.User(r)
	if h.d.SignOnWaiting == nil || caller == nil || !kit.HasPermission(r, "user.edit") {
		return 0
	}
	waiting, err := h.d.SignOnWaiting()
	if err != nil {
		h.log.Error("Accounts waiting for an email address:", err)
		return 0
	}
	count := 0
	mayChange := map[string]bool{} // by role, asked once each
	for _, u := range waiting {
		may, known := mayChange[u.Role]
		if !known || u.ID == caller.ID {
			may, err = h.d.Access.MayChangeAccount(r.Context(), caller.ID, caller.Role, access.PolicyUser{ID: u.ID, Role: u.Role})
			if err != nil {
				h.log.Error("Accounts waiting for an email address:", err)
				return 0
			}
			if u.ID != caller.ID {
				mayChange[u.Role] = may
			}
		}
		if may {
			count++
		}
	}
	return count
}

// probe reports whether something accepts TCP connections on a port:
// "running" when it does, "stopped" when the connection is refused or
// takes longer than two seconds, "unknown" for a number that is no port.
func (h *handlers) probe(r *http.Request, host string, port int) service {
	if port < 0 || port > 65535 {
		return service{"unknown"}
	}
	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
	defer cancel()
	conn, err := h.dial(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return service{"stopped"}
	}
	_ = conn.Close()
	return service{"running"}
}
