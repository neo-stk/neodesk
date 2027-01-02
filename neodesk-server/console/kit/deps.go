package kit

import (
	"context"
	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/mailintake"
	"github.com/neo-stk/neodesk/neodesk-server/console/recordings"
	"github.com/neo-stk/neodesk/neodesk-server/console/ticketsync"
	"github.com/neo-stk/neodesk/neodesk-server/console/wazuh"
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/addressbooks"
	"github.com/neo-stk/neodesk/neodesk-server/clientaudit"
	"github.com/neo-stk/neodesk/neodesk-server/cluster"
	"github.com/neo-stk/neodesk/neodesk-server/db"

	"github.com/neo-stk/neodesk/neodesk-server/console/access"
	"github.com/neo-stk/neodesk/neodesk-server/console/admintoken"
	"github.com/neo-stk/neodesk/neodesk-server/console/alerts"
	"github.com/neo-stk/neodesk/neodesk-server/console/allowfrom"
	"github.com/neo-stk/neodesk/neodesk-server/console/auditlog"
	"github.com/neo-stk/neodesk/neodesk-server/console/authn"
	"github.com/neo-stk/neodesk/neodesk-server/console/avatars"
	"github.com/neo-stk/neodesk/neodesk-server/console/branding"
	"github.com/neo-stk/neodesk/neodesk-server/console/chatstore"
	"github.com/neo-stk/neodesk/neodesk-server/console/clientrelease"
	"github.com/neo-stk/neodesk/neodesk-server/console/companionupdates"
	"github.com/neo-stk/neodesk/neodesk-server/console/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/csrf"
	"github.com/neo-stk/neodesk/neodesk-server/console/devicefields"
	"github.com/neo-stk/neodesk/neodesk-server/console/devicegroups"
	"github.com/neo-stk/neodesk/neodesk-server/console/filetransfer"
	"github.com/neo-stk/neodesk/neodesk-server/console/generator"
	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/guestaccess"
	"github.com/neo-stk/neodesk/neodesk-server/console/i18n"
	"github.com/neo-stk/neodesk/neodesk-server/console/limits"
	"github.com/neo-stk/neodesk/neodesk-server/console/mail"
	"github.com/neo-stk/neodesk/neodesk-server/console/maintenance"
	"github.com/neo-stk/neodesk/neodesk-server/console/ndrelay"
	"github.com/neo-stk/neodesk/neodesk-server/console/onboard"
	"github.com/neo-stk/neodesk/neodesk-server/console/remoterelay"
	"github.com/neo-stk/neodesk/neodesk-server/console/restart"
	"github.com/neo-stk/neodesk/neodesk-server/console/restartnotices"
	"github.com/neo-stk/neodesk/neodesk-server/console/serverinfo"
	"github.com/neo-stk/neodesk/neodesk-server/console/servermgmt"
	"github.com/neo-stk/neodesk/neodesk-server/console/session"
	"github.com/neo-stk/neodesk/neodesk-server/console/setupguide"
	"github.com/neo-stk/neodesk/neodesk-server/console/sitedata"
	"github.com/neo-stk/neodesk/neodesk-server/console/statuspush"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/updater"
	"github.com/neo-stk/neodesk/neodesk-server/console/webui"
	"github.com/neo-stk/neodesk/neodesk-server/console/ws"
	"github.com/neo-stk/neodesk/neodesk-server/crypto/signedanswer"
)

// Jobs is where a group adds background work that runs for as long as
// the console does (package console/jobs). run must return when its
// context ends.
type Jobs interface {
	Add(name string, run func(ctx context.Context))
}

