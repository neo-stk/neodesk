package kit

// Leases decides which instance runs the console's once-per-installation
// jobs when several instances share one database (cluster.Leases is one).
// A job asks Held before each run and skips the run when it is false.
type Leases interface {
	Held(name string) bool
}

// The leases of the console's jobs. The server's own are in the main
// package (leasenames.go).
const (
	// LeaseAlertSweep: the alert rules' sweep every minute (alerts.Engine.Run)
	LeaseAlertSweep = "alert-sweep"
	// LeaseDateFieldAlerts: the daily check of the alert rules that watch
	// a date field (alerts.Engine.RunDateFields)
	LeaseDateFieldAlerts = "date-field-alerts"
	// LeaseSecurityAlerts: the security alerts' sweep every minute
	// (securityalerts.Service.Run)
	LeaseSecurityAlerts = "security-alerts"
	// LeaseChatWaitMail: the mails about people waiting in the chat
	LeaseChatWaitMail = "chat-wait-mail"
	// LeaseHelpRequestMail: the mail for each help request event
	LeaseHelpRequestMail = "help-request-mail"
	// LeaseAPITokenEnds: the end of what expired and deleted API tokens
	// made (admintoken.Service.Run)
	LeaseAPITokenEnds = "api-token-ends"
	// LeasePanelSessionCleanup: the delete of expired console sessions
	LeasePanelSessionCleanup = "panel-session-cleanup"
	// LeaseRetention: the hourly retention clean-up of the console's tables
	// (housekeeping.Jobs.RunIntegration)
	LeaseRetention = "retention"
	// LeaseStalePeerSync: setting stale devices offline
	// (housekeeping.Jobs.RunStatusSync)
	LeaseStalePeerSync = "stale-peer-sync"
	// LeaseSignInHousekeeping: the delete of ended access tokens and old
	// sign-in attempts
	LeaseSignInHousekeeping = "sign-in-housekeeping"
	// LeaseOnboardSweep: the quick support sweep: ending sessions,
	// removing their temporary devices, pruning old records and codes
	LeaseOnboardSweep = "onboard-sweep"
	// LeaseAccountLifeCycle: end dates, expiry notices and the rule for
	// inactive accounts
	LeaseAccountLifeCycle = "account-life-cycle"
	// LeaseApprovedNames: giving approved computers their name and tags
	// once they appear (routes/registration)
	LeaseApprovedNames = "approved-names"
	// LeaseScheduledBackups: the scheduled backup
	LeaseScheduledBackups = "scheduled-backups"
	// LeaseNetworkMonitor: the network monitor's polls
	LeaseNetworkMonitor = "network-monitor"
	// LeaseRecordingsSweep: ending recordings whose upload stopped and
	// deleting the ones past their retention (routes/recordings)
	LeaseRecordingsSweep = "recordings-sweep"
	// LeaseReportSchedules: mailing the saved reports whose schedule is due
	// (routes/reports)
	LeaseReportSchedules = "report-schedules"
	// LeaseMailIntake: reading the mailboxes of the mail intake
	// (mailintake.Service.Run)
	LeaseMailIntake = "mail-intake"
	// LeaseTicketSync: polling external ticket systems (ticketsync.Service.Run)
	LeaseTicketSync = "ticket-sync"
	// LeaseWazuhOrganizations: marking and, after a day, deleting the
	// Wazuh connections of deleted organizations (wazuh.Service.Run)
	LeaseWazuhOrganizations = "wazuh-organizations"
	// LeaseWazuhFile owns writes to the Wazuh agent's event file.
	LeaseWazuhFile = "wazuh-file"
	// LeaseWazuhLoopback schedules the hourly heartbeat on enabled targets.
	LeaseWazuhLoopback = "wazuh-loopback"
	// LeaseWazuhSync: reading Wazuh's agents into NeoDesk and linking
	// them to devices (wazuh.Service.RunAgentSync); later the alerts
	LeaseWazuhSync = "wazuh-sync"
	// LeaseWazuhRollout: the agent rollouts' runs, which queue agent jobs
	// (wazuh.Service.RunRollouts)
	LeaseWazuhRollout = "wazuh-rollout"
	// LeaseCompanionImport: the automatic import of new Companion releases
	// and the rebuild of embedded profiles it starts (companionupdates)
	LeaseCompanionImport = "companion-import"
	// LeaseAuditForward: turning new audit entries into integration
	// events, in the order of the audit log's chain
	// (integrations.Service.RunAuditFeed)
	LeaseAuditForward = "audit-forward"
	// LeaseSessionEvents: turning the starts and ends of remote sessions
	// into integration events (integrations.Service.RunSessionFeed)
	LeaseSessionEvents = "session-events"
)

// Held reports whether this instance runs the job of the lease name now.
// Without a lease set (a lone console, and tests) it runs every job.
func (d *Deps) Held(name string) bool {
	if d == nil || d.Leases == nil {
		return true
	}
	return d.Leases.Held(name)
}

// LeaseFunc is Held for one name, for a service that takes a func() bool.
func (d *Deps) LeaseFunc(name string) func() bool {
	return func() bool { return d.Held(name) }
}
