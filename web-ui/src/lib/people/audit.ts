/**
 * The audit log and the security checks without a DOM: the tabs and their URL names, the
 * audit log's filters and search as the server reads them, labels for action codes, the device a
 * log line is about, event details as text, the browser a session used,
 * and the server events per day for the chart.
 *
 * The server writes details and the Hardening checks in English. The
 * formats it writes most are shown in the console language (detailsText,
 * formatDetails, hardeningText); any other text shows as written.
 */

import type { AuditQuery, AuditRow } from '#lib/api/audit.ts';
import { dayStart, shiftDay } from '#lib/i18n/format.ts';

type T = (key: string, params?: Record<string, string | number>) => string;

/**
 * The audit log page (/security-audit): the log, the server's events, and
 * forwarding (retention, the hash chain check, SIEM targets); your own
 * sessions are on Your account
 */
export const AUDIT_TABS = ['audit', 'events', 'forwarding'] as const;
export type AuditTab = (typeof AUDIT_TABS)[number];

/** ?tab= as a tab, anything else the audit log. The checks moved to /security-checks (lib/redirects.ts) */
export function auditTab(value: string | null | undefined): AuditTab {
	const v = value ?? '';
	return (AUDIT_TABS as readonly string[]).includes(v) ? (v as AuditTab) : 'audit';
}

/** The security checks page (/security-checks): the checks and the hardening settings */
export const CHECKS_TABS = ['checks', 'hardening'] as const;
export type ChecksTab = (typeof CHECKS_TABS)[number];

/** ?tab= as a tab: hardening (also the old "vulnerabilities"), anything else the checks */
export function checksTab(value: string | null | undefined): ChecksTab {
	return value === 'hardening' || value === 'vulnerabilities' ? 'hardening' : 'checks';
}

/* ── Audit log ── */

export const AUDIT_FILTERS = ['bans', 'signins', 'failed', 'devices', 'people', 'settings'] as const;
export type AuditFilter = (typeof AUDIT_FILTERS)[number];

export function isAuditFilter(v: string | null | undefined): v is AuditFilter {
	return !!v && (AUDIT_FILTERS as readonly string[]).includes(v);
}

/**
 * "Device 900100019 banned", "Approved enrollment for device 900200005",
 * "Banned 900100028 (...)", and the first of "devices 900100013, 900100014 assigned"
 */
const DEVICE_RE =
	/\b(?:devices?|Devices?|Banned|Unbanned|Deleted|Restored|Connected to)\s+([A-Za-z0-9_-]*\d[A-Za-z0-9_-]*)\b/;

export interface AuditEntry {
	key: string;
	time: string;
	who: string;
	userId: string | null;
	action: string;
	label: string;
	device: string;
	/** In the console language where the format is known (detailsText) */
	details: string;
	/** As the server wrote it */
	raw: string;
	ip: string;
}

/** An action code in words: the translation, or "device_group_saved" → "Device group saved" */
export function actionLabel(action: string, t: T): string {
	const raw = String(action || '').trim();
	if (!raw) return '';
	const key = `audit.action_${raw.replace(/[^a-z0-9_]/gi, '_')}`;
	const label = t(key);
	if (label && label !== key) return label;
	const words = raw
		.replace(/[_.-]+/g, ' ')
		.trim()
		.toLowerCase();
	return words.charAt(0).toUpperCase() + words.slice(1);
}

/**
 * The start of a detail line the server writes, in words of the console
 * language. Named groups fill the string's {placeholders}.
 */
