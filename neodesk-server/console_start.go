package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionupdates"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/listen"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/fleet"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/signal"
)

// startConsole starts the web console on its own port: CONSOLE_PORT, else
// 3375, and not at all with CONSOLE_PORT=0. The console works on the
// server's database: PostgreSQL through the server's pool, SQLite through
// its own connections to the same file. The returned function stops the
// console and everything it started. requestRestart ends the process to
// be started again; the console calls it only under a supervisor.
// signalProof returns the panel proof of the signal server in this process
// for an account, its console session and whether the browser came over
// HTTPS (signal.Server.PanelProofForBrowser), which the web client's
// bridge presents.
// While the console runs, the signal server takes the client features of
// accounts from it through setFeatures (signal.Server.SetControllerFeatures),
// and answers the clients' HttpProxyRequest with the handler of its client
// API (setAPIProxy, signal.Server.SetAPIProxy).
// clientSockets are the WebSocket endpoints of the signal server and the
// relay, which the console's port serves as well.
// rt hands the console the installation's leases and whether it runs
// clustered; nil runs it alone.
func startConsole(ctx context.Context, cfg *config.Config, database db.Database, apiSrv *api.Server, bus *events.Bus, signalProof func(userID int64, consoleSession string, https bool, clientIP string) []byte, setFeatures func(signal.ControllerFeatures), setAPIProxy func(http.Handler), clientSockets console.ClientSockets, requestRestart func(), rt *clusterRuntime) (func(), error) {
	// Until the console runs, a computer's chat at the API port answers
	// "starting" (503); a server that ends up without one answers 404
	// (L536)
	running := false
	defer func() {
		if !running {
			apiSrv.NoDeviceChat()
			apiSrv.NoOutsideHandler()
			// Fleet schedules run without device scopes, as before the
			// console (main holds them until here)
			apiSrv.NoFleetScope()
		}
	}()
	ccfg, err := consoleconfig.LoadEnv()
	if err != nil {
		return nil, fmt.Errorf("console configuration: %w", err)
	}
	if Version != "" && Version != "dev" {
		ccfg.Version = Version
	}
	if ccfg.Port == 0 {
		return func() {}, nil
	}
	linkConsoleToServer(ccfg, cfg, os.Getenv)

	sdb, err := openConsoleStore(cfg, database)
	if err != nil {
		return nil, err
	}
	if err := sdb.Migrate(ctx); err != nil {
		_ = sdb.Close()
		return nil, fmt.Errorf("console schema: %w", err)
	}
	if err := takeTicketRule(ctx, database, sdb); err != nil {
		_ = sdb.Close()
		return nil, err
	}
	var sharedKV cluster.KV
	if rt != nil && rt.kv != nil {
		sharedKV = rt.kv
	}
	srv, err := console.New(ctx, console.Options{
		Config:         ccfg,
		Store:          sdb,
		API:            apiSrv.InternalHandler(),
		APIListener:    apiSrv.ClientPortHandler(),
		Sealed:         apiSrv.SealedRequests,
		SignAnswer:     apiSrv.SignAnswer,
		SealsRuleReads: apiSrv.SealsRuleReads,

		TakesRecordingUpload: apiSrv.TakesRecordingUpload,

		Events:        bus,
		Roles:         database,
		Version:       Version,
		Commit:        Commit,
		Exit:          requestRestart,
		ServerDB:      cfg.DBPath,
		SignalProof:   signalProof,
		ClientSockets: clientSockets,
		PublicRelay:   cfg.SetPublicRelayServer,
		Leases:        rt.consoleLeases(),
		Clustered:     rt != nil && rt.cfg.Enabled(),
		Settings:      rt.settingsBus(),
		KV:            sharedKV,
		AuditNonces:   apiSrv.AuditNonces(),
		WrongCodes:    apiSrv.WrongCodes(),
		Data:          database,
		DeviceVault:   apiSrv.DeviceVault(),
		ClientSession: apiSrv.ClientSessionUser,
		ClientIP:      cfg.ClientIP,
		Metrics:       newConsoleMetrics(cfg),
		MetricsAccess: metricsAccess(cfg),
		// The settings page shows them (GET /api/settings/metrics)
		MetricsSettings: consoleMetricsSettings(cfg, os.Getenv),
	})
	if err != nil {
		_ = sdb.Close()
		return nil, err
	}
	if err := srv.Start(ctx); err != nil {
		if errors.Is(err, console.ErrDefaultPortTaken) {
			// An older console may hold the port (DECISIONS A62): signal,
			// relay and API keep running
			srv.Stop()
			_ = sdb.Close()
			log.Printf("ERROR: %v", err)
			log.Printf("ERROR: the server runs without its console. Set CONSOLE_PORT to a free port, or CONSOLE_PORT=0 to turn the console off")
			return func() {}, nil
		}
		_ = sdb.Close()
		return nil, err
	}
	setFeatures(srv.Deps().Access.ClientFeaturesOff)
	apiSrv.SetClientFeatures(srv.Deps().Access.ClientFeaturesOff)
	apiSrv.SetMeshAskLanguage(func() string {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return defaultLanguage(ctx, sdb, cmp.Or(ccfg.DefaultLanguage, "en"))
	})
	// Field groups and fleet targets by device field select on the API
	// server too (api/fieldgroups.go)
	apiSrv.SetDeviceFields(srv.Deps().DeviceFields)
	if clientAPI := srv.ClientAPIHandler(); clientAPI != nil {
		setAPIProxy(clientAPI)
		// Outside callers on the API port get the client API
		// (api/outside.go)
		apiSrv.SetOutsideHandler(clientAPI)
	}
	// Computers reach their support chat at the API port, where they send
	// everything else (L526): the API hands it to the console
	apiSrv.SetDeviceChat(srv.DeviceChatHandler())
	// Who is in a group, team or direct conversation (api/chat_scope.go)
	apiSrv.SetChatMembers(srv.Deps().Chat.People)
	// The end of an unattended session the console vouched for goes to
	// its audit log (A279)
	apiSrv.SetRelayEnded(srv.RelayEnded)
	apiSrv.SetDevicePasswordEvents(func(e api.DevicePasswordEvent) {
		srv.DevicePasswordEvent(e.Actor, e.DeviceID, e.Action, e.Details, e.IP)
	})
	// The alert rules on CPU, memory, disk and idle time watch what the
	// heartbeats report (#1491)
	if engine := srv.Deps().Alerts; engine != nil {
		apiSrv.SetUsageReports(usageToAlerts(engine))
	}
	// An isolated device keeps reaching the server at the endpoints
	// devices are configured with
	if info := srv.Deps().ServerInfo; info != nil {
		apiSrv.SetResponseEndpoints(func() (api.ResponseEndpoints, bool) {
			return responseEndpointsOf(info.ResolveRustDeskEndpoints(nil, ""))
		})
	}
	// Response actions on devices go into the audit log too, about their
	// device
	apiSrv.SetResponseAudit(func(e api.ResponseAuditEvent) {
		srv.DeviceAuditEvent(e.Actor, e.DeviceID, e.Action, e.Details, e.IP)
	})
	apiSrv.SetResponseEndAudit(func(e api.ResponseEndEvent) {
		srv.DeviceAuditEnded(e.DeviceID, e.Action, e.Details)
	})
	// A computer that joins with an enrollment token gets the token's
	// device field presets, which the console keeps
	apiSrv.SetEnrollmentPresets(func(e api.EnrollmentPresets) {
		srv.ApplyEnrollmentPresets(e.TokenID, e.TokenName, e.DeviceID, e.OrgID)
	})
	// An installed Companion's heartbeat gets the update the console has
	// for it: the releases it imported and the embedded builds it made
	if updates := srv.Deps().CompanionUpdates; updates != nil {
		apiSrv.SetCompanionUpdates(companionUpdateAnswer(updates))
		apiSrv.SetCompanionUpdateFiles(listen.UpdateFiles(updates.Handler(), cfg.ClientIP))
	}
	// "Update now" of a device without a desktop ends at once when it runs
	// the newest version already
	if releases := srv.Deps().Releases; releases != nil {
		apiSrv.SetHeadlessNewest(func(version string) bool {
			newest := releases.NewestVersion()
			return newest != "" && updater.CompareVersions(version, newest) >= 0
		})
	}
	// The desktop sign-in through the console sends the app to the
	// console's page (DECISIONS A276)
	if mail := srv.Deps().Mail; mail != nil {
		apiSrv.SetConsoleAddress(mail.PanelBaseURLFor)
	}
	apiSrv.SetConsoleSignIn(srv.SignInWithoutPassword)
	// A workflow's steps send only to channels its account reaches; before
	// the scheduler starts
	apiSrv.SetFleetChannels(srv.FleetChannels, srv.FleetChannelsUnfit)
	// Fleet tasks and workflows run within the device scope of their
	// account (#382); the scheduler waited for this
	apiSrv.SetFleetScope(srv.FleetScope)
	// A workflow's response steps run only for an account that may take
	// the action by hand (W78)
	apiSrv.SetFleetPermission(srv.FleetPermission)
	// A workflow's event trigger starts when an alert is raised about a
	// device: the queue hands each one to the API server once (#855)
	if in := srv.Deps().Integrations; in != nil {
		in.AddSink(workflowSink{api: apiSrv})
	}
	// Automatic responses: the fence is the console's setting, a cap that
	// is hit raises an alert there, and "Wazuh alert" rules take their
	// actions through the API server like workflows do
	apiSrv.SetResponseFence(func() api.ResponseFence {
		f := srv.ResponseFence()
		return api.ResponseFence{AutoIsolate: f.AutoIsolate, PerHour: f.PerHour, PerOrgHour: f.PerOrgHour, PerSourceHour: f.PerSourceHour,
			ActionsPerHour: f.ActionsPerHour, ActionsPerOrgHour: f.ActionsPerOrgHour, ActionsPerSourceHour: f.ActionsPerSourceHour}
	})
	apiSrv.SetResponseCapAlert(func(a api.ResponseCapAlert) {
		srv.ResponseCapHit(a.SourceName, a.Source, a.DeviceID, a.Scope, a.Group, a.Limit)
	})
	srv.SetAddressBanner(func(b console.AddressBanRequest) console.AddressBanResult {
		res := apiSrv.BanByRule(api.AddressBan{IP: b.IP, Minutes: b.Minutes, Source: b.Source, SourceName: b.SourceName,
			Alert: b.Alert, Protected: b.Protected})
		return console.AddressBanResult{Outcome: res.Outcome, Reason: res.Reason}
	})
	srv.SetRuleResponder(func(_ context.Context, r alerts.RuleResponse) {
		apiSrv.RunAutoResponse(api.AutoResponse{DeviceID: r.DeviceID, Kind: r.Action, Account: r.Account,
			Source: "rule:" + r.RuleID, SourceName: r.RuleName, Alert: r.Alert, DryRun: r.DryRun, UntilHours: r.UntilHours, OrgID: r.OrgID})
	})
	// Each run of a fleet task that holds alerts, whatever started it,
	// gets a maintenance window for its devices (#618)
	// The Wazuh agent's task: the console registers and queues, the fleet
	// delivers with the enrolment and reports the answers
	if w := srv.Deps().Wazuh; w != nil {
		w.SetAgentFleet(wazuhAgentFleet{api: apiSrv})
		apiSrv.SetWazuhAgentJobs(wazuhAgentJobs{w: w})
		// No device on a Wazuh manager's host is isolated by mistake
		apiSrv.SetResponseGuard(wazuhResponseGuard{w: w})
		// Wazuh's active response never takes an address the device needs
		// to reach the server, its relays or itself
		w.SetARProtected(apiSrv.ProtectedAddresses)
		// A workflow's step runs Wazuh's active response on the device's
		// linked agent
		apiSrv.SetWazuhActiveResponse(func(ctx context.Context, device, command string, fields map[string]string) (bool, error) {
			_, err := w.RunDeviceActiveResponse(ctx, device, "", command, fields)
			var refusal *wazuh.ARRefusal
			if errors.As(err, &refusal) {
				return true, err
			}
			return false, err
		})
	}
	apiSrv.SetFleetHolds(func(h api.FleetHold) {
		fleet.OpenHold(context.Background(), srv.Deps(), strconv.FormatInt(h.TaskID, 10), h.Name, h.CreatedBy, h.Devices, h.GraceMin)
	})
	running = true
	return func() {
		// A stopped console gives no scopes: nothing scheduled runs
		apiSrv.HoldFleetSchedules()
		apiSrv.SetFleetHolds(nil)
		apiSrv.SetWazuhAgentJobs(nil)
		apiSrv.SetResponseGuard(nil)
		apiSrv.SetWazuhActiveResponse(nil)
		if w := srv.Deps().Wazuh; w != nil {
			w.SetARProtected(nil)
		}
		apiSrv.SetConsoleAddress(nil)
		apiSrv.SetConsoleSignIn(nil)
		apiSrv.SetRelayEnded(nil)
		apiSrv.SetDevicePasswordEvents(nil)
		apiSrv.SetUsageReports(nil)
		apiSrv.SetResponseAudit(nil)
		apiSrv.SetResponseEndAudit(nil)
		apiSrv.SetResponseEndpoints(nil)
		apiSrv.SetFleetPermission(nil)
		apiSrv.SetFleetChannels(nil, nil)
		apiSrv.SetResponseFence(nil)
		apiSrv.SetResponseCapAlert(nil)
		srv.SetRuleResponder(nil)
		srv.SetAddressBanner(nil)
		apiSrv.SetEnrollmentPresets(nil)
		apiSrv.SetCompanionUpdates(nil)
		apiSrv.SetCompanionUpdateFiles(nil)
		apiSrv.SetHeadlessNewest(nil)
		apiSrv.SetDeviceChat(nil)
		apiSrv.SetOutsideHandler(nil)
		setAPIProxy(apiSrv.PortHandler())
		setFeatures(nil)
		srv.Stop()
		_ = sdb.Close()
	}, nil
}

