package db

import (
	"context"
	"database/sql"
	"time"

	"github.com/jackc/pgx/v5"
)

// The console keeps the links of Wazuh agents to devices in wazuh_agents
// (console/wazuh), with the open and rejected suggestions in
// wazuh_link_suggestions. A link belongs to the device row, not to its
// public id, so the device's lifecycle acts on them in its own
// transaction:
//
//	deleted         its links end, the proofs naming it and its
//	                suggestions go: a new device with the same id later
//	                inherits nothing
//	id changed      links, proofs and suggestions follow the new id
//	organization    its links end: a link is only good for the
//	changed         organization it was made in (the console checks
//	                that again when it reads them); the values of the
//	                device fields Wazuh keeps go with them, and so do its
//	                place in the rollouts, the adoptions asked there and
//	                the device of an upgrade under way
//
// A Wazuh agent install that still waits or runs (wazuh_agent_jobs,
// wazuh_enrolments) belongs to the device row, its organization, its id
// and its signing key: any of these lifecycle steps ends it in the same
// transaction. Its sealed key goes, a command still waiting for the
// device is cancelled, the job fails with the reason, and the
// registration it made is noted in wazuh_removals with its whole
// identity; the console's worker removes it from Wazuh only when it can
// prove it NeoDesk's. NeoDesk's registrations (wazuh_registrations) of a
// deleted device go; they follow a new id.
//
// The alerts the console imported from Wazuh (wazuh_alerts) belong to
// the device row the same way: a deleted device's alerts go, a changed id
// is followed, and a device that changes organization loses the alerts of
// organizations' connections (it leaves their scope) while those of
// server-wide connections take its new organization.
//
// Every statement that changes an agent's row moves its revision on, so
// a console write that read the row before (it writes only against the
// revision it read) changes nothing.
//
// A database the console never set up has no such tables: then nothing
// happens.

// wazuhEndLinks ends the links of the devices a condition selects; the
// row's organization becomes the connection's (NULL for a connection of
// the server), and the row's revision moves on so a write that read it
// before changes nothing.
const wazuhEndLinks = `UPDATE wazuh_agents SET device_id = '', link_kind = '', linked_ms = 0, linked_by = '', rev = rev + 1,
	org_id = (SELECT c.org_id FROM wazuh_connections c WHERE c.id = wazuh_agents.connection_id) WHERE device_id <> '' AND `

// wazuhJobsEnd ends the waiting or running installs of the devices a
// condition selects, with a reason, in the transaction of what ends them
// (W74): the registration an install made is noted for removal with its
// whole identity (the worker deletes it only when Wazuh still shows that
// registration on the same manager; without a registration time it is
// listed for the admin), the sealed key goes, and a command still
// waiting for the device is cancelled before it goes out.
func wazuhJobsEnd(reason, cond string) []string {
	const open = `state IN ('reserved', 'registered', 'installing', 'removing')`
	return []string{
		`INSERT INTO wazuh_removals (connection_id, agent_id, registered_ms, agent_name, conn_gen, manager, device_id, org_id, reason, manual, created_ms)
			SELECT connection_id, agent_id, registered_ms, agent_name, conn_gen, manager, device_id, org_id, '` + reason + `',
				CASE WHEN registered_ms = 0 OR agent_name = '' THEN 1 ELSE 0 END, 0 FROM wazuh_agent_jobs
			WHERE agent_id <> '' AND fresh = 1 AND ` + open + ` AND ` + cond + ` ON CONFLICT DO NOTHING`,
		`UPDATE device_telemetry_commands SET status = 'cancelled', completed_at = CURRENT_TIMESTAMP WHERE status = 'pending' AND id IN (
			SELECT r.command_id FROM fleet_task_runs r WHERE r.id IN (SELECT run_id FROM wazuh_agent_jobs WHERE run_id > 0 AND ` + open + ` AND ` + cond + `))`,
		`DELETE FROM wazuh_enrolments WHERE ` + cond,
		`UPDATE wazuh_agent_jobs SET state = 'failed', code = '` + reason + `', message = ''
			WHERE ` + open + ` AND ` + cond,
	}
}

// wazuhDeviceRekeyed are the statements for a device whose signing key an
// admin replaced ($1 its id): its install's key was sealed for the old
// key's device.
var wazuhDeviceRekeyed = wazuhJobsEnd("device_rekeyed", `device_id = $1`)