const DETAIL_PHRASES: readonly [RegExp, string][] = [
	[/^User logged in$/, 'audit.detail_logged_in'],
	[/^User logged in \(2FA: (?<method>[^)]+)\)$/, 'audit.detail_logged_in_2fa'],
	[/^User logged in via OIDC$/, 'audit.detail_logged_in_oidc'],
	[/^User logged in \(2FA set up at sign-in\)$/, 'audit.detail_logged_in_2fa_setup'],
	[/^User logged out$/, 'audit.detail_logged_out'],
	[/^Username: (?<user>.*)$/, 'audit.detail_username'],
	[/^New login replaced (?<count>\d+) prior session\(s\)$/, 'audit.detail_sessions_replaced'],
	[/^Created user: (?<user>.+) \((?<role>[^()]+)\)$/, 'audit.detail_user_created'],
	[
		/^Approved enrollment for device (?<device>\S+) \(mode: (?<mode>[^)]+)\)$/,
		'audit.detail_enrollment_approved'
	],
	[/^Device (?<device>\S+) tags set to \[(?<tags>.*)\]$/, 'audit.detail_tags_set'],
	[/^Device (?<device>\S+) groups set to \[(?<groups>.*)\]$/, 'audit.detail_groups_set'],
	[/^Created quick support session (?<id>\S+)$/, 'audit.detail_quick_support_created'],
	[/^Ended quick support session (?<id>\S+)$/, 'audit.detail_quick_support_ended'],
	[/^Connected to (?<device>\S+)$/, 'audit.detail_connected_to'],
	[/^Banned (?<device>\S+) \((?<reason>.*)\)$/, 'audit.detail_banned'],
	[/^Deleted (?<device>\S+)$/, 'audit.detail_deleted'],
	[/^Created folder:? (?<name>.+)$/, 'audit.detail_folder_created'],
	[/^Moved device (?<device>\S+) to folder (?<name>.+)$/, 'audit.detail_device_moved'],
	[/^Moved device (?<device>\S+) out of its folder$/, 'audit.detail_device_moved_out'],
	[/^Moved devices to folder (?<name>.+)$/, 'audit.detail_devices_moved'],
	[/^Moved devices out of their folder$/, 'audit.detail_devices_moved_out'],
	[/^Reset branding to defaults$/, 'audit.detail_branding_reset'],
	[/^Created user group: (?<name>.+)$/, 'audit.detail_user_group_created'],
	[/^Device group (?<name>.+) saved$/, 'audit.detail_device_group_saved'],
	[/^Unattended session to device (?<device>\S+) started$/, 'audit.detail_unattended_started'],
	[/^Unattended session to device (?<device>\S+) ended$/, 'audit.detail_unattended_ended'],
	[/^Unattended session to device (?<device>\S+) refused$/, 'audit.detail_unattended_refused'],
	[/^Shell session to device (?<device>\S+) started$/, 'audit.detail_shell_started'],
	[/^Shell session to device (?<device>\S+) ended$/, 'audit.detail_shell_ended'],
	[/^Shell session to device (?<device>\S+) refused$/, 'audit.detail_shell_refused'],
	[/^File session to device (?<device>\S+) started$/, 'audit.detail_files_started'],
	[/^File session to device (?<device>\S+) ended$/, 'audit.detail_files_ended'],
	[/^File session to device (?<device>\S+) refused$/, 'audit.detail_files_refused'],
	[/^Shell user of device (?<device>\S+) changed$/, 'audit.detail_shell_user_changed'],
	[/^Shell user of device (?<device>\S+) reset$/, 'audit.detail_shell_user_reset']
];

/** A translation, or null when the language has no string for the key */
function known(t: T, key: string, params?: Record<string, string | number>): string | null {
	const text = t(key, params);
	return text && text !== key ? text : null;
}

/** "ip" to "Adresse": the name of a key=value part, or the name itself */
function fieldName(name: string, t: T): string {
	return known(t, `audit.field_${name}`) ?? name;
}

/** Values the server writes in English, keyed by their text */
const VALUES: Readonly<Record<string, string>> = {
	'queued for approval (managed mode)': 'audit.value_queued_managed',
	idle: 'audit.value_idle',
	support: 'audit.value_support',
	// How an administrator allowed or withdrew a computer's server, and who says so
	server_page: 'audit.value_server_page',
	command_line: 'audit.value_command_line',
	installer: 'audit.value_installer',
	computer: 'audit.value_computer',
	// The status of a response action whose result the device can't tell
	not_known: 'device_response.status_not_known',
	// How an unattended caller came, and why the server refused one
	console: 'audit.value_via_console',
	desktop: 'audit.value_via_desktop',
	too_late: 'audit.value_too_late',
	already_used: 'audit.value_already_used',
	no_permission: 'audit.value_no_permission',
	ask_always: 'audit.value_ask_always',
	not_enabled: 'audit.value_not_enabled',
	outside_schedule: 'audit.value_outside_schedule',
	operator_not_allowed: 'audit.value_operator_not_allowed',
	// Why the server refused a shell or file caller of a device without a desktop
	not_headless: 'audit.value_not_headless',
	password_login: 'audit.value_password_login',
	shell_off: 'audit.value_shell_off',
	files_off: 'audit.value_files_off',
	feature_off: 'audit.value_feature_off',
	no_shell_user: 'audit.value_no_shell_user',
	// ... and one of a managed Mac at its login window. "nobody" is an
	// account name, so the server writes no_one
	no_one: 'audit.value_nobody',
	signed_out_off: 'audit.value_signed_out_off',
	no_approved_key: 'audit.value_no_approved_key',
	proof_invalid: 'audit.value_proof_invalid',
	root_not_allowed: 'audit.value_root_not_allowed'
};