// Deps is what a route group gets in Register: the two route tables, the
// console's services, and the guards as methods (see guards.go).
type Deps struct {
	// Router is the table of the console's routes (step 18 of the
	// pipeline): behind the session, the panel access guard, the rate
	// limiters, the request language, the CSRF gate and the JSON
	// content-type rule.
	Router *Router
	// Early is the table of the RustDesk client API and the device API
	// under /api/nd (steps 12 and 13): behind the session, the guard and
	// the limiters, but before the request language and the CSRF gate. Its
	// answers are never compressed. A handler there that calls PassOn
	// leaves the request to Router.
	Early *Router

	// Config is the console's configuration.
	Config *config.Config
	// Store is the console's database.
	Store *store.DB
	// Chat is the chat's conversations, read marks, edits, reactions and
	// canned replies, on Store (A242).
	Chat *chatstore.Store
	// Sessions is the session manager (sign-in, sign-out, session list).
	Sessions *session.Manager
	// Network is the console network restriction: the addresses that may
	// sign in to the console (Settings, Sign-in, CONSOLE_ALLOW_FROM). nil
	// lets everyone in.
	Network *allowfrom.Service
	// Authn is the sign-in service: passwords, the second factor, lockouts,
	// access tokens and device tokens (services/authService.js).
	Authn *authn.Service
	// CSRF hands out and checks CSRF tokens. The pipeline already checks
	// every write that reaches Router.
	CSRF *csrf.Protector
	// Access decides permissions, panel access and device scope.
	Access *access.Service
	// PermissionUsed and RoleChanged tell the security detections of a
	// change an account made through a route that asks for one of
	// permissions, and of a changed role (package detections); nil tells
	// nobody.
	PermissionUsed func(ctx context.Context, userID int64, permissions []string)
	RoleChanged    func(ctx context.Context, userID int64, username, from, to string)
	// CustomRoles keeps the custom roles in the server's database. nil
	// (a test without one) answers the custom role routes with 503.
	CustomRoles db.CustomRoleStore
	// Limits holds the rate limiters: d.Limits.Upload.Middleware goes on
	// a route like uploadLimiter did.
	Limits *limits.Set
	// I18n holds the languages (I18n.Bundle) and the language routes.
	I18n *i18n.Handlers
	// WebUI serves the web app and its error pages.
	WebUI *webui.Host
	// GoAPI is the client for the API server in this process
	// (services/neodeskApi.js).
	GoAPI *goapi.Client
	// ServerInfo answers how clients reach this server: the keys, the
	// addresses, the client configuration (services/keyService.js,
	// services/clientConfigHost.js and the services next to them).
	ServerInfo *serverinfo.Service
	// Avatars keeps the profile pictures of console users
	// (services/avatarService.js, lib/avatarImage.js).
	Avatars *avatars.Service
	// GuestAccess reads and checks the tokens of guest access links
	// (middleware/guestAccess.js).
	GuestAccess *guestaccess.Service
	// FileTransfer keeps the file transfers between the console and
	// devices (services/fileTransferService.js).
	FileTransfer *filetransfer.Service
	// Restart collects the saved settings that need a restart of the
	// server and runs that restart (services/restartCoordinator.js).
	Restart *restart.Service
	// DeviceGroups holds folders, device groups and user groups and
	// answers which devices an account may see (services/deviceGroupService.js
	// with its dbAdapter methods).
	DeviceGroups *devicegroups.Service
	// Backend is the device layer: the API server's devices with what the
	// console's tables add to them (services/serverBackend.js).
	Backend *goapi.Backend
	// Branding is the console's own look: the appearance settings, the
	// stylesheet made from them, profiles, themes and fonts
	// (services/brandingService.js, fontService.js). Its cache is what
	// every route reads; the writes reload it.
	Branding *branding.Service
	// ServesHTTPS reports whether the apps can reach this server over HTTPS:
	// the console has a certificate, or its public address is https. nil in
	// tests that mount one group.
	ServesHTTPS func() bool

	// Mail is the mail service: the SMTP settings, the alert and help
	// request mails, the log of notifications sent
	// (services/emailService.js, lib/smtpSettingsHandlers.js).
	Mail *mail.Service
	// Alerts is the alert rules engine (services/alertRulesEngine.js).
	Alerts *alerts.Engine
	// Maintenance holds the alerts of devices in maintenance windows back
	// (package console/maintenance).
	Maintenance *maintenance.Service
	// Generator is the NeoDesk Companion generator: bundles, the template
	// module, the client builder and the build queue
	// (services/agentBundleService.js, supportGeneratorModule.js,
	// clientBuilderService.js, clientTemplateWorker.js).
	Generator *generator.Service
	// CompanionUpdates gives installed Companions their updates: the
	// automatic release import, the heartbeat's answer and the update
	// files (package console/companionupdates).
	CompanionUpdates *companionupdates.Service
	// Updater installs release binaries, keeps the update backups and
	// reports what the install can do (services/updateService.js,
	// lib/managementCapabilities.js).
	Updater *updater.Service
	// Audit writes the audit log. LogAction is the usual way to it.
	Audit *auditlog.Log
	// Unattended holds the unattended sessions the server vouched for
	// until the relay ends them (Server.RelayEnded writes their end).
	Unattended *onboard.UnattendedBook
	// Log is the console's logger; a group takes d.Log.Child("TICKETS").
	Log *Logger
	// Jobs takes background work that stops with the console.
	Jobs Jobs
	// Leases says which of the once-per-installation jobs this instance
	// runs (leases.go); a job asks d.Held before each run. nil runs them
	// all, as a lone console does.
	Leases Leases
	// Clustered is set when the console shares its installation with
	// other instances (VALKEY_URL).
	Clustered bool
	// KV is the store of short-lived values the instances of the
	// installation share: the route groups keep their pending second
	// steps and used nonces there, so a flow can finish on another
	// instance. nil when the console runs alone: each group then keeps
	// its own in memory.
	KV cluster.KV
	// AuditNonces is the memory of the devices' session reports taken, the
	// API server's own (api.Server.AuditNonces), so a retry that reaches
	// the other listener isn't stored twice. nil keeps one of its own.
	AuditNonces *clientaudit.Nonces
	// Sockets is the registry of the console's websockets: a service adds
	// a socket path with d.Sockets.Handle (package console/ws). An upgrade
	// to a path nobody registered passes the request pipeline like a plain
	// request and ends in its 404.
	Sockets *ws.Registry
	// StatusPush pushes device status and panel events to the browsers
	// (services/deviceStatusPush.js); d.StatusPush.PublishPanelEvent is
	// publishPanelEvent.
	StatusPush *statuspush.Service
	// Relay is the agents' signal and relay sockets (services/bdRelay.js);
	// d.Relay.RequestFromDevice asks a connected agent for something.
	Relay *ndrelay.Service
	// RemoteRelay is the remote desktop relay between agents and viewers
	// (services/remoteRelay.js): its sessions and the agents' single-use
	// tokens.
	RemoteRelay *remoterelay.Service
	// ServerMgmt is the server management: the machine's resources (also
	// read by the server attestation), the file browser and the system
	// services (services/serverManagement.js).
	ServerMgmt *servermgmt.Service
	// AdminTokens keeps the API tokens for scripts and the command line;
	// admintoken.FromRequest(r) is the token a request came with.
	AdminTokens *admintoken.Service
	// SetupGuide is the first-install guide on the overview: who sees it
	// and which of its steps the server sees done.
	SetupGuide *setupguide.Service
	// Sites is the server's sites and relay nodes (package sitedata); nil
	// for a console without the server's database.
	Sites *sitedata.Service
	// SignOnWaiting returns the accounts that need an email address before
	// they can sign in with single sign-on (db.SignOnWaiting); nil for a
	// console without the server's database.
	SignOnWaiting func() ([]*db.User, error)
	// AddressBooks is the server's shared address books (package
	// addressbooks); nil for a console without the server's database.
	AddressBooks *addressbooks.Service
	// Metrics are the server's Prometheus metrics settings, for the
	// settings page to show; nil when the server handed the console none.
	Metrics *MetricsSettings
	// Recordings keeps the recordings of remote sessions on the server
	// (package recordings); nil for a console started without them.
	Recordings *recordings.Service
	// TokenRefusals counts the device tokens RequireDeviceToken refuses;
	// nil counts none.
	TokenRefusals *TokenRefusals
	// RateRefusals logs and counts the requests the rate limits refuse;
	// nil logs none.
	RateRefusals *RateRefusals
	// Integrations is the event core of the outgoing integrations:
	// Emit queues an event for webhooks, notification channels and the
	// other connectors. A nil service drops events.
	Integrations *integrations.Service
	// RestartNotices tells the person who restarted a device from a
	// remote session when it is back online.
	RestartNotices *restartnotices.Service
	// ClientSession reads a sign-in token of the server's API, which a
	// desktop app holds that signed in on the client API port in proxy
	// mode: the account's name and role, ok false for a token that is not
	// a live one. nil for a console without the server's API in its
	// process.
	ClientSession func(token string) (username, role string, ok bool)
	// SignAnswer signs an answer to a device with the server's
	// key and gives the time it signed, in milliseconds (SignedAnswer). nil
	// for a console without the server's API in its process.
	SignAnswer func(a signedanswer.Answer) (signature []byte, at uint64)
	// SealsRuleReads reports whether the server takes the service channel, so
	// a signed rule answer may carry the "seals_rule_reads" word (telemetry2
	// service channel, api.Server.SealsRuleReads). nil or false adds nothing.
	SealsRuleReads func() bool
	// TakesRecordingUpload reports whether an upload of a recording with the
	// token of a device may count as the device's
	// (api.Server.TakesRecordingUpload). nil takes every one.
	TakesRecordingUpload func(r *http.Request, deviceID string) (bool, error)
	// MailIntake reads mailboxes into tickets and mails the people who
	// wrote in (package mailintake); nil for a console without it.
	MailIntake *mailintake.Service
	// TicketSync synchronizes NeoDesk tickets with external ticket systems
	// (package ticketsync); nil for a console without it.
	TicketSync *ticketsync.Service
	// Wazuh keeps the connections to Wazuh servers and makes their
	// clients (package wazuh); nil for a console without it.
	Wazuh *wazuh.Service

	// Releases is the cache of NeoDesk's client releases (Desktop,
	// Companion, Headless): the newest version, and the packages the
	// server hands out. The onboard route shares this one instance. nil
	// when the console runs without it.
	Releases *clientrelease.Service
	// DeviceFields keeps the fields admins define for devices and their
	// values.
	DeviceFields *devicefields.Service
	// ResetAttestationCache clears the server attestation badge cache
	// after a restore replaces settings (#1082).
	ResetAttestationCache func()
}