// wazuhReportFresh is how long a device's report proves its agent (the
// console's wazuh.ReportFresh, W74).
const wazuhReportFresh = 26 * time.Hour

// wazuhRemoveWithDevice notes the agents NeoDesk manages on a deleted
// device ($1) for removal from Wazuh, on the connections whose rollout
// isn't off, removes an agent with its device and had the device in its
// scope at its last run, or had left it alone only because it never
// confirmed a removal: the agents NeoDesk registered for it, that it
// reported with NeoDesk's key since $2 (wazuhReportFresh ago), or that a
// person had NeoDesk manage there while the device had the install it has
// now (the adoption's device_key starts with it). The console's worker deletes each only
// when Wazuh still shows that registration on the same manager.
const wazuhRemoveWithDevice = `INSERT INTO wazuh_removals (connection_id, agent_id, registered_ms, agent_name, conn_gen, manager, device_id,
		org_id, reason, manual, created_ms)
	SELECT a.connection_id, a.agent_id, a.registered_ms, a.name, c.inventory_gen, c.cluster_name, a.device_id, a.org_id, 'device_deleted',
		CASE WHEN a.registered_ms = 0 OR a.name = '' THEN 1 ELSE 0 END, 0
	FROM wazuh_agents a JOIN wazuh_connections c ON c.id = a.connection_id JOIN wazuh_rollouts r ON r.connection_id = a.connection_id
	WHERE a.device_id = $1 AND a.gone_ms = 0 AND r.remove_on_delete = 1 AND r.state <> 'off'
		AND EXISTS (SELECT 1 FROM wazuh_rollout_devices rd WHERE rd.connection_id = a.connection_id AND rd.device_id = $1
			AND (rd.state <> 'not_in_scope' OR rd.reason = 'removal_failed'))
		AND (a.registered_device_id = $1
			OR (a.reported_device_id = $1 AND EXISTS (SELECT 1 FROM device_telemetry_snapshots t WHERE t.device_id = $1
				AND t.kind = 'wazuh_agent' AND t.received_at >= $2))
			OR EXISTS (SELECT 1 FROM wazuh_adoptions d WHERE d.connection_id = a.connection_id AND d.agent_id = a.agent_id
				AND d.registered_ms = a.registered_ms AND d.device_id = $1 AND d.pending = 0
				AND EXISTS (SELECT 1 FROM peers p WHERE p.id = $1
					AND substr(d.device_key, 1, length(COALESCE(p.uuid, '')) + 1) = COALESCE(p.uuid, '') || '|')))
	ON CONFLICT DO NOTHING`

// wazuhDeviceDeleted are the statements for a deleted device ($1 its id).
var wazuhDeviceDeleted = append(wazuhJobsEnd("device_deleted", `device_id = $1`), []string{
	wazuhRemoveWithDevice,
	`DELETE FROM wazuh_adoptions WHERE device_id = $1`,
	wazuhEndLinks + `device_id = $1`,
	`DELETE FROM wazuh_device_state WHERE device_id = $1`,
	wazuhKeptValues + `device_id = $1`,
	`UPDATE wazuh_agents SET registered_device_id = '', rev = rev + 1 WHERE registered_device_id = $1`,
	`UPDATE wazuh_agents SET reported_device_id = '', rev = rev + 1 WHERE reported_device_id = $1`,
	`DELETE FROM wazuh_link_suggestions WHERE device_id = $1`,
	`DELETE FROM wazuh_registrations WHERE device_id = $1`,
	`DELETE FROM wazuh_alerts WHERE ` + hasDevice + `device_id = $1`,
}...)