function fieldValue(value: string, t: T): string {
	const key = VALUES[value];
	return (key && known(t, key)) || value;
}

const FIELD = /^[A-Za-z][A-Za-z_]*=/;

/**
 * An audit detail line in the console language: "User logged in; ip=10.0.0.5"
 * becomes "Angemeldet; Adresse: 10.0.0.5". The phrase at the start is
 * translated when it is one the server writes often, and each "key=value"
 * part gets its key's name; a line in any other form stays as written. A
 * value may hold "; " itself, as a browser's user agent does ("ua=Mozilla/5.0
 * (X11; Linux x86_64)"): a part that is no "key=value" belongs to the value
 * before it.
 */
export function detailsText(details: string, t: T): string {
	const parts = String(details ?? '').split('; ');
	const head = parts[0] ?? '';
	const fields: string[] = FIELD.test(head) ? [head] : [];
	for (const p of parts.slice(1)) {
		if (FIELD.test(p)) fields.push(p);
		else if (fields.length) fields[fields.length - 1] += `; ${p}`;
		else return details;
	}
	let first: string | null = FIELD.test(head) ? null : head;
	if (first !== null) {
		for (const [re, key] of DETAIL_PHRASES) {
			const m = re.exec(first);
			if (!m) continue;
			first = known(t, key, { ...m.groups }) ?? first;
			break;
		}
	}
	const named = fields.map((p) => {
		const at = p.indexOf('=');
		return `${fieldName(p.slice(0, at), t)}: ${fieldValue(p.slice(at + 1), t)}`;
	});
	return [...(first === null ? [] : [first]), ...named].join('; ');
}

export function toAuditEntries(rows: readonly AuditRow[], t: T): AuditEntry[] {
	return rows.map((r, i) => {
		const m = r.details.match(DEVICE_RE);
		const userId =
			r.user_id === null || r.user_id === undefined || r.user_id === '' ? null : String(r.user_id);
		return {
			key: String(r.id ?? i),
			time: r.created_at,
			who: r.username || (userId ? `#${userId}` : ''),
			userId,
			action: r.action,
			label: actionLabel(r.action, t),
			device: m?.[1] ?? '',
			details: detailsText(r.details, t),
			raw: r.details,
			ip: r.ip_address
		};
	});
}

/** The search, the kind and the date range of the audit log page; dates as YYYY-MM-DD */
export interface AuditSearch {
	q: string;
	type: AuditFilter | '';
	from: string;
	to: string;
}

/** Midnight at the start of a YYYY-MM-DD day in the reader's time zone, days later; null for no date */
function localDay(date: string, days = 0): Date | null {
	return dayStart(shiftDay(date, days));
}

/**
 * The action codes whose label in the console language contains the
 * search: the server only knows the codes and the English details, so the
 * page names the codes a translated label matches. labels is the audit
 * section of the strings ("action_login": "Angemeldet").
 */
export function labelledActions(q: string, labels: unknown): string[] {
	const needle = q.trim().toLowerCase();
	if (!needle || !labels || typeof labels !== 'object') return [];
	const out: string[] = [];
	for (const [key, label] of Object.entries(labels as Record<string, unknown>)) {
		if (!key.startsWith('action_') || typeof label !== 'string') continue;
		if (label.toLowerCase().includes(needle)) out.push(key.slice('action_'.length));
	}
	return out.slice(0, 500);
}

/**
 * The audit log page's filters as the server reads them: the dates are
 * whole days in the reader's time zone, from the first moment of from to
 * the last of to.
 */
