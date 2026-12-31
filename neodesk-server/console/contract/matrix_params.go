package contract

// MissingID is the placeholder for a path parameter, and for a variable of
// a case that was not captured: an ID nothing in a seeded install has.
const MissingID = "999999999"

// matrixParams holds the placeholder for a parameter by its name, where
// MissingID would not fit what the route expects. Like MissingID, these
// name nothing that exists.
var matrixParams = map[string]string{
	// A wildcard: the rest of the path.
	"*": "contract-missing",
}

// matrixRouteParams holds placeholders for single routes, by route ID and
// parameter name. Only GET routes are listed with things that exist (the
// seeded devices are 900100001 to 900100020): a write with a real ID would
// change or delete what later requests read.
var matrixRouteParams = map[string]map[string]string{}

// matrixPaths holds the whole path to send for routes whose path is not one
// FillPath can fill (a regular expression), by route ID.
var matrixPaths = map[string]string{}

// matrixQueries holds a query string for GET routes that answer in an order
// that changes from minute to minute without one, by route ID.
var matrixQueries = map[string]string{
	// The default order is by last contact, newest first, and the seeded
	// devices report in every few seconds.
	"GET /api/devices (2)": "sort_by=id&sort_order=asc",
}

// matrixHeaders holds request headers for single matrix requests, by
// matrix entry ID. They replace the suite's default headers of that name.
var matrixHeaders = map[string]map[string]string{
	// The snapshot lists the machine's disks, network addresses and
	// processor, and its history grows with every call. Whether the answer
	// is past the size from which the console compresses depends on the
	// machine, so it is asked for uncompressed.
	"GET /api/server-management/resources": {"Accept-Encoding": "identity"},
}

// matrixVolatile and matrixVolatileHeaders mark by hand what two recordings
// cannot find out: paths of a route's answer that are volatile although two
// recordings may agree on them, and headers that only have to be present.
// A path that starts with "~" is free in format too. By matrix entry ID.
var (
	matrixVolatile = map[string][]string{
		// Each role's permissions come in another order on every call:
		// the same permissions, compared in any order.
		"GET /api/panel/roles": {AnyOrder + "data.roles[*].permissions"},
		// What the machine the console runs on looks like right now: its
		// processes, disks, processor, memory and network.
		"GET /api/system/info": {
			"disks[#]", "processes[#]",
			"node.heap_total_bytes", "node.heap_used_bytes", "node.rss_bytes", "node.uptime_seconds", "node.pid",
		},
		"GET /api/database/stats":  DatabaseStats,
		"GET /api/logs/recent":     {"lines"},
		"GET /api/panel/languages": LanguageOverview,
		"GET /api/server-management/resources": {
			"~snapshot.arch", "snapshot.cpu_count", "~snapshot.cpu_model", "~snapshot.release", "~snapshot.platform",
			"snapshot.mem.total_bytes", "snapshot.mem.free_bytes", "snapshot.mem.used_bytes", "snapshot.mem.used_percent",
			"snapshot.swap.free_bytes", "snapshot.swap.total_bytes", "snapshot.swap.used_bytes",
			"snapshot.cpu_percent", "snapshot.load", "snapshot.uptime_seconds", "snapshot.node_uptime_seconds", "%snapshot.at",
			"snapshot.disks[#]", "snapshot.network[#]", "snapshot.history[#]",
			// The size and file system of the machine's disks
			"snapshot.disks[*].size_bytes", "~snapshot.disks[*].mount", "~snapshot.disks[*].fstype",
			// The runtime of the console that answers: Node's version, Go's
			// in the Go console (spec updater-installers 4.6).
			"~snapshot.node_version",
		},
		// Process numbers and how long the servers have been up. Two
		// recordings can agree on these by chance. node_version as above.
		"GET /api/server-management/info":  {"pid", "server.uptime_seconds", "~node_version"},
		"GET /api/settings/restart-status": {"data.uptime_seconds"},
		"GET /api/server/status":           {"data.uptime_seconds"},
		// What the last look at a public time server found.
		"GET /api/panel/billing/timesync/status": {"stratum", "offset_ms", "%last_check_at"},
		// The month the contracts bill now, as the cases mark it
		"GET /api/panel/billing/contracts": {"contracts[*].current_period_ym"},
		// The sessions and help requests of the last 14 days. The seed dates
		// its history back from the moment it runs and follows working
		// hours, so how many fall into the window changes with the hour.
		"GET /api/reports/trends": {"data.sessions[#]", "data.help[#]"},
		// The same for the activity the seed spreads over working hours:
		// which devices have summaries, and their numbers, change with the
		// hour, and so does the saved report made from them.
		"GET /api/activity":      {"~summaries", "total"},
		"GET /api/reports/saved": {"~[*]"},
		// One entry holds the size of the backup the matrix downloads
		// ("0.33 MB"), which changes with the instance.
		"GET /api/settings/audit": {"~data[*].details"},
		// How long the Go server has been up, as Go prints a duration:
		// "51.3s", "1m3.2s", "1h0m5s". nodeVersion names the runtime of
		// the console that answers: Node's version, Go's in the Go console.
		"GET /api/stats":         {"~data.hbbs.uptime_seconds"},
		"GET /api/settings/info": {"~data.go_server.uptime_seconds", "data.server.uptime_seconds", "data.server.heap_used_bytes", "~data.app.node_version"},
		// DECISIONS A29: updates install release binaries, so the Go toolchain
		// facts describe no toolchain; the install has one service, a
		// restart is the exit under a supervisor, and an update needs the
		// binary's folder instead of Node and npm.
		"GET /api/settings/updates/server-info": {
			"~data.go_version", "~data.go_version_number", "~data.go_path", "~data.go_minimum_version",
			"data.can_install_go", "data.source_present", "~data.build_method",
		},
		"GET /api/settings/management/capabilities": {
			"data.services", "data.groups.update", "~data.groups.restart.checks[0].error", "~data.checks[7].error", "data.checks[9]",
		},
	}

	matrixVolatileHeaders = map[string][]string{
		// The file name holds the time of the backup.
		"GET /api/settings/backup": {"content-disposition"},
		// The file name holds the day of the export.
		"GET /api/panel/billing/reports/export": {"content-disposition"},
		// The revision is the time the branding was last saved, in base 36.
		"GET /css/branding.css": {"x-branding-revision"},
	}
)

