// Package console serves the web console on its own port: the JSON API, the
// websockets and the built web app (web-ui/build).
//
// Every request passes one pipeline (pipeline.go) whose steps and order
// are those of the Node console's server.js. Route groups add their routes
// to one of two tables: Early, for the client and device API that sit
// before the request language and the CSRF gate, and Router, for
// everything else (routes.go). A websocket upgrade to a path a socket is
// registered for (sockets.go, package console/ws) goes to that socket
// instead.
package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations/channels"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mailintake"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync/zammad"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/binderr"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/addressbooks"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/clientaudit"
	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/allowfrom"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authimport"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/avatars"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/chatstore"
	"github.com/neodeskapp/neodesk/neodesk-server/console/clientrelease"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionupdates"
	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/csrf"
	"github.com/neodeskapp/neodesk/neodesk-server/console/detections"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/discovery"
	"github.com/neodeskapp/neodesk/neodesk-server/console/filetransfer"
	"github.com/neodeskapp/neodesk/neodesk-server/console/generator"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/guestaccess"
	"github.com/neodeskapp/neodesk/neodesk-server/console/helpmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/housekeeping"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/impersonation"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jobs"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/limits"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ndrelay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/onboard"
	"github.com/neodeskapp/neodesk/neodesk-server/console/poweredby"
	"github.com/neodeskapp/neodesk/neodesk-server/console/qr"
	"github.com/neodeskapp/neodesk/neodesk-server/console/registrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/remoterelay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/restart"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/chat"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/settingsbackup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/tickets"
	"github.com/neodeskapp/neodesk/neodesk-server/console/schema"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securityalerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/serverinfo"
	"github.com/neodeskapp/neodesk/neodesk-server/console/servermgmt"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/sitedata"
	"github.com/neodeskapp/neodesk/neodesk-server/console/statuspush"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
	"github.com/neodeskapp/neodesk/neodesk-server/console/webui"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ws"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/signedanswer"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/fixedpath"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
	"github.com/neodeskapp/neodesk/neodesk-server/metrics"
)

// Options are what the console needs from the server it runs in.
type Options struct {
	// Config is the console's configuration.
	Config *config.Config
	// Store is the console's database, migrated. The caller closes it
	// after Stop.
	Store *store.DB
	// API is the API server's handler for calls from inside the process
	// (api.Server.InternalHandler).
	API http.Handler
	// APIListener is what the API server's listener serves
	// (api.Server.ClientPortHandler). The client API port in proxy mode
	// passes its clients' requests to it, each with the client's address.
	// nil sends them to the API's address over a connection.
	APIListener http.Handler
	// Sealed opens the API requests the apps seal for the handler it gets
	// and seals its answers (api.Server.SealedRequests). nil leaves them
	// as they come.
	Sealed func(next http.Handler) http.Handler
	// SignAnswer signs an answer to a device with the server's key
	// (api.Server.SignAnswer). nil signs none.
	SignAnswer func(a signedanswer.Answer) (signature []byte, at uint64)
	// SealsRuleReads reports whether the server takes the service channel
	// (api.Server.SealsRuleReads). nil or false announces nothing.
	SealsRuleReads func() bool
	// TakesRecordingUpload reports whether an upload of a recording with the
	// token of a device may count as the device's
	// (api.Server.TakesRecordingUpload). nil takes every one.
	TakesRecordingUpload func(r *http.Request, deviceID string) (bool, error)
	// Events is the server's event bus. nil turns the event stream of
	// GoAPI off.
	Events *events.Bus
	// Settings is the settings bus of the installation (cluster mode):
	// the console says there which of its settings it changed and reads
	// again what other instances changed. nil when the server runs alone.
	Settings *events.Bus
	// Roles is the server's database with the role overrides. nil leaves
	// every role with its built-in permissions.
	Roles access.OverrideStore
	// Version and Commit are the running binary's (main.Version and
	// main.Commit), for the updater.
	Version, Commit string
	// Exit asks the process to end with the exit status that makes its
	// supervisor start it again (DECISIONS A30). The console calls it only
	// when an installer named a supervisor (NEODESK_SUPERVISOR): after
	// a confirmed restart, an installed update and a restore. Nil never
	// ends the process.
	Exit func()
	// ServerDB is the server's database DSN (its -db flag or DB_URL): the
	// SQLite file a data backup holds and a restore of the server's
	// database is left next to. Empty takes DB_PATH.
	ServerDB string
	// SignalProof returns the frame the web client's bridge writes first on
	// its connection to the signal server of this process, for the bridge
	// of the account with the id, 0 for a guest, and whether the browser's
	// upgrade came over HTTPS (signal.Server.PanelProofForBrowser). nil:
	// the bridge sends none, and the signal server treats it as any client.
	SignalProof func(userID int64, consoleSession string, https bool, clientIP string) []byte
	// ClientSockets are the WebSocket endpoints for clients of the signal
	// server and the relay of this process, which the console's port serves
	// at /ws/id and /ws/relay as well (clientsockets.go). A nil one leaves
	// its path as it is without.
	ClientSockets ClientSockets
	// PublicRelay is told the relay the console's settings name after each
	// save of the public endpoints, so the signal server of this process
	// gives devices that relay (config.Config.SetPublicRelayServer). nil
	// tells nobody.
	PublicRelay func(relay string)
	// Leases says which of the once-per-installation jobs this instance
	// runs when several share the database (cluster.Leases; names in
	// kit/leases.go). nil runs them all, as a lone server does.
	Leases kit.Leases
	// Clustered is set when the server shares its installation with other
	// instances (VALKEY_URL): LAN discovery and the mDNS announcement,
	// which would announce one pod, stay off.
	Clustered bool
	// KV is the store of short-lived values the instances share
	// (cluster.NewValkeyKV): the steps of used second-factor codes, the
	// pending second steps of the client API and the nonces of device
	// proofs. nil keeps them in memory, as a lone server does.
	KV cluster.KV
	// AuditNonces is the memory of the devices' session reports taken, the
	// API server's own (api.Server.AuditNonces), so a retry that reaches
	// the other listener isn't stored twice. nil keeps one of its own.
	AuditNonces *clientaudit.Nonces
	// WrongCodes caps the wrong two-factor codes of an account on both
	// ports together, the API server's own (api.Server.WrongCodes)
	WrongCodes *auth.WrongCodes
	// Data is the server's database, for what the console reads and writes
	// there without a store of its own: sites and relay nodes
	// (kit.Deps.Sites). nil leaves those routes without data.
	Data db.Database
	// DeviceVault is the key file of the device secrets, which seals the
	// passwords of shared address books' entries; nil stores none.
	DeviceVault addressbooks.Vault
	// ClientSession reads a sign-in token of the server's API
	// (kit.Deps.ClientSession); nil knows none.
	ClientSession func(token string) (username, role string, ok bool)
	// updaterOptions changes the updater's options before it is built:
	// tests give it a GitHub and a binary of their own.
	updaterOptions func(*updater.Options)
	// ClientIP is the server's rule for a client's address
	// (config.Config.ClientIP: forwarded headers only from TRUSTED_PROXIES
	// with TRUST_PROXY on). The NeoDesk apps' calls the console's port
	// hands to the server's API count clients by it (deviceapi.go), as the
	// API's port does. nil counts every client by its socket's address.
	ClientIP func(r *http.Request) string
	// Metrics is the console's own Prometheus collector, served at
	// /metrics on the console's port (metrics.go). nil: no /metrics
	// (METRICS_ENABLED or METRICS_CONSOLE off).
	Metrics *metrics.Collector
	// MetricsAccess lets callers reach /metrics without an account
	// (METRICS_PUBLIC, METRICS_IP_ALLOWLIST, METRICS_TOKEN); everyone else
	// needs a sign-in or API token with metrics.view.
	MetricsAccess metrics.Access
	// MetricsSettings are the server's metrics settings as it read them at
	// its start, which the settings page shows (GET /api/settings/metrics).
	// nil: the page says the server named none.
	MetricsSettings *kit.MetricsSettings
}