export function auditQuery(s: AuditSearch, labels: unknown): AuditQuery {
	const q = s.q.trim();
	const from = localDay(s.from);
	const next = localDay(s.to, 1);
	return {
		q: q || undefined,
		actions: q ? labelledActions(q, labels).join(',') || undefined : undefined,
		type: s.type || undefined,
		from: from?.toISOString(),
		to: next ? new Date(next.getTime() - 1).toISOString() : undefined
	};
}

/* ── Server events ── */

export const EVENT_FILTERS = [
	'login_failed',
	'login_success',
	'peer_banned',
	'peer_unbanned',
	'ip_banned',
	'device_approved',
	'config_changed',
	'key_created'
] as const;

/**
 * Event details as one line: "mode: all, version: 3.5". With `t` the names,
 * and the values the server writes in English, are in the console language.
 */
export function formatDetails(details: unknown, t?: T): string {
	if (details === null || details === undefined || details === '') return '';
	if (typeof details !== 'object') return String(details);
	return Object.entries(details as Record<string, unknown>)
		.filter(([, v]) => v !== '' && v !== null && v !== undefined)
		.map(([k, v]) => {
			const value = typeof v === 'object' ? JSON.stringify(v) : String(v);
			return t ? `${fieldName(k, t)}: ${fieldValue(value, t)}` : `${k}: ${value}`;
		})
		.join(', ');
}

/* ── Hardening ── */

/**
 * A Hardening check in the console language. The server sends its two
 * checks in English, with the numbers in the description; those are read
 * back out. Another check, or a description in another form, stays as sent.
 */
export function hardeningText(
	item: { id?: string; name: string; description: string },
	t: T
): { name: string; description: string } {
	const id = item.id ?? '';
	const name = (id && known(t, `security_audit.hardening_${id}`)) || item.name;
	let description: string | null = null;
	if (id === 'session_timeout') {
		const m = /after (\d+) minutes without a request and (\d+) minutes after sign-in/.exec(item.description);
		if (m)
			description = known(t, 'security_audit.hardening_session_timeout_desc', {
				idle: m[1] ?? '',
				max: m[2] ?? ''
			});
	} else if (id === 'single_session') {
		const m = /\(currently (\w+)[;)]/.exec(item.description);
		if (m) {
			const value = m[1] ?? '';
			const limit = value === 'unlimited' ? (known(t, 'security_audit.hardening_unlimited') ?? value) : value;
			description = known(t, 'security_audit.hardening_single_session_desc', { limit });
		}
	}
	return { name, description: description ?? item.description };
}

/** Long details are cut after two lines; shorter ones never get "Show all" */
export const DETAILS_CLAMP = 140;

/* ── Sessions ── */

/** "Chrome 156" and "Windows" from a browser string (either may be empty) */
export function describeUa(ua: string): { browser: string; os: string } {
	const m = (re: RegExp) => ua.match(re)?.[1] ?? '';
	let browser = '';
	if (/Edg\//.test(ua)) browser = `Edge ${m(/Edg\/(\d+)/)}`;
	else if (/OPR\//.test(ua)) browser = `Opera ${m(/OPR\/(\d+)/)}`;
	else if (/Firefox\//.test(ua)) browser = `Firefox ${m(/Firefox\/(\d+)/)}`;
	else if (/Chrome\//.test(ua))
		browser = `${/HeadlessChrome/.test(ua) ? 'Headless Chrome' : 'Chrome'} ${m(/Chrome\/(\d+)/)}`;
	else if (/Safari\//.test(ua)) browser = `Safari ${m(/Version\/(\d+)/)}`;
	let os = '';
	if (/Windows/.test(ua)) os = 'Windows';
	else if (/iPhone|iPad/.test(ua)) os = 'iOS';
	else if (/Mac OS X|Macintosh/.test(ua)) os = 'macOS';
	else if (/Android/.test(ua)) os = 'Android';
	else if (/CrOS/.test(ua)) os = 'ChromeOS';
	else if (/Linux/.test(ua)) os = 'Linux';
	return { browser: browser.trim(), os };
}

export type SessionState = 'current' | 'active' | 'ended';

export function sessionState(s: { current: boolean; active: boolean }): SessionState {
	return s.current ? 'current' : s.active ? 'active' : 'ended';
}