// consoleLeases are the leases the console's jobs ask, nil (every job
// runs) without a runtime.
func (rt *clusterRuntime) consoleLeases() kit.Leases {
	if rt == nil || rt.leases == nil {
		return nil
	}
	return rt.leases
}

// applySavedPublicRelay gives the signal server the relay the console's
// settings name ("Public relay server": saved in the console, else
// PUBLIC_RELAY_SERVER), before any device asks for a relay. The console
// tells it again after each save (Options.PublicRelay). A console
// configuration that does not load leaves RELAY_SERVERS.
func applySavedPublicRelay(cfg *config.Config, getenv func(string) string) {
	ccfg, err := consoleconfig.Load(getenv)
	if err != nil {
		return
	}
	info := serverinfo.New(serverinfo.Options{DataDir: ccfg.DataDir, EnvPath: ccfg.EnvPath, Getenv: getenv})
	if relay := info.ReadPublicEndpointEnv().PublicRelayServer; relay != "" {
		cfg.SetPublicRelayServer(relay)
		log.Printf("Relay for devices: %s, the public relay server of the console's settings", relay)
	}
}

// linkConsoleToServer points the console at the API of this process when
// neither NEODESK_API_URL nor HBBS_API_URL names another, and at the
// ports its signal server and relay listen on (the browser viewer's
// sockets, the status page, the attestation) unless WS_HBBS_PORT or
// WS_HBBR_PORT name others.
func linkConsoleToServer(ccfg *consoleconfig.Config, cfg *config.Config, getenv func(string) string) {
	if getenv("NEODESK_API_URL") == "" && getenv("HBBS_API_URL") == "" {
		ccfg.APIHost = net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.APIPort))
	}
	if strings.TrimSpace(getenv("WS_HBBS_PORT")) == "" && cfg.SignalPort > 0 {
		ccfg.SignalPort = cfg.SignalPort
	}
	if strings.TrimSpace(getenv("WS_HBBR_PORT")) == "" && cfg.RelayPort > 0 {
		ccfg.RelayPort = cfg.RelayPort
	}
}