// wazuhDeviceRenamed are the statements for a changed id ($1 the new id,
// $2 the old one). The key of an install is sealed for the old id: the
// install ends.
// The new id is named in the condition too: PostgreSQL types every
// parameter a statement is sent.
var wazuhDeviceRenamed = append(wazuhJobsEnd("device_changed", `device_id = $2 AND CAST($1 AS TEXT) <> ''`), []string{
	`DELETE FROM wazuh_agent_jobs WHERE device_id = $1`,
	`UPDATE wazuh_agent_jobs SET device_id = $1 WHERE device_id = $2`,
	`UPDATE wazuh_registrations SET device_id = $1 WHERE device_id = $2`,
	`UPDATE wazuh_adoptions SET device_id = $1 WHERE device_id = $2`,
	`UPDATE wazuh_agents SET device_id = $1, rev = rev + 1 WHERE device_id = $2`,
	`UPDATE wazuh_device_state SET device_id = $1 WHERE device_id = $2`,
	`UPDATE wazuh_agents SET registered_device_id = $1, rev = rev + 1 WHERE registered_device_id = $2`,
	`UPDATE wazuh_agents SET reported_device_id = $1, rev = rev + 1 WHERE reported_device_id = $2`,
	`UPDATE wazuh_agents SET label_device_id = $1, rev = rev + 1 WHERE label_device_id = $2`,
	`DELETE FROM wazuh_link_suggestions WHERE device_id = $1`,
	`UPDATE wazuh_link_suggestions SET device_id = $1 WHERE device_id = $2`,
	`UPDATE wazuh_alerts SET device_id = $1 WHERE ` + hasDevice + `device_id = $2`,
}...)

// wazuhKeptValues are the values of the device fields Wazuh connections
// keep (console/devicefields, kept_by 'wazuh:<connection>'): a device
// that changes organization loses them with its links, so nothing a
// connection read under the old organization shows in the new one. The
// next sync writes them again from the links that fit.
const wazuhKeptValues = `DELETE FROM device_field_values WHERE field_id IN (SELECT id FROM device_field_defs WHERE kept_by LIKE 'wazuh:%') AND `

// wazuhOrgAlerts and wazuhServerAlerts select the imported alerts of
// organizations' connections and of server-wide ones (the row's
// org_scope).
const (
	wazuhOrgAlerts    = `org_scope = 1 AND ` + hasDevice
	wazuhServerAlerts = `org_scope = 0 AND ` + hasDevice
)

// hasDevice is the condition of the partial index on a device's imported
// alerts: a statement that doesn't name it reads every alert there is.
const hasDevice = `device_id <> '' AND `

// wazuhMovedRows end what a moved device's rows of the old organization
// still hold ($1 selects the devices): its place in the rollouts (the next
// run decides again), the agents a person asked NeoDesk to manage there,
// and an upgrade under way, which no longer names the device.
func wazuhMovedRows(cond string) []string {
	return []string{
		`DELETE FROM wazuh_rollout_devices WHERE ` + cond,
		`DELETE FROM wazuh_adoptions WHERE ` + cond,
		`UPDATE wazuh_upgrades SET device_id = '', org_id = (SELECT c.org_id FROM wazuh_connections c WHERE c.id = wazuh_upgrades.connection_id) WHERE ` + cond,
	}
}

// wazuhDeviceMoved ends the links of a device whose organization changed,
// clears its kept values and open suggestions, removes its alerts of
// organizations' connections, gives those of server-wide connections its
// organization now, and ends its install ($1 its id; org_devices holds
// the new organization or none when the statements run).
var wazuhDeviceMoved = append([]string{
	wazuhEndLinks + `device_id = $1`,
	`DELETE FROM wazuh_device_state WHERE device_id = $1`,
	wazuhKeptValues + `device_id = $1`,
	`DELETE FROM wazuh_link_suggestions WHERE state = 'open' AND device_id = $1`,
	`DELETE FROM wazuh_alerts WHERE ` + wazuhOrgAlerts + `device_id = $1`,
	`UPDATE wazuh_alerts SET org_id = (SELECT MIN(org_id) FROM org_devices WHERE device_id = $1) WHERE ` + wazuhServerAlerts + `device_id = $1`,
}, append(wazuhMovedRows(`device_id = $1`), wazuhJobsEnd("device_moved", `device_id = $1`)...)...)

// wazuhOrgDevicesMoved ends the links of an organization's devices and
// clears their kept values ($1 the organization), before the
// organization lets them go.
var wazuhOrgDevicesMoved = append([]string{
	wazuhEndLinks + `device_id IN (SELECT device_id FROM org_devices WHERE org_id = $1)`,
	`DELETE FROM wazuh_device_state WHERE device_id IN (SELECT device_id FROM org_devices WHERE org_id = $1)`,
	wazuhKeptValues + `device_id IN (SELECT device_id FROM org_devices WHERE org_id = $1)`,
	`DELETE FROM wazuh_link_suggestions WHERE state = 'open' AND device_id IN (SELECT device_id FROM org_devices WHERE org_id = $1)`,
	`DELETE FROM wazuh_alerts WHERE ` + wazuhOrgAlerts + `device_id IN (SELECT device_id FROM org_devices WHERE org_id = $1)`,
	`UPDATE wazuh_alerts SET org_id = NULL WHERE ` + wazuhServerAlerts + `device_id IN (SELECT device_id FROM org_devices WHERE org_id = $1)`,
}, append(wazuhMovedRows(`device_id IN (SELECT device_id FROM org_devices WHERE org_id = $1)`),
	wazuhJobsEnd("device_moved", `device_id IN (SELECT device_id FROM org_devices WHERE org_id = $1)`)...)...)