// Server is the console's HTTP server.
type Server struct {
	cfg      *config.Config
	deps     *kit.Deps
	early    *kit.Router
	router   *kit.Router
	pipeline http.Handler
	jobs     *jobs.Registry
	// net are the listeners (listeners.go)
	net listeners
	// authImport says where the old console's auth.db is (Start imports
	// it).
	authImport authimport.Options
	// apiListener is Options.APIListener, for the client API port
	apiListener http.Handler
	// sealed is Options.Sealed, for step 3 of the pipeline
	sealed func(next http.Handler) http.Handler
	// apiClientIP is Options.ClientIP
	apiClientIP func(r *http.Request) string
	// clientSockets is Options.ClientSockets
	clientSockets ClientSockets
	// tokens are the API tokens (package admintoken); tokenRefusals keeps
	// the audit log of refused tokens to one entry a minute per token
	tokens        *admintoken.Service
	tokenRefusals *onceAMinute
	// impersonation holds "Sign in as" to read-only (package
	// impersonation): a step of the pipeline and the socket upgrades
	impersonation *impersonation.Service
	// proxyHint logs once that a proxy TRUST_PROXY ignores is in front
	proxyHint untrustedProxyHint
	// clientAPIHint says so for the client API's port
	clientAPIHint untrustedProxyHint
	// metrics and metricsAccess are Options.Metrics and
	// Options.MetricsAccess (metrics.go)
	metrics       *metrics.Collector
	metricsAccess metrics.Access
	// ruleResponder takes the response actions of "Wazuh alert" rules
	// (SetRuleResponder)
	ruleResponder ruleResponderHook
	// banner bans addresses for the rule on the server itself
	// (SetAddressBanner)
	banner addressBannerHook
	// detections notices what takes a memory to notice (package
	// detections)
	detections *detections.Service
}

// clientAPIPort is the client API port while the console listens on it
// (API_PORT while API_ENABLED is on), 0 otherwise.
func clientAPIPort(cfg *config.Config) int {
	if !cfg.APIEnabled {
		return 0
	}
	return cfg.APIPort
}

// makeDefault is fixedpath.MakeDefault. Tests replace it.
var makeDefault = fixedpath.MakeDefault