// At returns the same Deps with both route tables mounted at prefix, for
// a group that the old console mounted there:
//
//	inventory.Register(d.At("/api/inventory"))
//	inventory.Register(d.At("/api/nd"))
//
// The group writes its patterns below the mount ("/", "/{id}").
func (d *Deps) At(prefix string) *Deps {
	mounted := *d
	if d.Router != nil {
		mounted.Router = d.Router.Mount(prefix)
	}
	if d.Early != nil {
		mounted.Early = d.Early.Mount(prefix)
	}
	return &mounted
}

// Bundle is the server's language files, nil without them.
func (d *Deps) Bundle() *i18n.Bundle {
	if d.I18n == nil {
		return nil
	}
	return d.I18n.Bundle
}

// LogAction writes an audit log entry for the signed-in account and the
// client's address: db.logAction(req.session.userId, action, details,
// req.ip). Most routes ignore the error, some answer 500 on it; the old
// route says which.
//
// While an admin views the console as another account (impersonation),
// the entry is the admin's (ActorID) and is about the account viewed.
func (d *Deps) LogAction(r *http.Request, action, details string) error {
	if actor := ActorID(r); actor != UserID(r) {
		return d.Audit.WriteAbout(r.Context(), actor, UserID(r), action, details, ClientIP(r))
	}
	return d.Audit.Write(r.Context(), UserID(r), action, details, ClientIP(r))
}

