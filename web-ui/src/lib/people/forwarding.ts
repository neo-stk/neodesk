/**
 * Audit log forwarding without a DOM (Security audit › Forwarding): the
 * syslog address in parts and back, the target form and the request it
 * makes, the events a target can take in their groups, the facility names
 * of RFC 5424, a target's state, and the sentence for a broken hash chain.
 *
 * The server (console/integrations/syslog.go) takes an address as
 * "tls://host:6514", "tcp://host:514" or "udp://host:514" and the settings
 * format, framing, header, facility, app_name, hostname, ca_pem and tls_server_name.
 */

import { eventLabel as integrationEventLabel } from '#lib/integrations/words.ts';
import type { ChainProblem } from '#lib/api/forwarding.ts';
import type { Target } from '#lib/api/integrations.ts';

type T = (key: string, params?: Record<string, string | number>) => string;

/* ── Address ── */

export type Scheme = 'tls' | 'tcp' | 'udp';
/** TLS first: it is the default */
export const SCHEMES: readonly Scheme[] = ['tls', 'tcp', 'udp'];
export const DEFAULT_PORT: Readonly<Record<Scheme, number>> = { tls: 6514, tcp: 514, udp: 514 };

export interface Address {
	scheme: Scheme;
	host: string;
	/** null: the scheme's default port */
	port: number | null;
}