// New builds the console server: its services, the pipeline and the
// routes of every group. Nothing runs before Start.
func New(ctx context.Context, opts Options) (*Server, error) {
	cfg := opts.Config
	getenv := cfg.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	s := &Server{cfg: cfg, early: kit.NewRouter(), router: kit.NewRouter(), jobs: jobs.New(), apiListener: opts.APIListener, sealed: opts.Sealed, apiClientIP: opts.ClientIP, clientSockets: opts.ClientSockets}
	// lease is the Held check of one job, for the services that take one
	lease := func(name string) func() bool {
		return func() bool { return opts.Leases == nil || opts.Leases.Held(name) }
	}
	// The start steps below create tables and rows once (the chat's and
	// the tokens' tables, the old chat history, the sessions' columns):
	// instances that start together take turns
	unlock, err := opts.Store.LockInstallation(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()

	// Before anything is made in it, also when DATA_DIR names another folder.
	// An account that may not make it runs without: what needs the folder
	// fails on its own, and the session secret stays in memory
	if err := makeDefault(cfg.ConsoleDir); errors.Is(err, fs.ErrPermission) {
		logging.Logf("console", "WARN: this account may not make the console's folder, name one it may change in CONSOLE_DIR: %v", err)
	} else if err != nil {
		return nil, fmt.Errorf("the console's folder: %w", err)
	}
	if err := os.MkdirAll(cfg.UploadsDir, 0o755); err != nil {
		logging.Logf("console", "WARN: cannot create the uploads folder %s: %v", cfg.UploadsDir, err)
	}
	if err := s.loadCertificates(); err != nil {
		return nil, err
	}
	// A session secret file that holds no usable secret does not stop the
	// console: it starts with the last good secret or a new one, and the
	// notice goes into the log and the console's activity log (L399)
	secret, secretNotice, err := session.LoadSecret(getenv, cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("session secret: %w", err)
	}

	// The console serves HTTPS only when its certificate loaded. HTTPS mode
	// without one runs on plain HTTP: the cookies keep their HTTPS names
	// without Secure, and pages do not ask the browser to upgrade.
	secure := cfg.HTTPS && s.net.cert != nil

	// The tables and columns of the console's features (package schema):
	// the audit chain's columns come first, the entries from before are
	// sealed in the background once the jobs start. The move between
	// SQLite and PostgreSQL creates the same through the same function.
	if err := schema.Ensure(ctx, opts.Store); err != nil {
		return nil, err
	}
	audit := auditlog.New(opts.Store)
	if secretNotice != "" {
		if err := audit.Write(ctx, 0, "session_secret_replaced", secretNotice, ""); err != nil {
			logging.Logf("console", "WARN: %v", err)
		}
	}
	if cfg.WebUIDir == "" && !webui.HasEmbeddedBuild() {
		logging.Logf("console", "WARN: this binary was built without the web app (go run ./cmd/embed-webui before go build) and WEB_UI_DIR is not set: the console answers no pages")
	}
	host := webui.New(webui.Options{
		Embedded:   cfg.WebUIDir == "",
		Dir:        cfg.WebUIDir,
		HTTPS:      secure,
		Production: cfg.Production,
		Session: func(r *http.Request) (bool, string) {
			user := kit.User(r)
			if user == nil {
				return false, ""
			}
			return true, user.Role
		},
		Secure:   func(r *http.Request) bool { return cfg.TrustProxy.Scheme(r) == "https" },
		ClientIP: cfg.TrustProxy.ClientIP,
	})
	sessions, err := session.New(ctx, session.Options{
		DB:         opts.Store,
		Secret:     secret,
		HTTPS:      cfg.HTTPS,
		Secure:     secure,
		Policy:     session.PolicyFromEnv(getenv),
		TrustProxy: cfg.TrustProxy,
		Audit: func(ctx context.Context, userID int64, action, details, ip string) {
			if err := audit.Write(ctx, userID, action, details, ip); err != nil {
				logging.Logf("console", "WARN: %v", err)
			}
		},
		OnError: func(w http.ResponseWriter, r *http.Request, err error) {
			host.ServerError(w, r, err, http.StatusInternalServerError)
		},
		CleanupLease: lease(kit.LeasePanelSessionCleanup),
	})
	if err != nil {
		return nil, fmt.Errorf("session store: %w", err)
	}
	// The console network restriction ends the sessions of browsers
	// outside it; the sign-in routes refuse them (package allowfrom)
	network := allowfrom.New(opts.Store, getenv)
	sessions.RestrictAddresses(func(ctx context.Context, ip string) bool {
		rule, err := network.Rule(ctx)
		if err != nil {
			// The request reads the same database: it fails there too
			logging.Logf("console", "WARN: console network restriction: %v", err)
			return true
		}
		return rule.Allows(ip)
	})
	protector, err := csrf.New(csrf.Options{
		Secret:        secret,
		HTTPS:         cfg.HTTPS,
		Secure:        secure,
		SecureRequest: sessions.SecureCookie,
		CookieAuth:    s.cookieAuth,
		BodyToken:     csrfBodyToken,
		OnError:       host.CSRFError,
	})
	if err != nil {
		return nil, fmt.Errorf("csrf: %w", err)
	}

	bundle := i18n.New(cfg.LangDir, cfg.DefaultLanguage)
	if cfg.LangDir == "" && cfg.Static != nil {
		// The language files in the binary, read only
		if bundle.FS, err = fs.Sub(cfg.Static, "lang"); err != nil {
			return nil, fmt.Errorf("the language files in the binary: %w", err)
		}
		bundle.Dir = filepath.Join("(built in)", "lang")
	}
	bundle.Logf = func(format string, args ...any) { logging.Logf("console", format, args...) }
	bundle.Load()
	languages := &i18n.Handlers{
		Bundle:       bundle,
		SecureCookie: sessions.SecureCookie,
		PreferredLanguage: func(r *http.Request) string {
			if user := kit.User(r); user != nil {
				return user.PreferredLanguage
			}
			return ""
		},
		Logf: func(format string, args ...any) { logging.Logf("console", "ERROR: "+format, args...) },
	}
	if opts.Settings != nil {
		languages.OnChange = func(code string) {
			events.SettingsChanged(opts.Settings, events.SettingsI18n, map[string]string{"code": code})
		}
	}

	api := goapi.New(opts.API, goapi.WithHost(cfg.APIHost), goapi.WithEventBus(opts.Events), goapi.WithActor(accountName), goapi.WithToken(tokenName))

	s.deps = &kit.Deps{
		Router:      s.router,
		Early:       s.early,
		Config:      cfg,
		Store:       opts.Store,
		Sessions:    sessions,
		Network:     network,
		CSRF:        protector,
		Access:      access.New(opts.Store, access.NewDBRoleSource(opts.Roles), access.Options{DeviceScopeDefault: cfg.DeviceScopeDefault}),
		CustomRoles: customRoleStore(opts.Roles),
		Limits: limits.NewSet(limits.Options{
			// The address the request was begun with: the client API's port
			// has a rule of its own (clientAPITrust)
			ClientIP: kit.ClientIP,
			UserKey:  userKey,
			Getenv:   getenv,
			// s.deps is made by now when a request comes
			MayRecord: func(r *http.Request) bool { return s.deps.MayRecord(r) },
			Refused: func(r *http.Request, limiter string) {
				s.deps.RateRefusals.Note(kit.ClientIP(r), limiter)
			},
		}),
		I18n:  languages,
		WebUI: host,
		GoAPI: api,
		Audit: audit,
		// The unattended sessions the server vouched for, until the relay
		// ends them (RelayEnded)
		Unattended: onboard.NewUnattendedBook(),
		Log:        kit.NewLogger(cfg.LogLevel, cfg.Production),
		Jobs:       s.jobs,

		Leases:         opts.Leases,
		Clustered:      opts.Clustered,
		KV:             kvOrMemory(opts.KV),
		AuditNonces:    opts.AuditNonces,
		ClientSession:  opts.ClientSession,
		SignAnswer:     opts.SignAnswer,
		SealsRuleReads: opts.SealsRuleReads,

		TakesRecordingUpload: opts.TakesRecordingUpload,

		Sites:        sitedata.New(opts.Data),
		AddressBooks: addressbooks.New(opts.Data).WithVault(opts.DeviceVault),
	}
	if opts.Data != nil {
		s.deps.SignOnWaiting = func() ([]*db.User, error) { return db.SignOnWaiting(opts.Data) }
	}
	s.deps.ServerInfo = serverinfo.New(serverinfo.Options{
		PubKeyPath: cfg.PubKeyPath,
		APIKeyPath: cfg.APIKeyPath,
		DBPath:     cfg.DBPath,
		APIURL:     cfg.APIURL,
		GoAPIPort:  cfg.GoAPIPort,
		APIPort:    cfg.APIPort,
		// clients are given the client API port while it is on (A166)
		ClientAPIPort:  clientAPIPort(cfg),
		ClientAPIHTTPS: cfg.APIEnabled && s.net.apiCert != nil,
		DataDir:        cfg.DataDir,
		EnvPath:        cfg.EnvPath,
		OnPublicRelay:  opts.PublicRelay,
		IsDocker:       cfg.Docker,
		Getenv:         getenv,
		ComposePath:    cfg.ComposePath,
		GoAPI:          api,
		QR: func(text string) (string, error) {
			return qr.PNGDataURL(text, qr.Options{Width: 256, Margin: 2})
		},
		Logger: s.deps.Log,
	})
	s.deps.Avatars = avatars.New(avatars.Options{DB: opts.Store, Logger: s.deps.Log.Child("Avatar")})
	// The fonts an install of the Node console has go to the new folder
	// once, before the branding lists them
	if err := copyOldFonts(cfg.OldFontsDir, cfg.FontsDir); err != nil {
		logging.Logf("console", "WARN: installed fonts: %v", err)
	}
	// The branding's cache is the one copy of the settings: every write
	// goes through this service. Font downloads go through its outbound
	// guard.
	s.deps.Branding, err = branding.New(branding.Options{
		DB: opts.Store, UploadsDir: cfg.UploadsDir, FontsDir: cfg.FontsDir, FontCacheFile: cfg.FontCacheFile,
		TempDir: cfg.TempDir, ThemesDir: cfg.ThemesDir, PalettesFile: cfg.PalettesFile, FaviconFile: cfg.FaviconFile,
		Files:    cfg.Static,
		OnChange: func() { events.SettingsChanged(opts.Settings, events.SettingsBranding, nil) },
	})
	if err != nil {
		return nil, fmt.Errorf("branding: %w", err)
	}
	// The pages that have no branding service at hand (the "use HTTPS"
	// page, the page of a redirect, the API server's pages) ask here
	// whether they carry the "Powered by NeoDesk" badge
	poweredby.Decide(s.deps.Branding.PoweredBy)
	events.OnSettingsChanged(ctx, opts.Settings, func(what string, data map[string]string) {
		switch what {
		case events.SettingsBranding:
			s.deps.Branding.LoadBranding(ctx)
		case events.SettingsI18n:
			s.deps.I18n.Reload(data["code"])
		}
	})
	s.deps.GuestAccess = guestaccess.New(guestaccess.Options{HTTPS: cfg.HTTPS, Secure: secure, GoAPI: api})
	// The cache of NeoDesk's client releases, shared by the onboard route
	// and the device list (the newest version, to mark older Headless
	// installs).
	s.deps.Releases = clientrelease.New(clientrelease.Options{
		DataDir: cfg.DataDir,
		Getenv:  getenv,
		Logf:    func(format string, args ...any) { logging.Logf("console", format, args...) },
	})
	// Keep the newest client version warm for the device list: read a local
	// folder, or ask GitHub by itself only where the companion import may
	// (test instances and offline installs set NEODESK_COMPANION_AUTO_IMPORT=off).
	if s.deps.Releases.UsesLocalDir() || envvar.SwitchOr(getenv("NEODESK_COMPANION_AUTO_IMPORT"), true) {
		s.jobs.Add("client release refresh", s.deps.Releases.Run)
		s.jobs.Add("headless release files", func(ctx context.Context) {
			s.deps.Releases.RunHeadless(ctx, func(ctx context.Context) bool { return hasHeadless(api.GetAllPeers(ctx, false)) })
		})
	}
	s.deps.FileTransfer = filetransfer.New(filetransfer.Options{Dir: cfg.TransfersDir, Logger: s.deps.Log})
	s.jobs.Add("file transfer cleanup", s.deps.FileTransfer.Run)
	// Under a supervisor a restart is the process's own exit (A30);
	// otherwise the restart runs through the service manager as it did,
	// and nothing ends the process.
	restartServer := s.deps.ServerInfo.RestartServer
	var exit func()
	if supervisor := updater.Supervisor(getenv); supervisor != "" && opts.Exit != nil {
		restartServer, exit = restart.SupervisorRestart(supervisor), opts.Exit
	}
	if opts.Clustered {
		// One pod restarting itself would leave the others on the old
		// settings: the cluster restarts the pods
		restartServer, exit = restart.ClusterRestart, nil
	}
	s.deps.Restart = restart.New(restart.Options{
		DataDir:       cfg.DataDir,
		GoAPI:         api,
		RestartServer: restartServer,
		Rollbacks:     map[string]restart.Rollback{"connection-mode": restart.ConnectionModeRollback(s.deps.ServerInfo)},
		Exit:          exit,
		Logger:        s.deps.Log,
	})
	s.deps.Generator = generator.New(generator.Options{
		DB: opts.Store, ServerInfo: s.deps.ServerInfo, DataDir: cfg.DataDir, ConsoleDir: cfg.ConsoleDir,
		ArtifactDir: cfg.CompanionArtifactDir, Embedded: cfg.GeneratorEmbedded, WorkerEnabled: cfg.CompanionBuildWorker,
		PollInterval: cfg.CompanionBuildPoll, Cooldown: cfg.CompanionBuildCooldown, Logger: s.deps.Log,
	})
	// Installed Companions update from this server: the releases it
	// imports by itself and the embedded builds it makes of them
	companionReleaseOpts := companionreleases.OptionsFrom(cfg.DataDir, getenv)
	companionReleaseOpts.ImportSourceFunc = func(ctx context.Context) (companionreleases.ImportSource, error) {
		return companionreleases.LoadImportSource(ctx, opts.Store)
	}
	s.deps.CompanionUpdates = companionupdates.New(companionupdates.Options{
		Releases:  companionreleases.New(companionReleaseOpts),
		Generator: s.deps.Generator,
		Headless:  s.deps.Releases.Headless,
		Store:     opts.Store,
		DataDir:   cfg.DataDir,
		Lease:     lease(kit.LeaseCompanionImport),
		Log:       s.deps.Log.Child("COMPANION"),
		Audit: func(ctx context.Context, action, details string) {
			if s.deps.Audit != nil {
				_ = s.deps.Audit.Write(ctx, 0, action, details, "")
			}
		},
		// DeviceGroups is made further down; the rollout runs later
		SyncPeers: func(ctx context.Context) {
			if s.deps.DeviceGroups != nil {
				s.deps.DeviceGroups.SyncServerPeers(ctx)
			}
		},
	})
	s.deps.Generator.SetReleaseTag(s.deps.CompanionUpdates.LatestTag)
	// NEODESK_COMPANION_AUTO_IMPORT=off keeps the console from asking
	// GitHub by itself (test instances, installations without internet);
	// importing by hand still works
	if envvar.SwitchOr(getenv("NEODESK_COMPANION_AUTO_IMPORT"), true) {
		s.jobs.Add("companion release import", s.deps.CompanionUpdates.Run)
	}
	s.jobs.Add("companion versions", s.deps.CompanionUpdates.RunFlush)
	s.deps.DeviceGroups = devicegroups.New(devicegroups.Options{DB: opts.Store, Access: s.deps.Access})
	s.deps.Backend = goapi.NewBackend(api, devicegroups.DeviceStore{Groups: s.deps.DeviceGroups})
	s.deps.SetupGuide = s.newSetupGuide(opts.Store, api)
	// One backup service for the backup routes and the data backup the
	// updater keeps before an install
	backups := settingsbackup.NewBackups(s.deps, opts.ServerDB)
	if err := settingsbackup.NoteRepair(ctx, s.deps, backups); err != nil {
		s.deps.Log.Child("BACKUP").Error("The audit entry of the database repair:", err)
	}
	updates := updater.Options{
		DataDir:    cfg.DataDir,
		ConsoleDir: cfg.ConsoleDir,
		EnvFile:    getenv("NEODESK_ENV_FILE"),
		Version:    opts.Version,
		Commit:     opts.Commit,
		Docker:     cfg.Docker,
		Appliance:  cfg.Appliance,
		Getenv:     getenv,
		DataBackup: backups,
		Setting:    readSetting(opts.Store),
		Logger:     s.deps.Log.Child("UPDATE"),
		Kubernetes: opts.Clustered,
	}
	if opts.updaterOptions != nil {
		opts.updaterOptions(&updates)
	}
	s.deps.Updater = updater.New(updates)
	s.deps.ServesHTTPS = func() bool {
		return s.net.cert != nil || strings.HasPrefix(strings.ToLower(s.deps.Mail.GetPanelBaseURL()), "https://")
	}
	s.deps.Mail = mail.New(mail.Options{
		DB:          opts.Store,
		Transport:   &mail.SMTP{},
		Getenv:      getenv,
		TLSVerify:   cfg.SMTPTLSVerify,
		RequireTLS:  cfg.SMTPRequireTLS,
		Port:        cfg.Port,
		HTTPSPort:   cfg.HTTPSPort,
		PanelHost:   s.deps.ServerInfo.ReadPanelPublicHostValue,
		ServesHTTPS: func() bool { return s.net.cert != nil },
		Logger:      s.deps.Log.Child("Email"),
		// The alert and help request mails: the default language and the branding
		Texts: func() *i18n.Bundle {
			if s.deps.I18n == nil {
				return nil
			}
			return s.deps.I18n.Bundle
		},
		Branding: func() brandmail.Branding { return brandmail.Of(s.deps.Branding) },
	})
	// The outgoing integrations: the event queue, webhooks and what later
	// parts build on them (package integrations)
	// the key file sits with the server's keys, next to the device vault's
	keyDir := cfg.KeysPath
	if keyDir == "" {
		keyDir = cfg.DataDir
	}
	box, err := integrations.LoadBox(keyDir)
	if err != nil {
		s.deps.Log.Child("INTEGRATIONS").Error("Secrets of integrations can't be stored or read:", err)
	}
	s.deps.Integrations = integrations.New(integrations.Options{
		DB: opts.Store, Box: box, BaseURL: s.deps.Mail.GetPanelBaseURL, Version: func() string { return cfg.Version },
		Audit: func(ctx context.Context, action, details string) {
			if s.deps.Audit != nil {
				_ = s.deps.Audit.Write(ctx, 0, action, details, "")
			}
		},
		Logger: s.deps.Log.Child("INTEGRATIONS"),
		// the name people gave the console (Branding), as the mails say it
		ServerName: func() string { return brandmail.Of(s.deps.Branding).Name() },
		// the field values a device's events carry (made further down)
		Fields: func() *devicefields.Service { return s.deps.DeviceFields },
		// sessions and fleet tasks for the detections (made further down)
		OnSession: func(ctx context.Context, username, deviceID string, at time.Time) {
			s.detections.SessionStarted(ctx, username, deviceID, at)
		},
		OnFleetTask: func(ctx context.Context, startedBy, taskID, task string, devices int64) {
			s.detections.FleetTaskStarted(ctx, startedBy, detections.FleetTask{ID: taskID, Name: task, Devices: devices})
		},
	})
	// Refused device tokens: a log line per address and minute, the
	// metrics, and at the limit an audit entry and a security event (#861)
	s.deps.TokenRefusals = kit.NewTokenRefusals(s.deps.Log.Child("DEVICE-AUTH"), nil,
		func(failed bool) { s.metrics.Auth().DeviceTokenRefused(failed) },
		func(ctx context.Context, address string, refusals int, overflow bool) {
			window := strconv.Itoa(int(kit.DeviceTokenRefusalWindow / time.Minute))
			reason := "limit_reached"
			details := "Device tokens refused from " + address + ": " + strconv.Itoa(refusals) + " in " + window + " minutes"
			if overflow {
				// more addresses than the tracker tells apart: they count together
				reason = "limit_reached_many_addresses"
				details = "Device tokens refused from many addresses, the last " + address + ": " + strconv.Itoa(refusals) + " in " + window + " minutes"
			}
			if s.deps.Audit != nil {
				if err := s.deps.Audit.Write(ctx, 0, "device_token_refused", details, address); err != nil {
					s.deps.Log.Child("DEVICE-AUTH").Warn("Audit entry device_token_refused failed:", err)
				}
			}
			if _, err := s.deps.Integrations.EmitSecurity(ctx, integrations.Security{Type: integrations.SecurityDeviceTokenRefused,
				Address: address, Count: int64(refusals), Reason: reason}); err != nil {
				s.deps.Log.Child("DEVICE-AUTH").Warn("Security event of refused device tokens failed:", err)
			}
		})
	// Requests the rate limits refuse (429): a log line per address and
	// limiter a minute, and the metrics (#861)
	s.deps.RateRefusals = kit.NewRateRefusals(s.deps.Log.Child("RATE-LIMIT"), nil,
		func(limiter string) { s.metrics.Auth().RateLimited(limiter) })
	// The notification channels: Slack, Teams, Discord, ntfy, Gotify, Pushover
	channels.Register(channels.Options{
		Texts: func() *i18n.Bundle {
			if s.deps.I18n == nil {
				return nil
			}
			return s.deps.I18n.Bundle
		},
		Guard: s.deps.Integrations.Guard,
	})
	// An alert also goes to the channels its rule names, a workflow's
	// "Send alert" and "Send message" to the channels the step names
	s.deps.Integrations.AddRouter(channels.Router(opts.Store))
	s.jobs.Add("audit chain", func(ctx context.Context) {
		if n, err := auditlog.Seal(ctx, opts.Store); err != nil {
			s.deps.Log.Child("AUDIT").Error("Sealing the audit log:", err)
		} else if n > 0 {
			s.deps.Log.Child("AUDIT").Info(fmt.Sprintf("Sealed %d audit entries into the hash chain", n))
		}
	})
	s.jobs.Add("integrations", s.deps.Integrations.Run)
	s.jobs.Add("integrations bridge", func(ctx context.Context) { s.deps.Integrations.Bridge(ctx, opts.Events) })
	// every audit entry and sign-in goes to the targets that want it, in
	// the order of the audit log's chain; one instance hands them out
	if s.deps.Audit != nil {
		s.deps.Audit.SetNotify(s.deps.Integrations.PokeAudit)
	}
	s.jobs.Add("audit forwarding", func(ctx context.Context) {
		s.deps.Integrations.RunAuditFeed(ctx, lease(kit.LeaseAuditForward))
	})
	// the starts and ends of remote sessions, from the signal server's
	// table; one instance hands them out
	s.jobs.Add("session events", func(ctx context.Context) {
		s.deps.Integrations.RunSessionFeed(ctx, lease(kit.LeaseSessionEvents))
	})
	// Alert mails and evaluations beside a request end with the console:
	// the job below cancels them and waits for them when the jobs stop.
	alertWork, stopAlertWork := context.WithCancel(context.Background())
	// Maintenance windows hold the alerts of their devices back. Their sweep
	// runs on the instance that holds the alert sweep's lease
	s.deps.Maintenance = s.newMaintenance(api, lease(kit.LeaseAlertSweep))
	// The fields admins define for devices, and their values
	s.deps.DeviceFields = devicefields.New(opts.Store)
	s.deps.Alerts = alerts.New(alerts.Options{
		DB:   opts.Store,
		Mail: s.deps.Mail,
		Devices: func(ctx context.Context) ([]*goapi.Object, error) {
			return append(api.GetAllPeers(ctx, false), api.GetAllRemoteTargets(ctx, "", false)...), nil
		},
		Logger:  s.deps.Log.Child("AlertEngine"),
		Context: alertWork,
		Lease:   lease(kit.LeaseAlertSweep),
		// alert.raised for webhooks and channels
		Integrations: s.deps.Integrations,
		Gate:         s.deps.Maintenance,
		// the rules that watch a date field, checked once a day
		DeviceFields:    s.deps.DeviceFields,
		DateFieldsLease: lease(kit.LeaseDateFieldAlerts),
		// the rules on Wazuh alerts pick devices as maintenance windows do,
		// and can open a ticket on the device
		Resolve:     s.deps.Maintenance.Resolve,
		Ticket:      s.openAlertTicket,
		TicketEvent: s.alertTicketEvent,
		DeviceNow:   s.wazuhDeviceNow,
		Paused:      s.alertRulePaused,
		Respond:     s.ruleResponder.respond,
		// a rule's actions keep to its connection's organization (W102)
		ConnectionOrg: s.wazuhConnectionOrg,
		Audit:         s.serverAudit,
	})
	s.jobs.Add("alert engine", func(ctx context.Context) {
		<-ctx.Done()
		stopAlertWork()
		s.deps.Alerts.Wait()
	})
	s.jobs.Add("alert sweep", s.deps.Alerts.Run)
	s.jobs.Add("maintenance windows", s.deps.Maintenance.Run)
	s.jobs.Add("date field alerts", s.deps.Alerts.RunDateFields)
	// Messages the API server stores for agents reach the chat's sockets
	s.jobs.Add("chat events", func(ctx context.Context) { chat.HubOf(s.deps).WatchEvents(ctx, api.Events) })
	// A computer whose credential ends loses its chat socket (L539)
	s.jobs.Add("chat device credentials", func(ctx context.Context) { chat.HubOf(s.deps).WatchDeviceCredentials(ctx, api.Events) })
	s.jobs.Add("chat device recheck", func(ctx context.Context) { chat.HubOf(s.deps).RunDeviceRecheck(ctx) })
	s.jobs.Add("chat wait mail", func(ctx context.Context) { chat.RunWaitMail(ctx, s.deps) })
	s.jobs.Add("help request mail", helpmail.New(helpmail.Options{
		DB: opts.Store, Mail: s.deps.Mail, Events: api.Events, Logger: s.deps.Log.Child("HelpRequestEmail"),
		Lease: lease(kit.LeaseHelpRequestMail),
	}).Run)
	badParam := func(w http.ResponseWriter, r *http.Request, err error) {
		host.ServerError(w, r, err, http.StatusBadRequest)
	}
	s.early.OnBadParam(badParam)
	s.router.OnBadParam(badParam)

	s.deps.Authn, err = authn.New(authn.Options{
		DB:       opts.Store,
		GoAPI:    api,
		Settings: authn.SettingsFromEnv(getenv, cfg.DataDir, cfg.KeysPath),
		QR: func(text string) (string, error) {
			return qr.PNGDataURL(text, qr.Options{Width: 256, Margin: 2})
		},
		Log:        s.deps.Log.Child("AUTH"),
		KV:         opts.KV,
		WrongCodes: opts.WrongCodes,
	})
	if err != nil {
		return nil, fmt.Errorf("sign-in service: %w", err)
	}
	// The console's own revoke of a device's tokens reaches the chat as
	// the API's does, through the event bus (L539)
	s.deps.Authn.OnDeviceTokensRevoked(func(deviceID string) {
		if opts.Events != nil {
			opts.Events.Publish(events.Event{Type: events.EventDeviceCredentialsEnded, Data: map[string]string{"id": deviceID}})
		}
	})

	// The chat beside the messages the API server keeps (A242)
	s.deps.Chat = chatstore.New(opts.Store, nil)
	// Recordings of remote sessions, their rules and storage settings
	recordingsDir := RecordingsDir(cfg.DataDir, cfg.DBPath, opts.ServerDB, opts.Store.IsPostgres())
	s.deps.Recordings = recordings.New(opts.Store, recordings.Options{
		KeyPath:       filepath.Join(recordingsDir, recordings.KeyFileName),
		DefaultFolder: filepath.Join(recordingsDir, "recordings"),
		Warn:          s.deps.Log.Child("RECORDINGS").Warn,
	})
	// Tickets by mail: the mailboxes the server reads, and the mails to
	// the people who wrote in, sent from the integrations' queue
	s.deps.MailIntake = mailintake.New(mailintake.Options{
		DB: opts.Store, Box: s.deps.Integrations.Box(), Mail: s.deps.Mail,
		Tickets: tickets.NewMail(s.deps, chat.HubOf(s.deps).ToDevice),
		Dial:    mailintake.DialIMAP(s.deps.Integrations.Guard()),
		Lease:   lease(kit.LeaseMailIntake),
		Logger:  s.deps.Log.Child("MAILINTAKE"),
	})
	s.deps.Integrations.AddSink(s.deps.MailIntake.Sink())
	s.jobs.Add("mail intake", s.deps.MailIntake.Run)
	// Two-way ticket sync with external ticket systems (Zammad, etc.)
	zammad.Register()
	s.deps.TicketSync = ticketsync.New(ticketsync.Options{
		DB:      opts.Store,
		Box:     s.deps.Integrations.Box(),
		Guard:   s.deps.Integrations.Guard,
		Tickets: tickets.NewSync(s.deps, chat.HubOf(s.deps).ToDevice),
		Queue:   s.deps.Integrations,
		BaseURL: s.deps.Mail.GetPanelBaseURL,
		Lease:   lease(kit.LeaseTicketSync),
		Audit:   func(ctx context.Context, action, details string) { _ = s.serverAudit(ctx, action, details) },
		Logger:  s.deps.Log.Child("TICKETSYNC"),
	})
	s.deps.Integrations.AddSink(s.deps.TicketSync.Sink())
	s.jobs.Add("ticket sync", s.deps.TicketSync.Run)
	// The connections to Wazuh servers, through the integrations' Box and
	// Guard
	s.deps.Wazuh = wazuh.New(wazuh.Options{DB: opts.Store, Box: s.deps.Integrations.Box(), Guard: s.deps.Integrations.Guard,
		Lease: lease(kit.LeaseWazuhOrganizations), DataDir: cfg.DataDir, FileGroup: getenv("WAZUH_FILE_GID"), FileLease: lease(kit.LeaseWazuhFile), SyncLease: lease(kit.LeaseWazuhSync),
		RolloutLease: lease(kit.LeaseWazuhRollout),
		Fields:       s.deps.DeviceFields,
		// The servers the NeoDesk client's policy checks: what clients are
		// given without a request's host; none when only the default
		// "localhost" is left
		ClientServers: func(ctx context.Context) wazuh.ClientServers {
			ep := s.deps.ServerInfo.ResolveRustDeskEndpoints(nil, "")
			if ep.Sources.Host == serverinfo.SourceDefault {
				return wazuh.ClientServers{Key: string(s.deps.ServerInfo.ResolvePublicKey(ctx))}
			}
			return wazuh.ClientServers{IDServer: ep.Host, Relay: ep.Relay, Key: string(s.deps.ServerInfo.ResolvePublicKey(ctx))}
		},
		Audit: func(ctx context.Context, action, details string) {
			if s.deps.Audit != nil {
				_ = s.deps.Audit.Write(ctx, 0, action, details, "")
			}
		},
		// A content pack run writes its entry when it ends, as the person
		// who started it, also long after the request
		AuditAs: func(ctx context.Context, who wazuh.RunActor, action, details string) error {
			if s.deps.Audit == nil {
				return errors.New("no audit log")
			}
			if who.ActorID != 0 && who.ActorID != who.UserID {
				return s.deps.Audit.WriteAbout(ctx, who.ActorID, who.UserID, action, details, who.IP)
			}
			return s.deps.Audit.Write(ctx, who.UserID, action, details, who.IP)
		},
		AuditHas: func(ctx context.Context, mark string) (bool, error) {
			var one int
			err := opts.Store.QueryRow(ctx, `SELECT 1 FROM audit_log WHERE details LIKE ? LIMIT 1`, "%"+mark+"%").Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return err == nil, err
		}})
	// The connections of a deleted organization stop at once and go after
	// a day: the signal server deletes organizations, so the console looks
	// every minute
	// The device fields a connection keeps can't be changed by hand while
	// it keeps them
	s.deps.DeviceFields.SetKeeper(s.deps.Wazuh.Keeps)
	s.jobs.Add("wazuh organizations", s.deps.Wazuh.Run)
	// A content pack run that stopped half way gets its files of before
	// back once its lease ran out
	s.jobs.Add("wazuh pack recovery", s.deps.Wazuh.RunPackRecovery)
	s.deps.Integrations.AddSink(s.deps.Wazuh.EventSink(s.deps.Integrations))
	s.jobs.Add("wazuh file", s.deps.Wazuh.RunEventFile)
	s.jobs.Add("wazuh loopback", func(ctx context.Context) {
		s.deps.Wazuh.RunEventLoopback(ctx, s.deps.Integrations, lease(kit.LeaseWazuhLoopback))
	})
	// Each connection's agents every 5 minutes, linked to devices
	s.jobs.Add("wazuh agents", s.deps.Wazuh.RunAgentSync)
	s.jobs.Add("wazuh device state", s.deps.Wazuh.RunDeviceState)
	// The imported alerts go to the alert rules of the type wazuh_alert;
	// the first import makes the default rule
	s.deps.Wazuh.SetAlertRaiser(wazuhRaiser{s: s})
	// Correlation alerts about this installation's own events may act on
	// the server itself: a ban, a proposal to revoke a token (D4)
	s.deps.Wazuh.SetServerResponder(s.ServerAlert)
	// What alerts raised from Wazuh still have to send (their events,
	// tickets and audit entries), every few seconds, on the instance that
	// reads the alerts
	s.jobs.Add("wazuh alert work", func(ctx context.Context) {
		s.deps.Alerts.RunWazuhWork(ctx, 3*time.Second, lease(kit.LeaseWazuhSync))
	})
	// Each connection's alerts every 15 seconds, and their retention
	s.jobs.Add("wazuh alerts", s.deps.Wazuh.RunAlertImport)
	s.jobs.Add("wazuh alert retention", s.deps.Wazuh.RunAlertRetention)
	// Enrolment keys no device took are removed once their day is over
	s.jobs.Add("wazuh enrolments", s.deps.Wazuh.RunEnrolments)
	// Each connection's agent rollout every 15 minutes: the devices that
	// differ get their job, a stopped rollout raises an alert
	if s.deps.Mail != nil {
		mail := s.deps.Mail
		s.deps.Wazuh.SetPublicURL(mail.GetPanelBaseURL)
	}
	s.deps.Wazuh.SetRolloutNotice(wazuhRolloutNotice(s))
	s.jobs.Add("wazuh rollouts", s.deps.Wazuh.RunRollouts)
	// Whoever restarts a device from a remote session hears when it is
	// back online
	s.deps.RestartNotices = newRestartNotices(s.deps)
	s.jobs.Add("restart notices", func(ctx context.Context) { s.deps.RestartNotices.Run(ctx, opts.Events) })
	// The security alerts: new devices, join requests and repeated failed
	// sign-ins, as digests on the Alerts tab and in the admins' mail
	security := securityalerts.New(securityalerts.Options{
		DB:           opts.Store,
		Mail:         securityalerts.DepsMailer(s.deps),
		Texts:        securityalerts.DefaultTexts(s.deps),
		NewDevices:   securityalerts.PeersSince(opts.Store),
		JoinRequests: securityalerts.JoinRequestsOf(registrations.New(opts.Store, api).Notifications),
		ApprovedJoin: securityalerts.ApprovedJoins(opts.Store),
		// Devices and join requests from before the first start with the
		// alerts are no news
		Since:  securityalerts.Started(ctx, opts.Store, time.Now()),
		Logger: s.deps.Log.Child("SecurityAlerts"),
		Lease:  lease(kit.LeaseSecurityAlerts),
		// a new device, and a join request that has waited an hour, are
		// security events for the integrations too
		Tell: func(ctx context.Context, tx *store.Tx, kind string, it securityalerts.Item, waited time.Duration) error {
			sec, ok := securityalerts.Security(kind, it, waited)
			if !ok {
				return nil
			}
			_, err := s.deps.Integrations.EmitSecurityIn(ctx, tx, sec)
			return err
		},
	})
	s.deps.Authn.OnFailureLimit(func(ctx context.Context, l authn.FailureLimit) {
		security.FailedSignIns(ctx, l)
		lockedOutEntry(ctx, s.deps.Audit, l)
	})
	s.jobs.Add("security alerts", security.Run)
	// What takes a memory to notice (package detections): the events go to
	// the integrations, the admins get them with the security alerts
	s.detections = detections.New(detections.Options{
		DB:   opts.Store,
		Emit: s.deps.Integrations.EmitSecurityIn,
		Alert: func(ctx context.Context, sec integrations.Security) {
			if err := security.Note(ctx, securityalerts.KindDetection, securityalerts.DetectionItem(sec)); err != nil {
				s.deps.Log.Child("SecurityAlerts").Warn(err.Error())
			}
		},
		Permissions: s.deps.Access.EffectivePermissions,
		Lease:       lease(kit.LeaseSecurityAlerts),
		Warn:        func(args ...any) { s.deps.Log.Child("SecurityAlerts").Warn(args...) },
	})
	s.deps.RoleChanged, s.deps.PermissionUsed = s.detections.RoleChanged, s.detections.PermissionUsed
	s.jobs.Add("security detections", s.detections.Run)
	// Once: the history of the chat of version 1 into its conversations
	if r, err := s.deps.Chat.ImportLegacy(ctx); err != nil {
		return nil, fmt.Errorf("chat: import the history of version 1: %w", err)
	} else if r != (chatstore.LegacyReport{}) {
		logging.Logf("console", "[Chat] moved the history of version 1: %d direct, %d in groups, %d to their computers, %d to old messages", r.Direct, r.Groups, r.Devices, r.Old)
	}

	s.tokens, err = admintoken.New(ctx, admintoken.Options{DB: opts.Store, Lease: lease(kit.LeaseAPITokenEnds)})
	if err != nil {
		return nil, fmt.Errorf("API tokens: %w", err)
	}
	s.tokenRefusals = newOnceAMinute()
	s.deps.AdminTokens = s.tokens
	// Tokens from before the full mark are marked once (#738)
	s.decideTokenFullness(ctx)
	// What a token made ends with it (admintoken/ends.go): the sessions
	// that run on its guest links end with the links, and the sweep ends
	// what expired and deleted tokens made, with an audit entry each
	s.tokens.OnEnd(func(_ context.Context, e *admintoken.Ending) {
		for _, id := range e.GuestLinks {
			s.deps.GuestAccess.Revoke(id)
		}
	})
	s.jobs.Add("API token ends", func(ctx context.Context) {
		s.tokens.Run(ctx, func(e *admintoken.Ending, err error) {
			if err != nil {
				logging.Logf("console", "WARN: ending what ended API tokens made: %v", err)
				return
			}
			var user int64
			if e.Token != nil {
				user = e.Token.UserID
			}
			// audit actions: api_token_expired api_token_revoked api_token_deleted
			if err := s.deps.Audit.Write(context.WithoutCancel(ctx), user, e.AuditAction(), e.AuditText(), ""); err != nil {
				logging.Logf("console", "WARN: audit of an API token's end: %v", err)
			}
		})
	})

	s.jobs.Add("registration tokens", func(ctx context.Context) { s.runRegistrationTokens(ctx, opts.Data) })

	s.jobs.Add("session cleanup", sessions.RunCleanup)
	s.deps.Sockets = ws.New(ws.Options{
		Session:       ws.SessionOf(sessions),
		Permission:    ws.PermissionOf(s.deps.Access),
		SectionAccess: ws.SectionAccessOf(s.deps.Access),
		Origins: ws.OriginPolicy{
			Allowed:      ws.ParseAllowedOrigins(getenv("WS_ALLOWED_ORIGINS")),
			AllowMissing: envvar.SwitchOr(getenv("ND_ALLOW_MISSING_ORIGIN"), false),
		},
		ClientIP:  cfg.TrustProxy.ClientIP,
		Secure:    func(r *http.Request) bool { return cfg.TrustProxy.Scheme(r) == "https" },
		SessionID: sessions.CookieSessionID,
	})
	// A session that ends takes its sockets along (A239)
	sessions.OnEnd(s.deps.Sockets.EndSessions)
	s.deps.StatusPush = statuspush.New(statuspush.Options{Events: api.Events, Cascade: s.deps.DeviceGroups.CascadePeerIDChange})
	s.jobs.Add("device status push", s.deps.StatusPush.Run)
	s.deps.Relay = ndrelay.New(ndrelay.Options{VerifyDevice: s.deps.Authn.VerifyDeviceWSAuth})
	s.jobs.Add("nd-relay session cleanup", s.deps.Relay.Run)
	s.deps.RemoteRelay = remoterelay.New(remoterelay.Options{
		VerifyDevice: s.deps.Authn.VerifyDeviceWSAuth,
		DB:           opts.Store,
		CanAccess:    s.deps.DeviceGroups.UserCanAccessDevice,
		FeaturesOff:  s.deps.Access.ClientFeaturesOff,
		// The block of a response action, as the API server answers it
		SessionsBlocked: sessionsBlockedBy(api),
	})
	// Server management. Relative paths and the console's folder are
	// CONSOLE_DIR, the old console's working directory. A
	// restart of this process's own service is its exit under a supervisor
	// (A30, spec updater-installers 4.6).
	s.deps.ServerMgmt = servermgmt.New(servermgmt.Options{
		Getenv: getenv, WorkDir: cfg.ConsoleDir,
		RestartSelf: func() bool {
			return s.deps.Restart.ExitLater(2*time.Second, "[SERVER-MGMT] Restarting after a restart of the server from server management...")
		},
	})
	// The rest of the old console's start sequence: the hourly clean-up,
	// the stale device sweep, LAN discovery and the mDNS announcement.
	s.authImport = authimport.FromEnv(getenv, cfg.DataDir)
	sweeps := housekeeping.New(housekeeping.Options{DB: opts.Store, StalePeers: s.deps.DeviceGroups.CleanupStaleOnlinePeers,
		StatusSyncInterval: getenv("STATUS_SYNC_INTERVAL"), HeartbeatStaleThreshold: getenv("HEARTBEAT_STALE_THRESHOLD"),
		IntegrationLease: lease(kit.LeaseRetention), StatusSyncLease: lease(kit.LeaseStalePeerSync)})
	s.jobs.Add("integration housekeeping", sweeps.RunIntegration)
	s.jobs.Add("online status sync", sweeps.RunStatusSync)
	// The jobs start after the listeners and announce the port and scheme
	// of the one that serves the console (listeners.go). A clustered
	// server announces nothing: a pod's own address is not where people
	// reach the installation.
	lan := discovery.FromEnv(getenv, discovery.Settings{PubKeyPath: cfg.PubKeyPath, APIPort: float64(cfg.APIPort), Version: cfg.Version})
	if !opts.Clustered {
		s.jobs.Add("LAN discovery", func(ctx context.Context) { discovery.NewLAN(s.announced(lan)).Run(ctx) })
	}
	// The old console announced itself over mDNS only where someone had
	// installed bonjour-service by hand; no installer or image did. So the
	// announcement runs only when PANEL_MDNS asks for it.
	if mdns := getenv("PANEL_MDNS"); mdns != "" && envvar.SwitchOr(mdns, true) && !opts.Clustered {
		s.jobs.Add("mDNS announcement", func(ctx context.Context) { discovery.NewMDNS(s.announced(lan)).Run(ctx) })
	}
	s.deps.Metrics = s.metricsSettings(opts.MetricsSettings)
	registerRoutes(s.deps, backups)
	s.registerMetrics(opts.Metrics, opts.MetricsAccess)
	registerSockets(s.deps, opts.SignalProof)
	s.newClientAPI()
	s.newDeviceAPI()
	s.impersonation = impersonation.New(s.deps)
	s.pipeline = s.buildPipeline()
	return s, nil
}

// accountName is the name of the account signed in on the request ctx
// belongs to, "" for none: the person the API server records as the
// creator or handler of what a call makes (goapi.WithActor).
func accountName(ctx context.Context) string {
	if s := session.FromContext(ctx); s != nil {
		if user := s.User(); user != nil {
			return user.Username
		}
	}
	return ""
}

// tokenName is the public id of the API token the request ctx belongs to
// came with, "" for a request without one: the API server records it on
// the credentials a call makes, so that they end with the token
// (goapi.WithToken).
func tokenName(ctx context.Context) string {
	if use := admintoken.FromContext(ctx); use != nil && use.Token != nil {
		return use.Token.ID
	}
	return ""
}

// userKey is the id of the signed-in account as the rate limiters key it.
func userKey(r *http.Request) string {
	if id := kit.UserID(r); id != 0 {
		return fmt.Sprint(id)
	}
	return ""
}

// Router is the table of the console's routes (step 18 of the pipeline).
func (s *Server) Router() *kit.Router { return s.router }

// Early is the table of the client and device API routes, which sit
// before the request language and the CSRF gate (steps 12 and 13).
func (s *Server) Early() *kit.Router { return s.early }

// RelayEnded is the relay's end of the relay session uuid: an unattended
// session the console vouched for gets its end in the audit log, with how
// long it ran.
func (s *Server) RelayEnded(uuid string) { s.deps.Unattended.End(uuid) }

// DevicePasswordEvent writes an audit entry of device passwords set from
// the console that the server's API made: what a device reported, a use
// to connect, a change a policy made. actor is the account's username, ""
// for the server itself.
func (s *Server) DevicePasswordEvent(actor, deviceID, action, details, ip string) {
	if s.deps.Audit == nil {
		return
	}
	ctx := context.Background()
	var user int64
	if actor != "" && s.deps.Authn != nil {
		if a, err := s.deps.Authn.UserByUsername(ctx, actor); err == nil && a != nil {
			user = a.ID.V
		}
	}
	if err := s.deps.Audit.Write(auditlog.ForDevice(ctx, deviceID), user, action, details, ip); err != nil {
		logging.Logf("console", "WARN: audit entry %s of device %s: %v", action, deviceID, err)
	}
}

// DeviceAuditEvent writes an audit entry the API server made about a
// device (api.SetResponseAudit), with the device and its organization.
func (s *Server) DeviceAuditEvent(actor, deviceID, action, details, ip string) {
	if s.deps.Audit == nil {
		return
	}
	ctx := context.Background()
	var user int64
	if actor != "" && s.deps.Authn != nil {
		if a, err := s.deps.Authn.UserByUsername(ctx, actor); err == nil && a != nil {
			user = a.ID.V
		}
	}
	if err := s.deps.Audit.ForDevice(deviceID).Write(ctx, user, action, details, ip); err != nil {
		logging.Logf("console", "WARN: audit entry %s of device %s: %v", action, deviceID, err)
	}
}

// DeviceAuditEnded writes an audit entry about a device that no account
// made (api.SetResponseEndAudit): a device's answer, an expiry.
func (s *Server) DeviceAuditEnded(deviceID, action, details string) {
	if s.deps.Audit == nil {
		return
	}
	if err := s.deps.Audit.ForDevice(deviceID).Write(context.Background(), 0, action, details, ""); err != nil {
		logging.Logf("console", "WARN: audit entry %s of device %s: %v", action, deviceID, err)
	}
}

// ApplyEnrollmentPresets gives a device that joined with an enrollment
// token the token's device field presets, for the fields without a value
// on the device (devicefields.Service.ApplyPresets), with one audit entry
// per value; a restricted field's entry doesn't hold the value. The API
// server calls it when it placed the device (api.SetEnrollmentPresets).
func (s *Server) ApplyEnrollmentPresets(tokenID int64, tokenName, deviceID, orgID string) {
	if s.deps.DeviceFields == nil {
		return
	}
	ctx := context.Background()
	changed, err := s.deps.DeviceFields.ApplyPresets(ctx, tokenID, deviceID, orgID)
	if err != nil {
		logging.Logf("console", "WARN: device field presets of enrollment token %d for device %s: %v", tokenID, deviceID, err)
		return
	}
	if s.deps.Audit == nil {
		return
	}
	for _, c := range changed {
		f := c.Field
		var details string
		if f.Restricted {
			details = fmt.Sprintf("Device field %q of device %s preset by enrollment token %d %q (restricted field, values not logged)", f.Key, deviceID, tokenID, tokenName)
		} else {
			details = fmt.Sprintf("Device field %q of device %s preset by enrollment token %d %q: %q", f.Key, deviceID, tokenID, tokenName, f.Text(c.New))
		}
		if err := s.deps.Audit.Write(auditlog.ForDevice(ctx, deviceID), 0, "device_field_value_changed", details, ""); err != nil {
			logging.Logf("console", "WARN: audit entry of a device field preset of device %s: %v", deviceID, err)
		}
	}
}

// Deps is what the route groups were registered with.
func (s *Server) Deps() *kit.Deps { return s.deps }

// Jobs is the registry of the console's background work.
func (s *Server) Jobs() *jobs.Registry { return s.jobs }

// ServeHTTP sends a request through the pipeline. An upgrade to a socket
// the console has (console/ws) goes to that socket, outside the pipeline
// (but for an impersonation, which opens only some, RefuseUpgrade),
// as Node's upgrade listener ran outside Express; any other upgrade
// passes the pipeline like a plain request. The routing report
// (routing.go), when switched on, answers before all of them, a request
// under ClientAPIPath goes to the client API (clientapipath.go), and the
// NeoDesk apps' calls that only the server's API answers go to it
// (deviceapi.go), and the clients' WebSocket connections to the ID server
// and the relay (clientsockets.go).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.serveOpenMetrics(w, r) {
		return
	}
	if s.cfg.DebugRouting && r.Method == http.MethodGet && r.URL.Path == routingPath {
		routingReport(w, r)
		return
	}
	if s.serveClientAPIPath(w, r) {
		return
	}
	if s.serveDeviceAPI(w, r) {
		return
	}
	if s.serveClientSocket(w, r) {
		return
	}
	if s.deps.Sockets.Serves(r) {
		// A browser that views the console as another account opens only
		// the sockets that push what the account may see
		if s.impersonation.RefuseUpgrade(w, r, s.deps.Sockets.PatternOf(r)) {
			return
		}
		s.deps.Sockets.ServeHTTP(w, r)
		return
	}
	s.pipeline.ServeHTTP(w, r)
}