// Note is LogAction for a route that is done whether or not the entry can
// be written: a failure is logged.
func (d *Deps) Note(r *http.Request, log *Logger, action, details string) {
	if err := d.LogAction(r, action, details); err != nil {
		log.Error("Audit entry "+action+" failed:", err)
	}
}

// SMTPAnswer sends an answer of the mail service to one of the SMTP
// routes, with the log line and the audit entry it asks for.
func (d *Deps) SMTPAnswer(w http.ResponseWriter, r *http.Request, a mail.Answer) {
	if a.LogError != "" {
		d.Log.Child("Settings").Error(a.LogError)
	}
	if a.Audit != nil {
		// A failure to write the audit entry does not change the answer
		_ = d.LogAction(r, a.Audit.Action, a.Audit.Details)
	}
	JSON(w, r, a.Status, a.Body)
}

// ForDevice is r for the audit entry of an action on one device: the entry
// names it, so the accounts that see the device see the entry (AuditView).
// An action on several devices is logged without one.
func ForDevice(r *http.Request, deviceID string) *http.Request {
	return r.WithContext(auditlog.ForDevice(r.Context(), deviceID))
}

// LogAccountAction is LogAction for an action about another account (or
// the account's own): the entry names target as the account it is about,
// so the account's history and its user page find it. The entry is the
// account's that acts (ActorID).
func (d *Deps) LogAccountAction(r *http.Request, target int64, action, details string) error {
	return d.Audit.WriteAbout(r.Context(), ActorID(r), target, action, details, ClientIP(r))
}