// takeTicketRule puts what the first start of a new install decided
// (startTicketRule) into the console's settings, unless somebody set it
// there already.
func takeTicketRule(ctx context.Context, database db.Database, sdb *store.DB) error {
	rule, err := database.GetConfig(config.TicketsWithoutDeviceKey)
	if err == nil && rule != "" {
		_, err = sdb.Exec(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO NOTHING`, access.TicketsWithoutDeviceSetting, rule)
	}
	if err != nil {
		return fmt.Errorf("rule for tickets without a device: %w", err)
	}
	return nil
}

// openConsoleStore opens the console's access to the server's database.
func openConsoleStore(cfg *config.Config, database db.Database) (*store.DB, error) {
	if pg, ok := database.(*db.PostgresDB); ok {
		return store.OpenPostgres(pg.Pool()), nil
	}
	sdb, err := store.OpenSQLite(cfg.DBPath)
	if err != nil {
		return nil, fmt.Errorf("console database: %w", err)
	}
	return sdb, nil
}

// companionUpdateAnswer hands a Companion's heartbeat to the console's
// update service and its answer back to the API.
func companionUpdateAnswer(updates *companionupdates.Service) func(context.Context, api.CompanionUpdateQuery) *api.CompanionUpdate {
	return func(ctx context.Context, q api.CompanionUpdateQuery) *api.CompanionUpdate {
		update := updates.Answer(ctx, companionupdates.Query{
			DeviceID: q.DeviceID, Kind: q.Kind, Version: q.Version, Bundle: q.Bundle,
			Identity: q.Identity, Platform: q.Platform, Arch: q.Arch, Format: q.Format, Protocol: q.Protocol,
			FailedManifest: q.FailedManifest,
		})
		if update == nil {
			return nil
		}
		return &api.CompanionUpdate{Kind: update.Kind, Version: update.Version, Base: update.Base,
			From: update.From, Digest: update.Digest, Rollback: update.Rollback}
	}
}

// wazuhAgentFleet is the API server's fleet as the Wazuh service uses it
// for the wazuh_agent task.
type wazuhAgentFleet struct{ api *api.Server }

func (f wazuhAgentFleet) Capable(deviceID string) bool {
	return f.api.DeviceCapable(deviceID, api.WazuhAgentCapability)
}

func (f wazuhAgentFleet) CapableOf(deviceID, capability string) bool {
	return f.api.DeviceCapable(deviceID, capability)
}

func (f wazuhAgentFleet) Restriction(deviceID string) string { return f.api.FleetRestriction(deviceID) }

func (f wazuhAgentFleet) Queue(account, orgID, deviceID, name string, job json.RawMessage) (int64, int64, error) {
	return f.api.QueueWazuhAgentTask(account, orgID, deviceID, name, job)
}

func (f wazuhAgentFleet) DeviceKey(deviceID string) []byte { return f.api.DeviceSigningKey(deviceID) }

func (f wazuhAgentFleet) Facts(deviceIDs []string) (map[string]wazuh.FleetFacts, error) {
	facts, err := f.api.WazuhFleetFacts(deviceIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]wazuh.FleetFacts, len(facts))
	for id, fact := range facts {
		out[id] = wazuh.FleetFacts{Capable: slices.Contains(fact.Capabilities, api.WazuhAgentCapability), Capabilities: fact.Capabilities,
			Restriction: fact.Restriction, Key: fact.Key, Product: fact.Product, Companion: fact.Companion}
	}
	return out, nil
}

func (f wazuhAgentFleet) AccountScope(account string) (func(string) bool, string, error) {
	allowed, err := f.api.FleetAccountScope(account)
	switch {
	case errors.Is(err, api.ErrFleetAccountGone):
		return nil, "account_gone", nil
	case errors.Is(err, api.ErrFleetAccountDisabled):
		return nil, "account_disabled", nil
	case errors.Is(err, api.ErrFleetAccountNoFleet):
		return nil, "account_no_fleet", nil
	}
	return allowed, "", err
}

func (f wazuhAgentFleet) Withdraw(taskID, runID int64, note string) bool {
	return f.api.WithdrawWazuhAgentRun(taskID, runID, note)
}

// wazuhAgentJobs is the Wazuh service as the fleet asks it for the
// enrolment of a sealed answer and tells it of answers.
type wazuhAgentJobs struct{ w *wazuh.Service }

// wazuhResponseGuard names the hosts of every Wazuh connection: its API,
// its indexer and its dashboard, where the manager and its parts run.
type wazuhResponseGuard struct{ w *wazuh.Service }

func (g wazuhResponseGuard) ProtectedHosts(ctx context.Context) map[string]string {
	conns, err := g.w.Connections(ctx)
	if err != nil {
		return nil
	}
	hosts := map[string]string{}
	for _, c := range conns {
		for _, raw := range []string{c.APIURL, c.IndexerURL, c.DashboardURL} {
			if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
				hosts[u.Hostname()] = "wazuh_manager"
			}
		}
	}
	return hosts
}

func (j wazuhAgentJobs) Enrolment(deviceID string, runID int64, job json.RawMessage, deviceKey []byte) (json.RawMessage, api.EnrolmentDecision) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	enrolment, decision := j.w.Enrolment(ctx, deviceID, runID, job, deviceKey)
	switch decision {
	case wazuh.EnrolmentSend:
		return enrolment, api.EnrolmentSend
	case wazuh.EnrolmentHold:
		return nil, api.EnrolmentHold
	}
	return nil, api.EnrolmentWithdraw
}

func (j wazuhAgentJobs) RunAnswered(deviceID string, run api.WazuhAgentRun) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		status := run.Status
		if run.NotPickedUp {
			status = wazuh.RunNotPickedUp
		}
		j.w.RunAnswered(ctx, deviceID, run.RunID, status, run.Result)
	}()
}

// responseEndpointsOf are the public endpoints an isolated device keeps
// reaching, from what the console hands out in client configurations;
// false when there are none. Who set the ID server's host and the API
// address decides whether a name without a dot counts (api.knownServerHost).
func responseEndpointsOf(ep serverinfo.ResolvedEndpoints) (api.ResponseEndpoints, bool) {
	if ep.Host == "" || ep.API == "" || ep.Sources.Host == serverinfo.SourceDefault || ep.Sources.Host == serverinfo.SourceRequest {
		return api.ResponseEndpoints{}, false
	}
	byAdmin := func(source string) bool {
		switch source {
		case serverinfo.SourceEnv, serverinfo.SourceSaved, serverinfo.SourcePanelHost, serverinfo.SourceRelayServers:
			return true
		}
		return false
	}
	hostByAdmin := byAdmin(ep.Sources.Host)
	apiByAdmin := byAdmin(ep.Sources.API) || (ep.Sources.API == serverinfo.SourceDerived && hostByAdmin)
	return api.ResponseEndpoints{API: ep.API, IDServer: ep.Host, Relay: ep.Relay, SetByAdmin: hostByAdmin, APISetByAdmin: apiByAdmin}, true
}

// usageToAlerts hands the usage of a heartbeat to the alert rules, beside
// the device's request.
func usageToAlerts(engine *alerts.Engine) func(api.UsageReport) {
	return func(u api.UsageReport) {
		engine.EvaluateInBackground(func(ctx context.Context) error {
			return engine.EvaluateUsage(ctx, u.DeviceID, alerts.Usage{CPU: u.CPU, Memory: u.Memory,
				FullestDisk: u.FullestDisk, AllDisks: u.AllDisks, IdleSeconds: u.IdleSeconds, IdleEnded: u.IdleEnded})
		})
	}
}
