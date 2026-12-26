/**
 * USB and drive access without a DOM: the five kinds of rules, the values
 * the editor shows (defaults allow everything; a limit with no number is
 * no limit, which the server stores as 0; lists are one entry per row),
 * the body each category's
 * save sends, which categories changed, the device list's search and the
 * "Rules followed" summary.
 */

import type { Compliance, RcDevice } from '#lib/api/resourceControl.ts';

export const RC_CATEGORIES = ['usb', 'optical', 'monitors', 'disks', 'quotas'] as const;
export type RcCategory = (typeof RC_CATEGORIES)[number];

/** Category name keys (resource_control.cat_<key>) and their save labels */
export const SAVE_LABEL: Readonly<Record<RcCategory, string>> = {
	usb: 'resource_control.save_usb',
	optical: 'resource_control.save_optical',
	monitors: 'resource_control.save_monitors',
	disks: 'resource_control.save_disks',
	quotas: 'resource_control.save_quotas'
};

export interface RcValues {
	usb: { storage_policy: string; whitelist: string[]; audit_log: boolean };
	optical: { policy: string; audit_log: boolean };
	monitors: {
		max_count: number | null;
		resolution: string;
		brightness_percent: number;
		power_schedule: string;
	};
	disks: {
		readonly: boolean;
		encryption_required: boolean;
		smart_monitoring: boolean;
		hidden_partitions: string[];
	};
	/** The editor shows bandwidth in Mbit/s and disk space in GB; the API takes bit/s and bytes */
	quotas: {
		cpu_limit_percent: number;
		ram_limit_percent: number;
		bandwidth_limit_mbit: number | null;
		disk_quota_gb: number | null;
		process_whitelist: string[];
	};
}

type Raw = Record<string, unknown>;
const obj = (x: unknown): Raw => (x && typeof x === 'object' && !Array.isArray(x) ? (x as Raw) : {});
const str = (x: unknown, d: string) => (typeof x === 'string' && x ? x : d);
const list = (x: unknown) => (Array.isArray(x) ? x.map(String).filter(Boolean) : []);
/** As the old page: 0 and missing values fall back (brightness 0 shows 100) */
const numOr = (x: unknown, d: number) => {
	const n = Number(x);
	return x !== null && x !== undefined && x !== '' && Number.isFinite(n) && n ? n : d;
};
/** A limit where 0 or nothing means no limit: null, so the field is empty */
const limit = (x: unknown) => numOr(x, 0) || null;
/** The editor's units: 1 Mbit/s and 1 GB, decimal */
const MBIT = 1_000_000;
const GB = 1_000_000_000;
/** A limit of the API in the editor's unit, null for no limit */
const limitIn = (x: unknown, unit: number) => {
	const n = limit(x);
	return n === null ? null : n / unit;
};

export function rcValuesFrom(policy: Raw | null): RcValues {
	const p = policy ?? {};
	const usb = obj(p.usb);
	const optical = obj(p.optical);
	const monitors = obj(p.monitors);
	const disks = obj(p.disks);
	const quotas = obj(p.quotas);
	return {
		usb: {
			storage_policy: str(usb.storage_policy, 'allowed'),
			whitelist: list(usb.whitelist),
			audit_log: usb.audit_log !== false
		},
		optical: { policy: str(optical.policy, 'allowed'), audit_log: optical.audit_log !== false },
		monitors: {
			max_count: limit(monitors.max_count),
			resolution: str(monitors.resolution, 'any'),
			brightness_percent: numOr(monitors.brightness_percent, 100),
			power_schedule: str(monitors.power_schedule, '')
		},
		disks: {
			readonly: !!disks.readonly,
			encryption_required: !!disks.encryption_required,
			smart_monitoring: !!disks.smart_monitoring,
			hidden_partitions: list(disks.hidden_partitions)
		},
		quotas: {
			cpu_limit_percent: numOr(quotas.cpu_limit_percent, 100),
			ram_limit_percent: numOr(quotas.ram_limit_percent, 100),
			bandwidth_limit_mbit: limitIn(quotas.bandwidth_limit_bps, MBIT),
			disk_quota_gb: limitIn(quotas.disk_quota_bytes, GB),
			process_whitelist: list(quotas.process_whitelist)
		}
	};
}

const entries = (list: readonly string[]) => list.map((x) => x.trim()).filter(Boolean);
/** A whole number of at least 0, or the fallback */
const int = (x: number | null, d: number) => {
	const n = Math.trunc(Number(x));
	return x !== null && Number.isFinite(n) && n >= 0 ? n : d;
};

/** A limit in the editor's unit as the API takes it: whole bits or bytes; only an empty field, 0 or less is no limit */
const limitOut = (x: number | null, unit: number) => {
	const n = Number(x);
	return Number.isFinite(n) && n > 0 ? Math.max(1, Math.round(n * unit)) : 0;
};