const ADDRESS = /^(tls|tcp|udp):\/\/(\[[^\]\s]+\]|[^\s:/[\]@?#]+)(?::(\d{1,5}))?\/?$/i;

/** "tls://siem.example.com:6514" or "udp://[2001:db8::1]:514" in parts; null for anything else */
export function parseAddress(raw: string): Address | null {
	const m = ADDRESS.exec(String(raw ?? '').trim());
	if (!m) return null;
	const scheme = (m[1] ?? '').toLowerCase() as Scheme;
	const host = (m[2] ?? '').replace(/^\[|\]$/g, '');
	if (!host) return null;
	const port = m[3] === undefined ? null : Number(m[3]);
	if (port !== null && (port < 1 || port > 65535)) return null;
	return { scheme, host, port };
}

/** The address the server takes: the scheme's default port when none is given, an IPv6 host in brackets */
export function buildAddress(a: Address): string {
	const host = a.host.trim().replace(/^\[|\]$/g, '');
	const shown = host.includes(':') ? `[${host}]` : host;
	return `${a.scheme}://${shown}:${a.port ?? DEFAULT_PORT[a.scheme]}`;
}

/* ── Events ── */

export const AUDIT_EVENT = 'audit.entry';
export const SIGNIN_EVENTS = [
	'signin.succeeded',
	'signin.failed',
	'signin.blocked',
	'signin.locked_out',
	'signin.second_factor_required',
	'signin.second_factor_failed'
] as const;
/** What a new target gets: the audit log and every sign-in */
export const DEFAULT_EVENTS: readonly string[] = [AUDIT_EVENT, ...SIGNIN_EVENTS];

/** The event types that are neither the audit log nor a sign-in, in the server's order */
export function otherEvents(all: readonly string[]): string[] {
	const own = new Set<string>(DEFAULT_EVENTS);
	return all.filter((e) => !own.has(e) && e !== 'webhook.test');
}

/** "signin.second_factor_failed" → the key auditforward.event_signin_second_factor_failed */
export function eventKey(type: string): string {
	return `auditforward.event_${type.replace(/[^a-z0-9]+/gi, '_')}`;
}

/** An event type in words: the translation, the words of Settings ›
 * Integrations for the events this tab has none for, or the type as it is */
export function eventLabel(type: string, t: T): string {
	const key = eventKey(type);
	const text = t(key);
	return text && text !== key ? text : integrationEventLabel(type);
}

/* ── Facility (RFC 5424, section 6.2.1) ── */

export const FACILITY_NAMES: readonly string[] = [
	'kern',
	'user',
	'mail',
	'daemon',
	'auth',
	'syslog',
	'lpr',
	'news',
	'uucp',
	'cron',
	'authpriv',
	'ftp',
	'ntp',
	'log audit',
	'log alert',
	'clock',
	'local0',
	'local1',
	'local2',
	'local3',
	'local4',
	'local5',
	'local6',
	'local7'
];
export const DEFAULT_FACILITY = 13;

/** "13 (log audit)" */
export function facilityLabel(n: number): string {
	const name = FACILITY_NAMES[n];
	return name ? `${n} (${name})` : String(n);
}

/* ── Form ── */

export type Format = 'json' | 'cef';
export type Framing = 'octet' | 'newline';
export type Header = 'rfc5424' | 'rfc3164';

export interface SyslogForm {
	name: string;
	scheme: Scheme;
	host: string;
	/** As typed; empty is the scheme's default */
	port: string;
	format: Format;
	framing: Framing;
	header: Header;
	events: string[];
	facility: number;
	appName: string;
	hostname: string;
	caPem: string;
	tlsServerName: string;
	/** Send the names of transferred files and their folder (include_file_names) */
	fileNames: boolean;
}

const text = (v: unknown) => (typeof v === 'string' ? v : '');

function facilityOf(v: unknown): number {
	const n = typeof v === 'number' ? v : typeof v === 'string' && v.trim() ? Number(v) : NaN;
	return Number.isInteger(n) && n >= 0 && n <= 23 ? n : DEFAULT_FACILITY;
}

/** The form for a target, or for a new one (TLS on 6514, JSON, the audit log and the sign-ins) */
export function formFor(target: Target | null): SyslogForm {
	if (!target)
		return {
			name: '',
			scheme: 'tls',
			host: '',
			port: String(DEFAULT_PORT.tls),
			format: 'json',
			framing: 'octet',
			header: 'rfc5424',
			events: [...DEFAULT_EVENTS],
			facility: DEFAULT_FACILITY,
			appName: 'neodesk',
			hostname: '',
			caPem: '',
			tlsServerName: '',
			fileNames: false
		};
	const s = target.settings;
	const a = parseAddress(target.url);
	return {
		name: target.name,
		scheme: a?.scheme ?? 'tls',
		host: a?.host ?? '',
		port: a ? String(a.port ?? DEFAULT_PORT[a.scheme]) : String(DEFAULT_PORT.tls),
		format: s.format === 'cef' ? 'cef' : 'json',
		framing: s.framing === 'newline' ? 'newline' : 'octet',
		header: s.header === 'rfc3164' ? 'rfc3164' : 'rfc5424',
		events: [...target.events],
		facility: facilityOf(s.facility),
		appName: text(s.app_name) || 'neodesk',
		hostname: text(s.hostname),
		caPem: text(s.ca_pem),
		tlsServerName: text(s.tls_server_name),
		fileNames: s.include_file_names === true
	};
}

/**
 * The port after the scheme changed: a port that was the old scheme's
 * default (or empty) becomes the new one's; one typed by hand stays.
 */
export function portForScheme(port: string, from: Scheme, to: Scheme): string {
	const p = port.trim();
	return p === '' || p === String(DEFAULT_PORT[from]) ? String(DEFAULT_PORT[to]) : p;
}

/**
 * A whole address pasted into the host field ("tls://siem:6514") is split
 * into the fields; anything else comes back as null.
 */
export function splitPasted(host: string): Address | null {
	return /^[a-z]+:\/\//i.test(host.trim()) ? parseAddress(host) : null;
}

const PRINTABLE = /^[\x21-\x7e]*$/;
const HOST = /^[^\s/@?#[\]]+$/;

/** Keys (auditforward.*) of the values the server would refuse, by field */
export function formErrors(v: SyslogForm): Partial<Record<keyof SyslogForm, string>> {
	const e: Partial<Record<keyof SyslogForm, string>> = {};
	const name = v.name.trim();
	if (!name || [...name].length > 80) e.name = 'auditforward.error_name';
	const host = v.host.trim().replace(/^\[|\]$/g, '');
	if (!host) e.host = 'auditforward.error_host_empty';
	else if (!HOST.test(host)) e.host = 'auditforward.error_host';
	const port = v.port.trim();
	if (port && !(/^\d{1,5}$/.test(port) && Number(port) >= 1 && Number(port) <= 65535))
		e.port = 'auditforward.error_port';
	if (!v.events.length) e.events = 'auditforward.error_events';
	if (!PRINTABLE.test(v.appName.trim()) || v.appName.trim().length > 48)
		e.appName = 'auditforward.error_app_name';
	if (!PRINTABLE.test(v.hostname.trim()) || v.hostname.trim().length > 255)
		e.hostname = 'auditforward.error_hostname';
	if (v.scheme === 'tls' && v.caPem.trim() && !/-----BEGIN CERTIFICATE-----/.test(v.caPem))
		e.caPem = 'auditforward.error_ca_pem';
	return e;
}

/** The settings as the server stores them: empty values left out, the certificates only for TLS */
export function settingsOf(v: SyslogForm): Record<string, string | number | boolean> {
	const out: Record<string, string | number | boolean> = { format: v.format, facility: v.facility };
	if (v.fileNames) out.include_file_names = true;
	if (v.scheme !== 'udp' && v.framing !== 'octet') out.framing = v.framing;
	if (v.header !== 'rfc5424') out.header = v.header;
	const appName = v.appName.trim();
	const hostname = v.hostname.trim();
	if (appName) out.app_name = appName;
	if (hostname) out.hostname = hostname;
	if (v.scheme === 'tls') {
		if (v.caPem.trim()) out.ca_pem = v.caPem.trim() + '\n';
		if (v.tlsServerName.trim()) out.tls_server_name = v.tlsServerName.trim();
	}
	return out;
}

export function addressOf(v: SyslogForm): string {
	const port = v.port.trim();
	return buildAddress({ scheme: v.scheme, host: v.host, port: port ? Number(port) : null });
}

export interface CreateBody {
	kind: 'syslog';
	name: string;
	url: string;
	events: string[];
	settings: Record<string, string | number | boolean>;
}

export type PatchBody = Partial<Omit<CreateBody, 'kind'>>;

/** POST /api/integrations/targets for a new target */
export function createBody(v: SyslogForm): CreateBody {
	return {
		kind: 'syslog',
		name: v.name.trim(),
		url: addressOf(v),
		events: [...v.events],
		settings: settingsOf(v)
	};
}

const sameSet = (a: readonly string[], b: readonly string[]) =>
	a.length === b.length && new Set([...a, ...b]).size === new Set(a).size;

function normal(settings: Readonly<Record<string, unknown>>): string {
	const keep = Object.entries(settings)
		.filter(
			([key, val]) =>
				val !== '' &&
				val !== null &&
				val !== undefined &&
				!(key === 'framing' && val === 'octet') &&
				!(key === 'include_file_names' && val === false) &&
				!(key === 'header' && val === 'rfc5424')
		)
		.map(
			([k, val]) => [k, k === 'facility' ? Number(val) : k === 'ca_pem' ? String(val).trim() : val] as const
		)
		.sort(([a], [b]) => (a < b ? -1 : 1));
	return JSON.stringify(keep);
}

/**
 * PATCH /api/integrations/targets/{id}: only what changed. The settings go
 * whole (the server replaces them) when any of them changed; an empty body
 * means nothing changed.
 */
export function patchBody(target: Target, v: SyslogForm): PatchBody {
	const out: PatchBody = {};
	const full = createBody(v);
	if (full.name !== target.name) out.name = full.name;
	if (full.url !== target.url) out.url = full.url;
	if (!sameSet(full.events, target.events)) out.events = full.events;
	const settings = { format: 'json', facility: DEFAULT_FACILITY, app_name: 'neodesk', ...target.settings };
	const wanted = { app_name: 'neodesk', ...full.settings };
	if (normal(wanted) !== normal(settings)) out.settings = full.settings;
	return out;
}

/** The field a refusal of the server (code invalid_<field>) belongs on */
export function fieldOfCode(code: string | null): keyof SyslogForm | null {
	switch (code) {
		case 'invalid_name':
			return 'name';
		case 'invalid_url':
			return 'host';
		case 'invalid_events':
			return 'events';
		default:
			return null;
	}
}

/* ── A target's state ── */

export type TargetState = 'off' | 'off_failures' | 'off_gone' | 'failing' | 'delivering' | 'waiting';

export function targetState(x: Target): TargetState {
	if (!x.enabled) {
		if (x.disabled_reason === 'failures') return 'off_failures';
		if (x.disabled_reason === 'gone') return 'off_gone';
		return 'off';
	}
	if (x.failures > 0 || (x.last_failure_at > 0 && x.last_failure_at > x.last_success_at)) return 'failing';
	if (x.last_success_at > 0) return 'delivering';
	return 'waiting';
}

export const STATE_TONE: Readonly<
	Record<TargetState, 'good' | 'waiting' | 'neutral' | 'warning' | 'danger'>
> = {
	off: 'neutral',
	off_failures: 'danger',
	off_gone: 'danger',
	failing: 'warning',
	delivering: 'good',
	waiting: 'waiting'
};

/** When the state began, for "failing since" and "last delivered" (ms, 0 for none) */
export function stateSince(x: Target): number {
	const s = targetState(x);
	if (s === 'failing') return x.failing_since || x.last_failure_at;
	if (s === 'delivering') return x.last_success_at;
	return 0;
}

/* ── Hash chain ── */

export const CHAIN_REASONS = ['changed', 'missing_before', 'account_changed', 'out_of_order'] as const;

/** The first entry that doesn't fit, in a sentence of the console language that names it */
export function problemText(p: ChainProblem, t: T): string {
	if ((CHAIN_REASONS as readonly string[]).includes(p.reason)) {
		const key = `auditforward.reason_${p.reason}`;
		const said = t(key, { id: p.id, seq: p.seq });
		if (said && said !== key) return said;
	}
	const key = 'auditforward.reason_other';
	const said = t(key, { id: p.id, seq: p.seq, message: p.message });
	return said && said !== key ? said : p.message;
}

/* ── Retention ── */

/** The days as typed: a whole number from 0 to max, or null */
export function parseDays(raw: string | number, max: number): number | null {
	const s = String(raw).trim();
	if (!/^\d+$/.test(s)) return null;
	const n = Number(s);
	return n <= max ? n : null;
}