// wazuhDeviceFirstOrg are the statements for a device of no organization
// that joins one ($1 the device, $2 the organization): a connection of the
// server fits every device, so its links, state and alerts stay and take
// the organization (W98). Only a connection of the server can have rows of
// a device of no organization.
var wazuhDeviceFirstOrg = []string{
	`UPDATE wazuh_agents SET org_id = $2, rev = rev + 1 WHERE device_id = $1`,
	`UPDATE wazuh_device_state SET org_id = $2 WHERE device_id = $1`,
	`UPDATE wazuh_alerts SET org_id = $2 WHERE ` + wazuhServerAlerts + `device_id = $1`,
}

// wazuhLeftOrgConn selects the rows of a device ($1) that came through a
// connection of one organization ($2).
const wazuhLeftOrgConn = `device_id = $1 AND connection_id IN (SELECT id FROM wazuh_connections WHERE org_id = $2)`

// wazuhDeviceLeftOrg are the statements for a device that leaves one
// organization ($2) and stays in another: only what came through that
// organization's connections ends (links, state, kept values, open
// suggestions, alerts, its install). The other organizations' rows and
// the server connections' stay: a device of several organizations is
// held to each of them.
var wazuhDeviceLeftOrg = append([]string{
	wazuhEndLinks + wazuhLeftOrgConn,
	`DELETE FROM wazuh_device_state WHERE ` + wazuhLeftOrgConn,
	`DELETE FROM device_field_values WHERE device_id = $1 AND field_id IN (SELECT id FROM device_field_defs
		WHERE kept_by IN (SELECT 'wazuh:' || id FROM wazuh_connections WHERE org_id = $2))`,
	`DELETE FROM wazuh_link_suggestions WHERE state = 'open' AND ` + wazuhLeftOrgConn,
	`DELETE FROM wazuh_alerts WHERE ` + hasDevice + wazuhLeftOrgConn,
}, append(wazuhMovedRows(wazuhLeftOrgConn), wazuhJobsEnd("device_moved", wazuhLeftOrgConn)...)...)

// sqliteWazuh runs statements in a SQLite transaction; a missing table
// is no error.
func sqliteWazuh(tx *sql.Tx, stmts []string, args ...any) error {
	for _, q := range stmts {
		if _, err := tx.Exec(sqlitePlaceholders(q), args[:usedParams(q)]...); err != nil && !isMissingTable(err) {
			return err
		}
	}
	return nil
}

// pgWazuh runs statements in a PostgreSQL transaction, each in a
// savepoint so a missing table doesn't end the transaction.
func pgWazuh(ctx context.Context, tx pgx.Tx, stmts []string, args ...any) error {
	for _, q := range stmts {
		if err := pgExecInSavepoint(ctx, tx, q, args[:usedParams(q)]...); err != nil && !isMissingTable(err) {
			return err
		}
	}
	return nil
}

// sqlitePlaceholders turns $1, $2 into SQLite's ?1, ?2.
func sqlitePlaceholders(q string) string {
	out := make([]byte, 0, len(q))
	for i := 0; i < len(q); i++ {
		if q[i] == '$' && i+1 < len(q) && q[i+1] >= '1' && q[i+1] <= '9' {
			out = append(out, '?')
			continue
		}
		out = append(out, q[i])
	}
	return string(out)
}

// usedParams is the highest $n a statement names: PostgreSQL refuses
// arguments a statement doesn't use.
func usedParams(q string) int {
	n := 0
	for i := 0; i+1 < len(q); i++ {
		if q[i] == '$' && q[i+1] >= '1' && q[i+1] <= '9' {
			n = max(n, int(q[i+1]-'0'))
		}
	}
	return n
}