/** What POST .../policies/:device/<category> gets (same fields as the old page) */
export function rcBody(category: RcCategory, v: RcValues): Raw {
	switch (category) {
		case 'usb':
			return {
				storage_policy: v.usb.storage_policy,
				whitelist: entries(v.usb.whitelist),
				audit_log: v.usb.audit_log
			};
		case 'optical':
			return { policy: v.optical.policy, audit_log: v.optical.audit_log };
		case 'monitors':
			return {
				max_count: int(v.monitors.max_count, 0),
				resolution: v.monitors.resolution,
				brightness_percent: int(v.monitors.brightness_percent, 100),
				power_schedule: v.monitors.power_schedule.trim()
			};
		case 'disks':
			return {
				readonly: v.disks.readonly,
				encryption_required: v.disks.encryption_required,
				smart_monitoring: v.disks.smart_monitoring,
				hidden_partitions: entries(v.disks.hidden_partitions)
			};
		case 'quotas':
			return {
				cpu_limit_percent: int(v.quotas.cpu_limit_percent, 100),
				ram_limit_percent: int(v.quotas.ram_limit_percent, 100),
				bandwidth_limit_bps: limitOut(v.quotas.bandwidth_limit_mbit, MBIT),
				disk_quota_bytes: limitOut(v.quotas.disk_quota_gb, GB),
				process_whitelist: entries(v.quotas.process_whitelist)
			};
	}
}

/**
 * What PUT org-policy gets: the default is replaced as a whole, so it
 * carries every kind the default has and every kind changed; a kind it
 * has none of and nobody touched stays out, so it doesn't turn into a
 * rule.
 */
export function defaultRulesBody(v: RcValues, stored: Raw | null, changed: readonly RcCategory[]): Raw {
	const out: Raw = {};
	for (const c of RC_CATEGORIES) if (stored?.[c] || changed.includes(c)) out[c] = rcBody(c, v);
	return out;
}

export function changedCategories(v: RcValues, loaded: RcValues): RcCategory[] {
	return RC_CATEGORIES.filter((c) => JSON.stringify(v[c]) !== JSON.stringify(loaded[c]));
}

export function isOnline(d: Pick<RcDevice, 'online' | 'status'>): boolean {
	return d.online === true || d.status.toLowerCase() === 'online';
}

export function filterRcDevices(list: readonly RcDevice[], query: string): RcDevice[] {
	const q = query.trim().toLowerCase();
	if (!q) return [...list];
	return list.filter((d) => [d.id, d.hostname, d.platform].some((x) => x.toLowerCase().includes(q)));
}

/** What a device reports about a kind of rule: it follows it, in part, not, or it isn't supported on its system */
export const RULE_STATES = ['compliant', 'partial', 'noncompliant', 'unsupported'];

/** ["USB drives: followed", "Disks: not supported on this system"], or null when the device reports nothing */
export function rulesSummary(resources: Raw | null, t: (key: string) => string): string[] | null {
	if (!resources) return null;
	const parts = RC_CATEGORIES.filter((k) => resources[k] && resources[k] !== 'na').map((k) => {
		const s = String(resources[k]);
		const state = RULE_STATES.includes(s) ? s : 'noncompliant';
		return `${t(`resource_control.cat_${k}`)}: ${t(`resource_control.rule_state_${state}`)}`;
	});
	return parts.length ? parts : null;
}

export interface ComplianceView {
	total: number;
	compliant: number;
	nonCompliant: number;
	/** Devices with rules that have not reported on the rules they follow now */
	unreported: number;
	none: number;
	/** Per device id: the reported state of each kind of rule */
	devices: Record<string, Raw>;
	/** Per category: label key and the value text */
	rows: { key: RcCategory | string; enforced: number; total: number; pct: number | null }[];
}

export function complianceView(d: Compliance): ComplianceView {
	const nonRaw = d.non_compliant ?? d.noncompliant;
	const rows: ComplianceView['rows'] = [];
	const cats = d.categories;
	if (Array.isArray(cats)) {
		for (const c of cats as Raw[])
			rows.push({ key: String(c.key ?? ''), enforced: 0, total: 0, pct: Number(c.pct) || 0 });
	} else {
		const o = obj(cats);
		for (const k of RC_CATEGORIES) {
			const c = obj(o[k]);
			rows.push({ key: k, enforced: Number(c.enforced) || 0, total: Number(c.total) || 0, pct: null });
		}
	}
	return {
		total: d.total_devices,
		compliant: d.compliant,
		nonCompliant: Number(nonRaw) || 0,
		unreported: Number(d.unreported) || 0,
		none: d.no_policy,
		devices: Object.fromEntries(Object.entries(obj(d.devices)).map(([id, s]) => [id, obj(s)])),
		rows
	};
}
