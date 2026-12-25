/* eslint-disable no-console -- a command-line tool that reports its progress */
/**
 * Turns a freshly seeded test instance into the demo's sample company,
 * before crawl.ts records it:
 *
 *   docker exec ndgo-demosnap node /repo/web-ui/scripts/demo/fill.ts
 *
 * It runs inside the instance (.github/test-stack), because it needs the
 * instance's database. It
 * - renames the seed's demo names to Fernhill IT and its customers
 * - adds what the seed leaves out, as the goldens and browser tests use the
 *   seed too: blocked address ranges, device fields, Companions with an
 *   update that waits for approval, an outdated Headless, a Mac whose
 *   service key waits, a Mac whose app was deleted, and tunnels with their
 *   target in the session events
 *
 * What a person would do goes through the console's own routes. Only what a
 * device would report is written into the database. All names, keys and
 * addresses are made up. It runs once: a second run stops at the first line.
 */
import { spawn } from 'node:child_process';
import { randomBytes, randomUUID } from 'node:crypto';
import fs from 'node:fs';
import { DatabaseSync } from 'node:sqlite';

const PANEL = process.env.ND_URL ?? 'http://127.0.0.1:5000';
const DB = process.env.DB_PATH ?? '/opt/rustdesk/db_v2.sqlite3';
const PASSWORD_FILE = process.env.ND_PASSWORD_FILE ?? '/stack/secrets/admin_password';

const db = new DatabaseSync(DB);
db.exec('PRAGMA busy_timeout = 30000');
type Value = string | number | null | Uint8Array;
const run = (sql: string, ...args: Value[]) => db.prepare(sql).run(...args);
const all = (sql: string, ...args: Value[]) => db.prepare(sql).all(...args) as Record<string, Value>[];
const setConfig = (key: string, value: string) =>
	run(
		'INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value',
		key,
		value
	);

if (!all("SELECT 1 FROM server_config WHERE key = 'devseed_test_stack'").length)
	throw new Error(`${DB} is not a test instance's database`);
if (all("SELECT 1 FROM server_config WHERE key = 'demo_filled'").length)
	throw new Error('this instance is filled already; start a new one');
setConfig('demo_filled', '1');

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const now = Date.now();
const iso = (ago: number) => new Date(now - ago).toISOString();
/** A time as SQLite's datetime('now') writes it */
const sqlTime = (ago: number) => iso(ago).slice(0, 19).replace('T', ' ');

/* ── The sample company ── */