// Start opens the listeners (listeners.go), starts the background jobs and
// serves until ctx ends or Stop is called.
//
// Before it listens it imports the old console's auth.db when there is
// one that was never imported (package authimport), loads the branding
// settings into their cache and looks after the first account (see
// authn.Service.EnsureDefaultAdmin). On a new install it then opens the
// setup guide for that account; an install whose accounts came from
// auth.db is not new.
func (s *Server) Start(ctx context.Context) error {
	if err := s.firstSteps(ctx); err != nil {
		return err
	}
	err := s.openListeners(ctx)
	if err == nil {
		err = s.startClientAPI(ctx)
	}
	if err != nil {
		s.closeListeners()
		s.net.addr = ""
		if s.cfg.PortUnset && binderr.Taken(err) {
			return fmt.Errorf("%w: %w", ErrDefaultPortTaken, err)
		}
		return err
	}
	s.jobs.Start(ctx)
	logging.Logf("console", "listening on %s, %d routes", s.net.addr, len(s.early.Routes())+len(s.router.Routes()))
	return nil
}

// firstSteps are the steps of Start before it listens: the auth.db import,
// the branding, the first account and the setup guide. Instances that
// start together take turns (store.DB.LockInstallation), so only one
// imports and makes the first account.
func (s *Server) firstSteps(ctx context.Context) error {
	unlock, err := s.deps.Store.LockInstallation(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	imported, err := authimport.Run(ctx, s.deps.Store, s.authImport)
	if err != nil {
		return fmt.Errorf("auth.db import: %w", err)
	}
	s.deps.Branding.LoadBranding(ctx)
	if _, err := s.deps.Authn.EnsureDefaultAdmin(ctx); err != nil {
		return fmt.Errorf("first account: %w", err)
	}
	if imported == nil {
		if err := s.deps.SetupGuide.Begin(ctx); err != nil {
			logging.Logf("console", "WARN: the setup guide could not be opened for the first admin: %v", err)
		}
	}
	return nil
}

// ErrDefaultPortTaken is the error of Start when CONSOLE_PORT is not set
// and a port of the console is taken: the server then runs without its
// console (DECISIONS A62), as an install whose older console still holds
// the port needs.
var ErrDefaultPortTaken = errors.New("a port of the console is taken and CONSOLE_PORT is not set")

// Addr is the address the server listens on, once started.
func (s *Server) Addr() string {
	return s.net.addr
}

// Stop closes the listeners, gives open requests ten seconds to finish,
// ends the open websockets and the background jobs and waits for the
// profile picture syncs that sign-ins started. When it returns, nothing
// the server started is still running.
func (s *Server) Stop() {
	s.closeListeners()
	s.deps.Sockets.Close()
	s.jobs.Stop()
	s.deps.Avatars.Wait()
}

// readSetting reads one row of the console's settings table, for the
// updater's backup retention (db.getSetting). A NULL value counts as no
// row.
func readSetting(db *store.DB) func(ctx context.Context, key string) (string, bool, error) {
	return func(ctx context.Context, key string) (string, bool, error) {
		if db == nil {
			return "", false, nil
		}
		rows, err := db.Query(ctx, "SELECT value FROM settings WHERE key = ?", key)
		if err != nil {
			return "", false, fmt.Errorf("read setting %s: %w", key, err)
		}
		defer rows.Close()
		if !rows.Next() {
			return "", false, rows.Err()
		}
		var value sql.NullString
		if err := rows.Scan(&value); err != nil {
			return "", false, fmt.Errorf("read setting %s: %w", key, err)
		}
		return value.String, value.Valid, rows.Err()
	}
}

// kvOrMemory is the cluster's key-value store, or one in this process for
// a console that runs alone: the routes share one, so what one keeps
// (a SAML sign-in's request, a test result) another finds.
func kvOrMemory(kv cluster.KV) cluster.KV {
	if kv == nil {
		return cluster.NewMemKV()
	}
	return kv
}

// customRoleStore is the server's database as the keeper of the custom
// roles, nil when the role store is none (a test without the database).
func customRoleStore(roles access.OverrideStore) db.CustomRoleStore {
	if store, ok := roles.(db.CustomRoleStore); ok {
		return store
	}
	return nil
}

// hasHeadless reports whether one of the devices runs NeoDesk Headless.
func hasHeadless(devices []*goapi.Object) bool {
	return slices.ContainsFunc(devices, func(device *goapi.Object) bool { return device.Str("device_type") == "neodesk-headless" })
}