// matrixHeads are the GET routes the matrix also sends as HEAD, by route
// ID. The list is a sample, since every HEAD is answered the same way: the
// status and headers of the GET without its body. It names its routes, so
// that adding or removing a route moves no other route's HEAD request.
var matrixHeads = map[string]bool{
	"GET /api/ab":                                               true,
	"GET /api/activity":                                         true,
	"GET /api/audit/file":                                       true,
	"GET /api/automation/alerts":                                true,
	"GET /api/cdap-studio/flows":                                true,
	"GET /api/cdap/devices/:id/manifest":                        true,
	"GET /api/companion-releases/source":                        true,
	"GET /api/d/:publicId/download/:platform/:arch/:format":     true,
	"GET /api/device-groups":                                    true,
	"GET /api/devices/:id/access-policy":                        true,
	"GET /api/devices/:id/services":                             true,
	"GET /api/enrollment/history":                               true,
	"GET /api/files/transfers":                                  true,
	"GET /api/generator/config":                                 true,
	"GET /api/guest/access-links/peers":                         true,
	"GET /api/keys/public/download":                             true,
	"GET /api/logs/recent":                                      true,
	"GET /api/mesh/download.msh":                                true,
	"GET /api/mesh/status":                                      true,
	"GET /api/nd/api/help/requests":                             true,
	"GET /api/nd/api/panel/attestation/:deviceId":               true,
	"GET /api/nd/api/panel/fleet/resources/:orgId":              true,
	"GET /api/nd/api/panel/fleet/workflows/:workflowId/history": true,
	"GET /api/nd/api/panel/resource-control/policies/:deviceId": true,
	"GET /api/nd/api/panel/scaling/relays":                      true,
	"GET /api/nd/dlp-policies":                                  true,
	"GET /api/nd/help-requests":                                 true,
	"GET /api/nd/inventory/:id":                                 true,
	"GET /api/nd/operator-info":                                 true,
	"GET /api/nd/operator/sessions":                             true,
	"GET /api/nd/policies/:id":                                  true,
	"GET /api/network/targets/:id/history":                      true,
	"GET /api/panel/attestation/:deviceId":                      true,
	"GET /api/panel/billing/clock/settings":                     true,
	"GET /api/panel/billing/packages/:id/preview":               true,
	"GET /api/panel/commercialization/smtp-status":              true,
	"GET /api/panel/fleet/tasks/:taskId":                        true,
	"GET /api/panel/org/:id/devices":                            true,
	"GET /api/panel/pairing/codes":                              true,
	"GET /api/panel/role-permissions":                           true,
	"GET /api/panel/scaling/relays":                             true,
	"GET /api/panel/security-audit/hardening":                   true,
	"GET /api/peer-key/:id":                                     true,
	"GET /api/registrations/enrollment-ui":                      true,
	"GET /api/remote-targets":                                   true,
	"GET /api/remote/sessions":                                  true,
	"GET /api/reports/saved/:id":                                true,
	"GET /api/server-management/files":                          true,
	"GET /api/settings/advanced/files/:id":                      true,
	"GET /api/settings/backup/schedule":                         true,
	"GET /api/settings/branding/profiles":                       true,
	"GET /api/settings/fonts":                                   true,
	"GET /api/settings/oidc":                                    true,
	"GET /api/settings/passkeys":                                true,
	"GET /api/settings/saml":                                    true,
	"GET /api/settings/updates/backups":                         true,
	"GET /api/strategies":                                       true,
	"GET /api/tenants/:id/stats":                                true,
	`GET /api/tickets/attachments/:aid(\d+)`:                    true,
	"GET /api/ui-shell":                                         true,
	"GET /app":                                                  true,
	"GET /branding/favicon.svg":                                 true,
	"GET /console-boot.js":                                      true,
	"GET /scim/v2/Schemas":                                      true,
}