/** The seed's names and the demo's; the longer ones first */
const NAMES: [string, string][] = [
	['Demo Northwind Clinic', 'Pineapple Dental Clinic'],
	['demo-northwind-clinic', 'pineapple-dental-clinic'],
	['Demo Harbor Logistics', 'Kestrel Freight'],
	['demo-harbor-logistics', 'kestrel-freight'],
	['Demo Lab Collective', 'Mossgate Labs'],
	['demo-lab-collective', 'mossgate-labs'],
	['nurse@northwind.example.invalid', 'nurses@pineapple-dental.de'],
	['manager@northwind.example.invalid', 'office@pineapple-dental.de'],
	['it@northwind.example.invalid', 'it@pineapple-dental.de'],
	['dispatch@harbor.example.invalid', 'dispatch@kestrel-freight.de'],
	['Demo Nurse Station', 'Nurse Station'],
	['Demo Practice Manager', 'Practice Manager'],
	['Demo Dispatch Desk', 'Dispatch Desk'],
	['demo.nurse', 'nurses'],
	['demo.practice', 'office'],
	['demo.dispatch', 'dispatch'],
	['operator@example.invalid', 'mara.jensen@fernhill-it.de'],
	['viewer@example.invalid', 'tom.becker@fernhill-it.de'],
	['serveradmin@example.invalid', 'lena.hoffmann@fernhill-it.de'],
	['demo@example.invalid', 'team@fernhill-it.de'],
	['relay.example.invalid', 'desk.fernhill-it.de'],
	['example.invalid', 'fernhill-it.de'],
	['Example Software GmbH', 'Shelfprint Software GmbH'],
	['Example Ledger Ltd', 'Ledgerline Ltd'],
	['Demo Label Studio', 'Shelfprint Labels'],
	['Demo Accounting Suite', 'Ledgerline Accounting'],
	['NeoDesk (demo)', 'NeoDesk'],
	['Demo Team', 'Front office'],
	['demo-infra', 'fernhill-infra'],
	['Demo on-call', 'On-call'],
	['demo0001', 'oncall01'],
	['demo_operator', 'mara.jensen'],
	['demo_viewer', 'tom.becker'],
	['demo_serveradmin', 'lena.hoffmann'],
	['demo_helpdesk', 'jonas.wolf'],
	['demo.front', 'reception'],
	['demo.ledger', 'p.krause'],
	['demo.boss', 'h.lindner'],
	['demo.pixel', 's.okafor'],
	['demo.stock', 'warehouse'],
	['demo.ci', 'ci'],
	['demo.ops', 'ops'],
	['demo.seller', 'n.schulz'],
	['demo.help', 'helpdesk'],
	['demo.lab', 'lab'],
	['demo.lost', 'k.brandt'],
	['demo.old', 'm.vogel'],
	['demo-noted-pc', 'reception-03'],
	['demo-stolen-laptop', 'sales-laptop-04'],
	['demo-unknown-box', 'DESKTOP-7Q2KJ4M'],
	['demo-old-xp-box', 'lab-win7'],
	['demo-retired-pc', 'accounts-old'],
	['demo-ceo-macbook', 'md-macbook'],
	['demo-uuid-', ''],
	['demo-', ''],
	['Demo ', '']
];
const PEOPLE = [
	['demo_operator', 'Mara', 'Jensen'],
	['demo_viewer', 'Tom', 'Becker'],
	['demo_serveradmin', 'Lena', 'Hoffmann']
] as const;

function rename(): void {
	for (const [user, first, last] of PEOPLE)
		run('UPDATE users SET first_name = ?, last_name = ? WHERE username = ?', first, last, user);
	const tables = all("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'");
	let changed = 0;
	for (const { name: table } of tables) {
		for (const c of all(`PRAGMA table_info("${table}")`)) {
			if (c.type !== '' && !/TEXT|CHAR|JSON/i.test(String(c.type))) continue;
			if (c.name === 'uuid')
				for (const row of all(`SELECT rowid AS r FROM "${table}" WHERE uuid LIKE 'demo-uuid-%'`))
					run(`UPDATE "${table}" SET uuid = ? WHERE rowid = ?`, randomUUID(), row.r ?? null);
			for (const [from, to] of NAMES)
				changed += Number(
					run(
						`UPDATE "${table}" SET "${c.name}" = REPLACE("${c.name}", ?, ?) WHERE instr("${c.name}", ?) > 0`,
						from,
						to,
						from
					).changes
				);
		}
	}
	console.log(`renamed ${changed} values`);
}
db.exec('BEGIN IMMEDIATE');
rename();
db.exec('COMMIT');

/* ── The console's routes ── */

type Json = Record<string, unknown>;
const cookies = new Map<string, string>();
let csrf = '';

async function api(method: string, path: string, body?: unknown): Promise<Json> {
	const res = await fetch(PANEL + path, {
		method,
		headers: {
			Accept: 'application/json',
			// The server closes an idle connection after five seconds, a database write here may take longer
			Connection: 'close',
			Cookie: [...cookies].map(([k, v]) => `${k}=${v}`).join('; '),
			'X-CSRF-Token': csrf,
			...(body === undefined ? {} : { 'Content-Type': 'application/json' })
		},
		body: body === undefined ? undefined : JSON.stringify(body)
	});
	for (const c of res.headers.getSetCookie()) {
		const [, name, value] = /^([^=]+)=([^;]*)/.exec(c) ?? [];
		if (name) cookies.set(name, value ?? '');
	}
	const text = await res.text();
	if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${text.slice(0, 300)}`);
	return JSON.parse(text || '{}') as Json;
}
const token = async (path: string) => {
	csrf = String((await api('GET', path)).csrf_token ?? '');
};

await token('/api/auth/login-page');
await api('POST', '/api/auth/login', {
	username: 'admin',
	password: fs.readFileSync(PASSWORD_FILE, 'utf8').trim()
});
await token('/api/console/bootstrap');

/** The seed's organizations by their name in the demo */
const orgs = new Map(
	all('SELECT id, name FROM organizations').map((o) => [String(o.name), String(o.id)] as const)
);
function org(name: string): string {
	const id = orgs.get(name);
	if (!id) throw new Error(`the seed has no organization ${name}`);
	return id;
}
const DENTAL = org('Pineapple Dental Clinic');
const FREIGHT = org('Kestrel Freight');
const LABS = org('Mossgate Labs');

/* ── Devices the seed leaves out ── */

interface NewDevice {
	id: string;
	hostname: string;
	user: string;
	os: string;
	type: 'neodesk-headless' | 'neodesk-companion';
	version: string;
	ip: string;
	org: string;
	place: [department: string, location: string, building: string];
	/** The update group, for a Companion */
	group?: '' | 'pilot';
}

/** The published Companion releases: the one approved, and the newer one that waits */
const APPROVED = '1.0.1';
const WAITING = '1.1.0';

const NEW_DEVICES: NewDevice[] = [
	{
		id: '900100032',
		hostname: 'lab-runner',
		user: 'lab',
		os: 'Ubuntu 24.04',
		type: 'neodesk-headless',
		version: '1.6.0',
		ip: '10.40.1.32',
		org: LABS,
		place: ['Lab', 'Rack', 'Annex']
	},
	{
		id: '900100033',
		hostname: 'dispatch-01',
		user: 'dispatch',
		os: 'Windows 11 Pro',
		type: 'neodesk-companion',
		version: APPROVED,
		ip: '192.168.20.33',
		org: FREIGHT,
		place: ['Dispatch', 'Counter 1', 'Hall A'],
		group: ''
	},
	{
		id: '900100034',
		hostname: 'dispatch-02',
		user: 'dispatch',
		os: 'Windows 11 Pro',
		type: 'neodesk-companion',
		version: APPROVED,
		ip: '192.168.20.34',
		org: FREIGHT,
		place: ['Dispatch', 'Counter 2', 'Hall A'],
		group: ''
	},
	{
		id: '900100035',
		hostname: 'gate-office',
		user: 'dispatch',
		os: 'Windows 10 Pro',
		type: 'neodesk-companion',
		version: WAITING,
		ip: '192.168.20.35',
		org: FREIGHT,
		place: ['Dispatch', 'Gate', 'Hall B'],
		group: 'pilot'
	}
];

/** The key a device registers with; made up here if the seed gave it none */
function deviceKey(id: string): Buffer {
	const pk = all('SELECT pk FROM peers WHERE id = ?', id)[0]?.pk;
	if (pk instanceof Uint8Array && pk.length === 32) return Buffer.from(pk);
	const key = randomBytes(32);
	run('UPDATE peers SET pk = ? WHERE id = ?', key, id);
	return key;
}

for (const d of NEW_DEVICES) {
	run(
		`INSERT INTO peers (id, uuid, ip, user, hostname, os, version, device_type, status, last_online, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'OFFLINE', ?, ?)`,
		d.id,
		randomUUID(),
		d.ip,
		d.user,
		d.hostname,
		d.os,
		d.version,
		d.type,
		sqlTime(2 * MINUTE),
		sqlTime(40 * DAY)
	);
	const [department, location, building] = d.place;
	await api('POST', `/api/panel/org/${d.org}/devices`, { device_id: d.id, department, location, building });
}

// They are online like the seed's: this goes on after the script. The server
// has to know them before they get a key, or it asks the heartbeats for it.
const ONLINE = '/tmp/demo-online.json';
fs.writeFileSync(ONLINE, JSON.stringify(NEW_DEVICES.map((d) => d.id)));
spawn('devseed', ['heartbeats', ONLINE], { detached: true, stdio: 'ignore' }).unref();
await new Promise((r) => setTimeout(r, 5000));

for (const d of NEW_DEVICES) {
	if (d.group === undefined) continue;
	run(
		`INSERT INTO companion_update_devices
		(device_id, identity, cohort, kind, bundle, version, platform, arch, format, rollout_protocol, seen_at)
		VALUES (?, ?, ?, 'generic', '', ?, 'windows', 'x86_64', 'exe', 1, ?)`,
		d.id,
		deviceKey(d.id).toString('hex'),
		d.group,
		d.version,
		now - 2 * MINUTE
	);
}

/* ── A Companion update that waits for approval ── */

const AUTO_IMPORT = '/api/companion-releases/auto-import';
/** Imports a published release, after the server's own import if one runs */
async function importCompanion(version: string): Promise<void> {
	const tag = `companion-v${version}`;
	let asked = false;
	for (let i = 0; i < 150; i++) {
		if (!(await api('GET', AUTO_IMPORT)).importing) {
			const { releases } = (await api('GET', '/api/companion-releases')) as { releases: Json[] };
			if (releases.some((r) => r.tag === tag)) return;
			if (asked) break;
			await api('POST', '/api/companion-releases/sync', { tag });
			asked = true;
		}
		await new Promise((r) => setTimeout(r, 2000));
	}
	throw new Error(`the server did not import ${tag}`);
}
const ROLLOUT = '/api/companion-releases/rollout';
await importCompanion(APPROVED);
await importCompanion(WAITING);
// Approval pins Production to the newest release; here it was turned on before that one came
await api('PUT', ROLLOUT, { action: 'approval', on: true });
run("UPDATE settings SET value = '{}' WHERE key = 'companion_update_rollout'");
const pin = (group: string, version: string) =>
	api('PUT', ROLLOUT, { action: 'pin', group, tag: `companion-v${version}`, expected_tag: '' });
await pin('production', APPROVED);
await pin('pilot', WAITING);
console.log(`Companion ${APPROVED} approved, ${WAITING} waits`);

/* ── Blocked address ranges ── */

const network = async (id: string, change: Json) => {
	const policies = (await api('GET', `/api/panel/policies/${id}`)) as { network?: Json; policies?: Json };
	const old = (policies.network ?? policies.policies?.network ?? {}) as Json;
	await api('PUT', `/api/panel/policies/${id}/network`, { ...old, ...change });
};
await network(DENTAL, { ip_blocklist: ['10.0.2.128/25', '198.51.100.0/24'] });
await network(FREIGHT, { ip_blocklist: ['203.0.113.64/26'] });

/* ── Device fields ── */

const fields: [body: Json, values: Record<string, unknown>][] = [
	[
		{ key: 'asset_number', label: 'Asset number', type: 'text', help: 'On the sticker under the device' },
		{
			'900100001': 'FH-1001',
			'900100002': 'FH-1002',
			'900100003': 'FH-1003',
			'900100005': 'FH-1017',
			'900100006': 'FH-1018',
			'900100008': 'FH-1104',
			'900100012': 'FH-1201',
			'900100015': 'FH-1204',
			'900100032': 'FH-1230',
			'900100033': 'FH-1112'
		}
	],
	[
		{ key: 'warranty_until', label: 'Warranty until', type: 'date' },
		{
			'900100001': '2028-03-31',
			'900100002': '2028-03-31',
			'900100003': '2027-01-15',
			'900100005': '2029-09-30',
			'900100006': '2027-06-30',
			'900100033': '2028-11-30'
		}
	],
	[
		{
			org_id: DENTAL,
			key: 'used_for',
			label: 'Used for',
			type: 'choice',
			choices: [{ label: 'Reception' }, { label: 'Billing' }, { label: 'X-ray viewer' }, { label: 'Office' }]
		},
		{
			'900100001': 'Reception',
			'900100002': 'Reception',
			'900100003': 'Billing',
			'900100004': 'Billing',
			'900100005': 'Office',
			'900100006': 'X-ray viewer'
		}
	],
	[
		{ org_id: DENTAL, key: 'patient_data', label: 'Holds patient data', type: 'yesno' },
		{ '900100001': true, '900100002': true, '900100003': true, '900100005': false, '900100006': true }
	],
	[
		{ org_id: FREIGHT, key: 'shift_lead', label: 'Shift lead', type: 'text' },
		{ '900100008': 'P. Adler', '900100033': 'P. Adler', '900100034': 'J. Brandt', '900100035': 'J. Brandt' }
	]
];
for (const [body] of fields) await api('POST', '/api/device-fields', body);
for (const [body, values] of fields)
	for (const [device, value] of Object.entries(values))
		await api('POST', '/api/device-fields/bulk', { devices: [device], key: body.key, value });

/* ── Macs: a service key that waits, and an app that was deleted ── */

const serviceKey = (id: string, ago: number, computer: Json, ip: string) => ({
	key: randomBytes(32).toString('base64'),
	device_key: deviceKey(id).toString('base64'),
	computer,
	ip,
	at: iso(ago),
	sequence: now - ago
});
setConfig(
	'device_service_key_900100005',
	JSON.stringify({
		request: serviceKey(
			'900100005',
			35 * MINUTE,
			{ name: 'md-macbook', model: 'MacBookPro18,3', serial: 'FERNHILL0005', system: 'macOS 15.1' },
			'192.168.10.55'
		)
	})
);
// Only an approved service can say that the app is gone
setConfig(
	'device_service_key_900100007',
	JSON.stringify({
		approved: serviceKey(
			'900100007',
			30 * DAY,
			{ name: 'design-mbp', model: 'Mac14,7', serial: 'FERNHILL0007', system: 'macOS 15.0' },
			'192.168.10.57'
		),
		approved_at: iso(30 * DAY - 2 * HOUR),
		approved_by: 'admin'
	})
);
setConfig('app_missing_900100007', iso(5 * HOUR));

/* ── Tunnels in the session events ── */

const webhook = (
	(await api('POST', '/api/integrations/targets', {
		kind: 'webhook',
		name: 'Ticket system',
		url: 'https://hooks.example.com/neodesk',
		events: ['session.started', 'session.ended']
	})) as { data: { id: string } }
).data.id;

const TUNNELS = [
	{
		host: '900100015',
		target: 'localhost:5432',
		connections: 14,
		ago: 5 * HOUR,
		minutes: 42,
		user: 'lena.hoffmann'
	},
	{
		host: '900100013',
		target: '192.168.10.20:445',
		connections: 3,
		ago: 3 * HOUR,
		minutes: 11,
		user: 'mara.jensen'
	},
	{
		host: '900100008',
		target: '192.168.20.90:9100',
		connections: 1,
		ago: 70 * MINUTE,
		minutes: 4,
		user: 'mara.jensen'
	}
];
for (const t of TUNNELS)
	run(
		`INSERT INTO peer_connection_sessions (host_id, peer_id, peer_name, peer_ip, username, transport, started_at, ended_at,
			source, conn_kind, unattended, end_reason, device_conn_id, tunnel_target, tunnel_connections, reported)
		VALUES (?, '900100023', 'support-pixel', '192.168.10.23', ?, 'punch_hole', ?, ?, 'signal', 'tunnel', 'yes', 'closed', '1', ?, ?, 0)`,
		t.host,
		t.user,
		sqlTime(t.ago),
		sqlTime(t.ago - t.minutes * MINUTE),
		t.target,
		t.connections
	);
// The server makes the events itself. Nobody answers at the webhook's made-up
// address, so the deliveries get the answer a receiver would give.
const waiting = () =>
	Number(all('SELECT COUNT(*) AS n FROM integration_deliveries WHERE target_id = ?', webhook)[0]?.n);
for (let i = 0; waiting() < 2 * TUNNELS.length; i++) {
	if (i === 60) throw new Error(`only ${waiting()} of ${2 * TUNNELS.length} session events were queued`);
	await new Promise((r) => setTimeout(r, 1000));
}
await new Promise((r) => setTimeout(r, 3000));
run(
	`UPDATE integration_deliveries SET status = 'succeeded', attempts = 1, last_status = 200, last_error = '',
		response_excerpt = '{"ok":true}', duration_ms = 84 + (created_ms % 60), next_ms = 0, locked_until_ms = 0
	WHERE target_id = ?`,
	webhook
);
run(
	`UPDATE integration_targets SET failures = 0, failing_since_ms = 0, last_failure_ms = 0, last_success_ms = ?,
		enabled = 1, disabled_reason = '' WHERE id = ?`,
	now,
	webhook
);

db.close();
console.log('filled');
