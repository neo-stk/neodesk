/**
 * The device panel's rules without a DOM: which tabs, views, actions and
 * footer buttons a person gets for a device, what an edit changes, and how
 * the panel reads the loose data devices send (system info, the agent's
 * inventory report, live views, availability). Same rules as the old panel
 * (public/js/deviceDetail.js); unit tested in tests/unit/device-panel.test.ts.
 */

import type { DeviceDetail } from '#lib/api/devices.ts';
import type { AvailabilityEvent } from '#lib/api/device-agent.ts';
import { dayStart, parseDate, shiftDay } from '#lib/i18n/format.ts';
import { deviceState, isHeadless, isMesh, opensSignedOutShell, type DeviceLike } from './model.ts';
import type { Fact } from '#lib/ui/Facts.svelte';

type Can = (permission: string) => boolean;
type Obj = Record<string, unknown>;

const obj = (v: unknown): Obj => (v && typeof v === 'object' && !Array.isArray(v) ? (v as Obj) : {});
const arr = (v: unknown): unknown[] => (Array.isArray(v) ? v : []);
const str = (v: unknown): string => (typeof v === 'string' ? v : typeof v === 'number' ? String(v) : '');
const num = (v: unknown): number | null => {
	if (v === null || v === undefined || v === '') return null;
	const n = Number(v);
	return Number.isFinite(n) ? n : null;
};

/** The panel's view of a device: the detail record, or a list row while it loads */
export type PanelDevice = DeviceLike & Partial<DeviceDetail>;

/* ── Telemetry snapshots ── */

export interface Snapshot {
	status: string;
	collectedAt: string;
	data: Obj;
}

export function snapshot(d: PanelDevice, kind: string): Snapshot | null {
	const snaps = obj(obj(d.telemetry).snapshots);
	const s = snaps[kind];
	if (!s || typeof s !== 'object') return null;
	const o = s as Obj;
	return { status: str(o.status), collectedAt: str(o.collected_at), data: obj(o.data) };
}

/** What a pending live view waits for: the device online, or a newer snapshot of the view */
export interface WaitMark {
	online: boolean;
	collectedAt: string;
}

export function waitMark(d: PanelDevice, view: LiveView): WaitMark {
	return { online: deviceState(d) === 'online', collectedAt: snapshot(d, view)?.collectedAt ?? '' };
}

export function identityOf(d: PanelDevice): Obj {
	return snapshot(d, 'identity')?.data ?? {};
}

/** The incoming-only Companion SKU, including builds without the managed flag. */
export function isCompanion(identity: Obj): boolean {
	if (identity.product_sku === 'neodesk-companion' || identity.product_sku === 'neodesk-support') return true;
	if (identity.product_sku === 'neodesk-desktop') return false;
	return identity.conn_mode === 'incoming-only';
}

export function fleetRestrictionOf(d: PanelDevice): string {
	return str(obj(d.telemetry).fleet_restriction);
}

const STALLED = ['rejected', 'unsealed', 'missing'] as const;

/** Why an online computer sends no reports, and when the last one came; null when it does */
export function reportsStalled(d: PanelDevice): { reason: (typeof STALLED)[number]; since: string } | null {
	const o = obj(obj(d.telemetry).reports_stalled);
	const reason = STALLED.find((r) => r === o.reason);
	return reason && deviceState(d) === 'online' ? { reason, since: str(o.since) } : null;
}

const UPDATE_STATES = ['waiting', 'updating', 'rolled_back', 'failed', 'cannot_update'] as const;

/** How the update of NeoDesk Headless stands, in the string key of its line; null while there is nothing to say */
export function headlessUpdate(d: PanelDevice): { key: string; version: string; reason: string } | null {
	const o = obj(obj(d.telemetry).headless_update);
	const state = UPDATE_STATES.find((s) => s === o.state);
	if (!state) return null;
	const version = str(o.version);
	// The sentence says itself what a waiting update waits for
	const reason = state === 'waiting' ? '' : str(o.reason);
	const word = state === 'failed' && !version ? 'failed_plain' : state;
	return { key: `device_detail.headless_state_${word}`, version, reason };
}

const REQUEST_STATES = [
	'queued',
	'no_answer',
	'refused',
	'started',
	'waiting',
	'updating',
	'done',
	'unchanged',
	'newest'
] as const;
const WAITS_FOR = ['session', 'terminal', 'task', 'audit_record'];
const REFUSALS = ['not_elevated', 'no_self_update', 'command_not_supported'];

/** The last "Update now" of a device; null when it was never asked or there is nothing more to say */
function updateRequest(d: PanelDevice): { state: (typeof REQUEST_STATES)[number]; request: Obj } | null {
	const request = obj(obj(obj(d.telemetry).headless_update_now).request);
	const state = REQUEST_STATES.find((s) => s === request.state);
	return state ? { state, request } : null;
}

/** NeoDesk Headless that updates itself when asked, and isn't at it already */
export function canUpdateNow(d: PanelDevice, can: Can): boolean {
	const state = updateRequest(d)?.state ?? '';
	return (
		obj(obj(d.telemetry).headless_update_now).available === true &&
		!d.soft_deleted &&
		!d.banned &&
		!d.remote_target &&
		can('device.edit') &&
		!['queued', 'started', 'waiting', 'updating'].includes(state)
	);
}

/** One line on the update of NeoDesk Headless: its string key, and what fills it */
export interface UpdateLine {
	key: string;
	version?: string;
	/** The device's own words, in English */
	reason?: string;
	/** String keys of what was open when the device answered */
	open?: string[];
}

/** What the Hardware tab says of the update: how "Update now" stands, and what the device reports itself */
export function updateLines(d: PanelDevice): UpdateLine[] {
	const report = headlessUpdate(d);
	const asked = updateRequest(d);
	if (!asked) return report ? [report] : [];
	const { state, request } = asked;
	const live = obj(obj(d.telemetry).headless_update).state;
	const code = REFUSALS.find((c) => c === request.code);
	const line: UpdateLine = {
		key: `device_detail.update_now_${state}${state === 'refused' && code ? `_${code}` : ''}`
	};
	const open =
		state === 'waiting'
			? WAITS_FOR.filter((w) => arr(request.waits_for).includes(w)).map(
					(w) => `device_detail.update_now_wait_${w}`
				)
			: [];
	// The report names the version, so it stands for the same word of the request
	if (report && (state === live || state === 'unchanged')) return [{ ...report, open }];
	const running = report && (live === 'waiting' || live === 'updating');
	return running ? [{ ...line, open }, report] : [{ ...line, open }];
}

export function canRunManagedFleetTask(d: PanelDevice, can: Can): boolean {
	const identity = identityOf(d);
	return (
		isCompanion(identity) &&
		identity.companion === true &&
		!d.soft_deleted &&
		!d.banned &&
		!d.remote_target &&
		can('org.manage_devices')
	);
}

/* ── Status ── */

export interface PanelStatus {
	tone: string;
	/** String key of the word */
	key: string;
	/** String key of the explanation on hover */
	titleKey?: string;
}

/** Deleted and banned win; an online device shows its tier (degraded, critical) */
export function panelStatus(d: PanelDevice): PanelStatus {
	const state = deviceState(d);
	if (state === 'deleted') return { tone: 'neutral', key: 'devices.deleted_badge' };
	if (state === 'disabled') return { tone: 'neutral', key: 'devices.remote_disabled_badge' };
	if (state === 'banned') return { tone: 'danger', key: 'status.banned' };
	if (state === 'online') {
		const tier = String(d.status_tier || 'online').toLowerCase();
		if (tier === 'degraded') return { tone: 'warning', key: 'device_detail.availability_status_degraded' };
		if (tier === 'critical') return { tone: 'danger', key: 'device_detail.availability_status_critical' };
		return { tone: 'good', key: 'status.online' };
	}
	if (state === 'paused') return { tone: 'neutral', key: 'network.status_paused' };
	if (state === 'no_signal')
		return { tone: 'warning', key: 'status.no_signal', titleKey: 'devices.no_signal_tooltip' };
	return { tone: 'neutral', key: 'status.offline' };
}

/** "This device is banned": the string key, who banned it and when (either may be unknown) */
export function banLine(d: PanelDevice): { key: string; user: string; at: Date | null } {
	const at = parseDate(d.banned_at);
	const user = String(d.banned_by ?? '').trim();
	const key =
		at && user
			? 'device_detail.banned_on_by'
			: at
				? 'device_detail.banned_on'
				: user
					? 'device_detail.banned_by'
					: 'device_detail.banned_unknown';
	return { key, user, at };
}

/* ── Tabs and views ── */

export type PanelTab =
	'overview' | 'hardware' | 'metrics' | 'live' | 'tags' | 'fields' | 'security' | 'actions';
export type LiveView = 'services' | 'processes' | 'events' | 'activity' | 'files';

/**
 * The agent's views. Available on a managed Companion and the full client.
 * RDP/VNC targets and deleted devices have no live views.
 * Files needs agent.files, Files on NeoDesk agents (its route does).
 */
export function liveViews(d: PanelDevice, can: Can): LiveView[] {
	const identity = identityOf(d);
	if (d.remote_target || d.soft_deleted || (isCompanion(identity) && identity.companion !== true)) return [];
	const views: LiveView[] = ['services', 'processes', 'events', 'activity'];
	if (can('agent.files')) views.push('files');
	return views;
}

/**
 * Tabs in order. RDP/VNC targets have no client to report hardware, usage
 * or live data, so they get Overview, Tags and notes, and Actions. Fields
 * shows when the device has a device field the person sees (hasFields);
 * RDP/VNC targets have none.
 */
export function panelTabs(d: PanelDevice, can: Can, hasFields = false, agentSyncEnabled = false): PanelTab[] {
	const tabs: PanelTab[] = ['overview'];
	if (!d.remote_target) tabs.push('hardware', 'metrics');
	if (liveViews(d, can).length) tabs.push('live');
	tabs.push('tags');
	if (hasFields && !d.remote_target) tabs.push('fields');
	if (agentSyncEnabled && can('device.security_view') && !d.remote_target && !d.soft_deleted)
		tabs.push('security');
	if (actionCount(panelActions(d, can)) > 0) tabs.push('actions');
	return tabs;
}

/* ── Actions ── */

export type ActionId =
	| 'connect-web'
	| 'connect-desktop'
	| 'connect-rustdesk'
	| 'cdap-viewer'
	| 'guest-access'
	| 'mesh-terminal'
	| 'mesh-files'
	| 'mesh-run-command'
	| 'mesh-link-peer'
	| 'mesh-share'
	| 'mesh-port-tcp'
	| 'mesh-port-udp'
	| 'mesh-power-wake'
	| 'mesh-power-sleep'
	| 'mesh-power-reset'
	| 'mesh-power-off'
	| 'edit'
	| 'edit-target'
	| 'run-task'
	| 'groups'
	| 'access-policy'
	| 'signin'
	| 'device-password'
	| 'change-id'
	| 'issue-token'
	| 'ban'
	| 'unban'
	| 'delete'
	| 'delete-target'
	| 'restore'
	| 'permanent-delete'
	| 'shell-terminal'
	| 'shell-files'
	| 'shell-user'
	| 'update-now';

export interface PanelActions {
	connect: ActionId[];
	mesh: ActionId[];
	/** The support agent's limits are shown instead of management actions */
	support: boolean;
	manage: ActionId[];
	danger: ActionId[];
	/** A deleted device: restore or delete for good */
	deleted: ActionId[];
}

export function meshOnline(d: PanelDevice): boolean {
	return isMesh(d) && !!(d.mesh_connected || d.online);
}

/**
 * The Actions tab: the old panel's actions plus the ones the list's row
 * menu had (viewers, guest link, MeshAgent tools, groups, access policy),
 * so every page with the panel offers them. Same checks as actions.svelte.ts.
 */
export function panelActions(d: PanelDevice, can: Can): PanelActions {
	const out: PanelActions = { connect: [], mesh: [], support: false, manage: [], danger: [], deleted: [] };
	if (d.soft_deleted) {
		if (!d.remote_target && can('device.delete')) out.deleted.push('restore', 'permanent-delete');
		return out;
	}
	if (d.remote_target) {
		// A switched-off target takes no connections until it is on again
		if (!d.disabled && can('remote_target.connect')) out.connect.push('connect-web');
		if (can('remote_target.edit')) out.manage.push('edit-target');
		if (can('device.edit')) out.manage.push('groups');
		if (can('remote_target.delete')) out.danger.push('delete-target');
		return out;
	}
	const connect = can('device.connect');
	// A server without a desktop takes a terminal and its files, no screen (A282)
	if (isHeadless(d)) {
		if (can('device.shell')) out.connect.push('shell-terminal', 'shell-files');
	} else {
		if (connect) out.connect.push('connect-web', 'connect-desktop', 'connect-rustdesk', 'cdap-viewer');
		if (can('guest.create')) out.connect.push('guest-access');
		if (opensSignedOutShell(d) && can('device.shell')) {
			out.connect.push('shell-terminal');
			// Open a shell alone opens the files of a Mac only while nobody is
			// signed in there
			if (connect || d.service_key?.approved?.nobody_signed_in) out.connect.push('shell-files');
			if (can('device.edit')) out.manage.push('shell-user');
		}
	}

	if (isCompanion(identityOf(d))) {
		out.support = true;
		if (can('org.edit')) out.manage.push('access-policy');
		if (canRunManagedFleetTask(d, can)) out.manage.push('run-task');
		return out;
	}

	if (meshOnline(d)) {
		if (can('mesh.terminal')) out.mesh.push('mesh-terminal');
		if (can('mesh.files') && connect) out.mesh.push('mesh-files');
		if (can('mesh.terminal')) out.mesh.push('mesh-run-command');
		if (can('cdap.command')) out.mesh.push('mesh-link-peer');
		if (connect && can('guest.create')) out.mesh.push('mesh-share');
		if (connect) out.mesh.push('mesh-port-tcp', 'mesh-port-udp');
		if (can('mesh.power'))
			out.mesh.push('mesh-power-wake', 'mesh-power-sleep', 'mesh-power-reset', 'mesh-power-off');
	} else if (isMesh(d) && can('mesh.power')) {
		out.mesh.push('mesh-power-wake');
	}

	if (can('device.edit')) out.manage.push('edit', 'groups');
	if (isHeadless(d) && can('device.edit') && can('device.shell')) out.manage.push('shell-user');
	if (canUpdateNow(d, can)) out.manage.push('update-now');
	// The organization policy's kind of right: admins with org.edit (A279)
	if (can('org.edit') && !d.remote_target) out.manage.push('access-policy');
	if (can('device.signin_manage') && !d.remote_target) out.manage.push('signin');
	if (
		!d.remote_target &&
		(can('device.password_set') || can('device.password_view') || can('device.password_use'))
	)
		out.manage.push('device-password');
	if (can('device.change_id')) out.manage.push('change-id');
	if (can('device.edit') && !d.banned) out.manage.push('issue-token');
	if (can('device.ban')) out.manage.push(d.banned ? 'unban' : 'ban');
	if (can('device.delete')) out.danger.push('delete');
	return out;
}

export function actionCount(a: PanelActions): number {
	return (
		a.connect.length +
		a.mesh.length +
		a.manage.length +
		a.danger.length +
		a.deleted.length +
		(a.support ? 1 : 0)
	);
}

/* ── Footer ── */

/**
 * The footer has three slots that keep their place and size in both modes:
 *   start:  Edit    → Save       (Edit opens the RDP/VNC sheet for a target)
 *   second: Connect → Cancel
 *   end:    Close   → (empty; Cancel when there is no Connect slot)
 * A slot is as wide as the wider of its two buttons, so nothing moves when
 * the mode changes. `edit` false leaves the first slot out, `connect` false
 * the second; the Close slot is always there.
 */
export interface FooterSlots {
	/** In-place editing (display name, user, note, folder, tags) */
	edit: boolean;
	/** Edit opens the RDP/VNC target sheet instead */
	editTarget: boolean;
	connect: boolean;
	/** The second slot opens a terminal instead (a device without a desktop) */
	terminal?: boolean;
}

export function footerSlots(d: PanelDevice, can: Can): FooterSlots {
	const deleted = !!d.soft_deleted;
	const target = !!d.remote_target;
	return {
		edit: !deleted && !target && !isCompanion(identityOf(d)) && can('device.edit'),
		editTarget: !deleted && target && can('remote_target.edit'),
		connect:
			!deleted &&
			(target
				? !d.disabled && can('remote_target.connect')
				: isHeadless(d)
					? can('device.shell')
					: can('device.connect')),
		...(!deleted && isHeadless(d) ? { terminal: true } : {})
	};
}

/* ── Edit mode ── */

export interface EditValues {
	display_name: string;
	user: string;
	note: string;
	/** Folder id as text, '' for none (a select's value) */
	folder: string;
	tags: string[];
	/** A tag typed but not added yet: saved too */
	tagInput: string;
}

export function editValuesOf(d: PanelDevice): EditValues {
	return {
		display_name: d.display_name ?? '',
		user: d.username ?? '',
		note: d.note ?? '',
		folder: d.folder_id ? String(d.folder_id) : '',
		tags: [...(d.tags ?? [])],
		tagInput: ''
	};
}

export const TAG_MAX = 50;

/** True when the tag is on the list already (case does not matter) */
export function hasTag(tags: readonly string[], tag: string): boolean {
	const t = tag.trim().toLowerCase();
	return tags.some((x) => x.toLowerCase() === t);
}

export interface EditChanges {
	/** PATCH /api/devices/:id with only the fields that changed (empty: no call) */
	fields: { display_name?: string; user?: string; note?: string };
	/** PUT /api/devices/:id/tags when the tags changed, else null */
	tags: string[] | null;
	/** PATCH /api/devices/:id/folder when the folder changed (null: no folder), else undefined */
	folderId?: number | null;
}

const sameSet = (a: readonly string[], b: readonly string[]) =>
	a.length === b.length && [...a].sort().join('\n') === [...b].sort().join('\n');

/**
 * What a save sends: only what differs from the device as loaded. Text is
 * trimmed (the server trims too), a typed tag counts as added, and the
 * folder compares as a number (none = no folder).
 */
export function editChanges(before: EditValues, after: EditValues): EditChanges {
	const out: EditChanges = { fields: {}, tags: null };
	for (const key of ['display_name', 'user', 'note'] as const) {
		const next = after[key].trim();
		if (next !== before[key].trim()) out.fields[key] = next;
	}
	const typed = after.tagInput.trim();
	const tags = typed && !hasTag(after.tags, typed) ? [...after.tags, typed] : [...after.tags];
	if (!sameSet(tags, before.tags)) out.tags = tags;
	const from = Number(before.folder) || null;
	const to = Number(after.folder) || null;
	if (from !== to) out.folderId = to;
	return out;
}

export function hasChanges(c: EditChanges): boolean {
	return Object.keys(c.fields).length > 0 || c.tags !== null || c.folderId !== undefined;
}

/* ── System info (Hardware tab) ── */

function parseJsonList(v: unknown): unknown[] {
	if (Array.isArray(v)) return v;
	if (typeof v !== 'string' || !v) return [];
	try {
		const parsed: unknown = JSON.parse(v);
		return Array.isArray(parsed) ? parsed : [];
	} catch {
		return [];
	}
}

export interface SysInfo {
	hostname: string;
	username: string;
	osFull: string;
	platform: string;
	version: string;
	vendor: string;
	domain: string;
	cpu: string;
	memory: string;
	cpuName: string;
	cpuCores: number | null;
	cpuGhz: number | null;
	memoryBytes: number | null;
	displays: { name: string; width: number | null; height: number | null }[];
	encoders: string[];
	/** The hardware snapshot's read result when it isn't "ok" */
	readStatus: string;
}

/** The client's system info, or the hardware snapshot when there is none; null when neither */
export function sysinfoOf(d: PanelDevice): SysInfo | null {
	const hw = snapshot(d, 'hardware');
	const raw = d.sysinfo ? obj(d.sysinfo) : hw ? hw.data : null;
	if (!raw) return null;
	// The console's system info and the client's hardware snapshot both
	// give the total memory in bytes
	const memoryBytes = num(raw.memory_bytes);
	const displays = parseJsonList(raw.displays_json ?? raw.displays).map((x, i) => {
		const o = obj(x);
		// Width and height come from the remote client: numbers only
		const width = num(o.width ?? o.w);
		const height = num(o.height ?? o.h);
		return { name: str(o.name) || `#${i + 1}`, width, height };
	});
	const encoders = parseJsonList(raw.encoding_json ?? raw.encoding)
		.map((e) => (typeof e === 'string' ? e : str(obj(e).name) || str(obj(e).codec) || JSON.stringify(e)))
		.filter(Boolean);
	return {
		hostname: str(raw.hostname),
		username: str(raw.username),
		osFull: str(raw.os_full),
		platform: str(raw.platform),
		version: str(raw.version),
		vendor: str(raw.vendor),
		domain: str(raw.domain),
		cpu: str(raw.cpu),
		// As text only without the bytes, so it isn't shown twice
		memory: memoryBytes ? '' : str(raw.memory),
		cpuName: str(raw.cpu_name),
		cpuCores: num(raw.cpu_cores),
		cpuGhz: num(raw.cpu_freq_ghz),
		memoryBytes,
		displays,
		encoders,
		readStatus: hw && hw.status && hw.status !== 'ok' ? hw.status : ''
	};
}

/* ── The agent's inventory report ── */

export interface InventoryDisk {
	name: string;
	device: string;
	removable: boolean;
	fs: string;
	total: number;
	used: number | null;
}

export interface InventoryApp {
	name: string;
	version: string;
	publisher: string;
	installed: string;
	/** Lower-case text the program search looks through */
	search: string;
}

export interface InventoryView {
	cpuBrand: string;
	cores: number | null;
	physicalCores: number | null;
	cpuLoad: number | null;
	memoryTotal: number;
	memoryUsed: number;
	architecture: string;
	disks: InventoryDisk[];
	nics: { name: string; mac: string; ips: string[] }[];
	osName: string;
	osVersion: string;
	kernel: string;
	uptimeSeconds: number | null;
	collectedAt: string;
	receivedAt: string;
	apps: InventoryApp[];
}

const GB = 1024 ** 3;

function diskSizes(disk: Obj): { total: number; used: number | null } {
	const total = disk.total_bytes != null ? Number(disk.total_bytes) || 0 : (Number(disk.total_gb) || 0) * GB;
	let used: number | null =
		disk.used_bytes != null
			? Number(disk.used_bytes)
			: disk.used_gb != null
				? (Number(disk.used_gb) || 0) * GB
				: null;
	if (used === null && disk.available_bytes != null && total) used = total - Number(disk.available_bytes);
	if (used === null && disk.free_bytes != null && total) used = total - Number(disk.free_bytes);
	return { total, used: used === null || !Number.isFinite(used) ? null : used };
}

/** The report's facts, disks, adapters and programs, whatever agent version sent it */
export function inventoryView(data: Obj): InventoryView {
	const hw = data.hardware && typeof data.hardware === 'object' ? obj(data.hardware) : data;
	const sw = obj(data.software);
	const tel = obj(data.telemetry);
	const cpu = hw.cpu && typeof hw.cpu === 'object' ? obj(hw.cpu) : { brand: hw.cpu ?? data.cpu };
	const mem = obj(hw.memory);

	const cpuLoad =
		typeof tel.cpu_usage_percent === 'number' && tel.received_at
			? tel.cpu_usage_percent
			: typeof cpu.usage_percent === 'number'
				? cpu.usage_percent
				: null;
	const telTotal = Number(tel.memory_total_bytes) || 0;
	const memoryTotal = telTotal || Number(mem.total_bytes) || Number(data.memory_total_bytes) || 0;
	const memoryUsed = telTotal
		? Number(tel.memory_used_bytes) || 0
		: Number(mem.used_bytes) || Number(data.memory_used_bytes) || 0;

	const disks = arr(hw.disks).map((x) => {
		const disk = obj(x);
		const { total, used } = diskSizes(disk);
		const name = str(disk.mount_point) || str(disk.device) || str(disk.name) || '?';
		const device = str(disk.device);
		return {
			name,
			device: device && device !== name ? device : '',
			removable: !!disk.removable,
			fs: str(disk.filesystem) || str(disk.fs_type),
			total,
			used
		};
	});
	const nics = arr(hw.network_interfaces).map((x) => {
		const n = obj(x);
		return { name: str(n.name) || '?', mac: str(n.mac), ips: arr(n.ip_addresses).map(str).filter(Boolean) };
	});
	const apps = arr(sw.apps)
		.map((x) => {
			const a = obj(x);
			const name = str(a.name);
			const version = str(a.version);
			const publisher = str(a.publisher);
			return {
				name: name || '?',
				version,
				publisher,
				installed: str(a.installed_at) || str(a.install_date),
				search: [name, version, publisher].join(' ').toLowerCase()
			};
		})
		.sort((a, b) => a.name.localeCompare(b.name));
	return {
		cpuBrand: str(cpu.brand),
		cores: num(cpu.logical_cores ?? cpu.cores ?? data.cpu_cores),
		physicalCores: num(cpu.physical_cores),
		cpuLoad,
		memoryTotal,
		memoryUsed,
		architecture: str(hw.architecture),
		disks,
		nics,
		osName: str(hw.os_name) || str(data.os),
		osVersion: str(hw.os_version),
		kernel: str(hw.kernel),
		uptimeSeconds: num(tel.uptime_seconds ?? hw.uptime_secs ?? hw.uptime ?? data.uptime),
		collectedAt: str(data.collected_at),
		receivedAt: str(data.received_at),
		apps
	};
}

/** Programs whose name, version or publisher contain the query */
export function filterApps(apps: readonly InventoryApp[], query: string): InventoryApp[] {
	const q = query.trim().toLowerCase();
	return q ? apps.filter((a) => a.search.includes(q)) : [...apps];
}

/* ── Live views ── */

const listOf = (data: unknown, key: string): unknown[] => (Array.isArray(data) ? data : arr(obj(data)[key]));

export interface Service {
	name: string;
	displayName: string;
	status: string;
	startType: string;
}

export function servicesOf(data: unknown): Service[] {
	return listOf(data, 'services')
		.slice(0, 500)
		.map((x) => {
			const s = obj(x);
			const name = str(s.name);
			return {
				name,
				displayName: str(s.display_name) || name,
				status: str(s.status),
				startType: str(s.start_type)
			};
		});
}

export interface Process {
	pid: number | null;
	name: string;
	user: string;
	cpu: number;
	memoryBytes: number;
}

/** Busiest first, at most 200 */
export function processesOf(data: unknown): Process[] {
	return listOf(data, 'processes')
		.map((x) => {
			const p = obj(x);
			return {
				pid: num(p.pid),
				name: str(p.name),
				user: str(p.user),
				cpu: num(p.cpu_percent) ?? 0,
				memoryBytes: num(p.memory_bytes) ?? 0
			};
		})
		.sort((a, b) => b.cpu - a.cpu)
		.slice(0, 200);
}

export interface AgentEvent {
	time: string;
	source: string;
	message: string;
	level: 'error' | 'warning' | 'info';
	/** The whole record, for the details */
	detail: string;
}

export function eventsOf(data: unknown): AgentEvent[] {
	return listOf(data, 'events')
		.slice(0, 500)
		.map((x) => {
			const e = obj(x);
			const level = str(e.level).toLowerCase();
			return {
				time: str(e.time),
				source: str(e.source) || str(e.facility),
				message: str(e.message),
				level:
					level === 'error' || level === 'critical'
						? 'error'
						: level === 'warning' || level === 'warn'
							? 'warning'
							: 'info',
				detail: JSON.stringify(e, null, 2)
			};
		});
}

export interface ActivityItem {
	name: string;
	seconds: number;
	/** Share of the busiest program, 0..100 */
	share: number;
}

/** Longest used first, at most 50 */
export function activityOf(data: unknown): ActivityItem[] {
	const items = listOf(data, 'apps')
		.map((x) => {
			const a = obj(x);
			return { name: str(a.name) || str(a.app), seconds: num(a.seconds) ?? 0 };
		})
		.sort((a, b) => b.seconds - a.seconds)
		.slice(0, 50);
	const max = Math.max(1, items[0]?.seconds ?? 1);
	return items.map((a) => ({ ...a, share: Math.min(100, (a.seconds / max) * 100) }));
}

export interface FileEntry {
	name: string;
	path: string;
	dir: boolean;
	size: number;
}

export interface Folder {
	path: string;
	parent: string;
	entries: FileEntry[];
}

export function filesOf(data: unknown, fallbackPath: string): Folder {
	const o = obj(data);
	return {
		path: str(o.path) || fallbackPath,
		parent: str(o.parent),
		entries: listOf(data, 'entries')
			.slice(0, 1000)
			.map((x) => {
				const e = obj(x);
				return { name: str(e.name), path: str(e.path), dir: !!e.is_dir, size: num(e.size_bytes) ?? 0 };
			})
	};
}

/** The file name at the end of a path (either slash) */
export function baseName(path: string): string {
	return path.split(/[\\/]/).pop() || 'download';
}

/* ── Availability history ── */

/** When hour of the day starts in the reader's time zone */
export function dayDate(day: string, hour = 0): Date {
	return dayStart(day, { hour }) ?? new Date(NaN);
}

export { shiftDay };

export const AVAIL_STATES = ['ONLINE', 'DEGRADED', 'CRITICAL', 'OFFLINE'] as const;
export type AvailState = (typeof AVAIL_STATES)[number];

export interface AvailSpan {
	from: number;
	to: number;
	status: string;
}

export interface AvailStrip {
	start: number;
	end: number;
	/** min(end, now): the day is drawn up to here */
	until: number;
	spans: AvailSpan[];
	/** Milliseconds per known state, for the legend */
	totals: Partial<Record<AvailState, number>>;
}

/**
 * One day as spans of state. Before the first change the device was in that
 * change's "from" state; with no change at all, its current state held since
 * midnight. Null for a day that hasn't started.
 */
export function availabilityStrip(
	day: string,
	events: readonly AvailabilityEvent[],
	now: number,
	current: string
): AvailStrip | null {
	const start = dayDate(day).getTime();
	const end = dayDate(shiftDay(day, 1)).getTime();
	const until = Math.min(end, now);
	if (!(until > start)) return null;
	const changes = events
		.map((ev) => {
			const at = parseDate(ev.created_at);
			return at
				? {
						t: at.getTime(),
						from: (ev.from_status ?? '').toUpperCase(),
						to: (ev.to_status ?? '').toUpperCase()
					}
				: null;
		})
		.filter((c): c is { t: number; from: string; to: string } => c !== null)
		.sort((a, b) => a.t - b.t);
	let state = changes[0]?.from ?? current.toUpperCase();
	const spans: AvailSpan[] = [];
	let t = start;
	for (const c of changes) {
		const at = Math.min(Math.max(c.t, start), until);
		if (at > t) spans.push({ from: t, to: at, status: state });
		t = Math.max(t, at);
		state = c.to;
	}
	if (until > t) spans.push({ from: t, to: until, status: state });
	const totals: AvailStrip['totals'] = {};
	for (const s of spans) {
		if ((AVAIL_STATES as readonly string[]).includes(s.status)) {
			const k = s.status as AvailState;
			totals[k] = (totals[k] ?? 0) + (s.to - s.from);
		}
	}
	return { start, end, until, spans, totals };
}

/** The device's state for a day without changes */
export function currentAvailState(d: PanelDevice): string {
	return d.online ? String(d.status_tier || 'ONLINE').toUpperCase() : 'OFFLINE';
}

/* ── Usage history (heartbeat samples) ── */

export interface UsageSample {
	t: number;
	cpu: number | null;
	memory: number | null;
	disk: number | null;
	/** Bits per second received and sent (network rates are bits); only NeoDesk clients send them */
	netRx: number | null;
	netTx: number | null;
}

export function usageSamples(history: unknown): UsageSample[] {
	return arr(history)
		.map((x) => {
			const s = obj(x);
			const at = parseDate(s.at);
			// The server sends bits per second; the panel shows bytes per second
			return at
				? {
						t: at.getTime(),
						cpu: num(s.cpu_percent),
						memory: num(s.memory_percent),
						disk: num(s.disk_percent),
						netRx: num(s.received_bps),
						netTx: num(s.transmitted_bps)
					}
				: null;
		})
		.filter((s): s is UsageSample => s !== null)
		.sort((a, b) => a.t - b.t);
}

type Range = [number, number] | null;

export interface UsageChart {
	/** Sample times; null where a gap breaks the lines */
	times: (number | null)[];
	cpu: (number | null)[];
	memory: (number | null)[];
	disk: (number | null)[];
	netRx: (number | null)[];
	netTx: (number | null)[];
	range: { cpu: Range; memory: Range; disk: Range; netRx: Range; netTx: Range };
	/** Some sample has a network rate: the network chart shows */
	hasNetwork: boolean;
	crossesDay: boolean;
}

function range(values: (number | null)[]): Range {
	const v = values.filter((x): x is number => x !== null);
	return v.length ? [Math.min(...v), Math.max(...v)] : null;
}

const SERIES = ['cpu', 'memory', 'disk', 'netRx', 'netTx'] as const;

/** A sample much later than the usual interval starts a new line: one empty position breaks it */
export function usageChart(samples: readonly UsageSample[]): UsageChart {
	const diffs: number[] = [];
	for (let i = 1; i < samples.length; i++) diffs.push((samples[i]?.t ?? 0) - (samples[i - 1]?.t ?? 0));
	const usual = [...diffs].sort((a, b) => a - b)[Math.floor(diffs.length / 2)] ?? 0;
	const out: UsageChart = {
		times: [],
		cpu: [],
		memory: [],
		disk: [],
		netRx: [],
		netTx: [],
		range: { cpu: null, memory: null, disk: null, netRx: null, netTx: null },
		hasNetwork: false,
		crossesDay: false
	};
	samples.forEach((s, i) => {
		if (i > 0 && usual > 0 && (diffs[i - 1] ?? 0) > usual * 3) {
			out.times.push(null);
			for (const k of SERIES) out[k].push(null);
		}
		out.times.push(s.t);
		for (const k of SERIES) out[k].push(s[k]);
	});
	out.range = {
		cpu: range(out.cpu),
		memory: range(out.memory),
		disk: range(out.disk),
		netRx: range(out.netRx),
		netTx: range(out.netTx)
	};
	out.hasNetwork = out.range.netRx !== null || out.range.netTx !== null;
	const first = samples[0];
	const last = samples.at(-1);
	out.crossesDay = !!first && !!last && new Date(first.t).toDateString() !== new Date(last.t).toDateString();
	return out;
}

/* ── Current load (Overview) ── */

export interface Load {
	cpu: number | null;
	memory: number | null;
	disk: number | null;
	/** Bytes per second received and sent, when the client sends rates */
	netRx: number | null;
	netTx: number | null;
	/**
	 * The client sent a CPU value without the time it covers: clients up to
	 * 1.5.0-rc.7 read a single refresh (100 % on Windows, 0 % on Linux
	 * whatever the load), so there is no CPU value to show
	 */
	cpuUnmeasured: boolean;
	updatedAt: string;
}

/** The time of a value, 0 when there is none */
const timeOf = (v: string) => parseDate(v)?.getTime() ?? 0;

/** The telemetry snapshot's values; null without any */
function snapshotLoad(d: PanelDevice): Load | null {
	const snap = snapshot(d, 'metrics');
	if (!snap || (snap.status && snap.status !== 'ok') || !Object.keys(snap.data).length) return null;
	const data = snap.data;
	const measured = (num(data.cpu_window_seconds) ?? 0) > 0;
	const network = obj(data.network);
	return {
		cpu: measured ? num(data.cpu_percent) : null,
		memory: num(data.memory_percent),
		disk: num(data.disk_percent),
		// Bits per second, as the client sends them and the panel shows them
		netRx: num(network.received_bps),
		netTx: num(network.transmitted_bps),
		cpuUnmeasured: !measured && num(data.cpu_percent) !== null,
		updatedAt: snap.collectedAt
	};
}

/**
 * The app reports its network rates with the names from before the 4.0
 * server (received_per_second, transmitted_per_second: NeoDesk Desktop up
 * to 1.6.0-rc.1, the Companion up to 0.0.14), which the server no longer
 * reads, so there is no network chart to show
 */
export function networkFromOldApp(d: PanelDevice): boolean {
	const snap = snapshot(d, 'metrics');
	if (!snap) return false;
	const network = obj(snap.data.network);
	if ('received_bps' in network || 'transmitted_bps' in network) return false;
	return 'received_per_second' in network || 'transmitted_per_second' in network;
}

/** The newer of the latest heartbeat to the console and the telemetry snapshot; null when there is neither */
export function currentLoad(d: PanelDevice): Load | null {
	const m = obj(d.metrics);
	const heartbeat: Load | null =
		d.metrics && Object.keys(m).length
			? {
					cpu: num(m.cpu_percent),
					memory: num(m.memory_percent),
					disk: num(m.disk_percent),
					netRx: null,
					netTx: null,
					cpuUnmeasured: false,
					updatedAt: str(m.updated_at)
				}
			: null;
	const telemetry = snapshotLoad(d);
	if (heartbeat && telemetry)
		return timeOf(telemetry.updatedAt) > timeOf(heartbeat.updatedAt) ? telemetry : heartbeat;
	return heartbeat ?? telemetry;
}

/**
 * The load the Overview shows as current: only while the device is online.
 * An offline device's last values stay in Metrics.
 */
export function liveLoad(d: PanelDevice): Load | null {
	return d.online || meshOnline(d) ? currentLoad(d) : null;
}

/**
 * Where the device's usage comes from: 'reports' (values or samples are
 * there), 'waiting' (a NeoDesk client that has not sent any yet), 'off'
 * (the client says it can't or may not collect them) or 'none' (a client
 * without telemetry, such as stock RustDesk).
 */
export type UsageSource = 'reports' | 'waiting' | 'off' | 'none';

/** What the page says where usage would show, by its source */
export const USAGE_SOURCE_TEXT: Record<UsageSource, string> = {
	reports: 'device_detail.usage_empty',
	waiting: 'device_detail.usage_empty',
	off: 'device_detail.usage_off',
	none: 'device_detail.usage_none'
};

export function usageSource(d: PanelDevice): UsageSource {
	const snap = snapshot(d, 'metrics');
	if (snap?.status && snap.status !== 'ok') return 'off';
	if (currentLoad(d) || usageSamples(d.metrics_history).length) return 'reports';
	const identity = identityOf(d);
	const caps = Array.isArray(identity.capabilities) ? identity.capabilities : [];
	const neodesk =
		/neodesk/i.test(str(d.client_type)) ||
		/neodesk/i.test(str(d.device_type)) ||
		/^neodesk/i.test(str(identity.product_sku)) ||
		caps.includes('telemetry.metrics');
	return neodesk ? 'waiting' : 'none';
}

/* ── Connection mode ── */

export interface ConnectionModeView {
	/** Show the section at all */
	shown: boolean;
	/** The Companion: one line that it stays incoming-only */
	locked: boolean;
	effective: string;
	desired: string;
	status: string;
	rejection: string;
	/** The form to switch modes */
	canChange: boolean;
}

/** Left out on clients that can't switch modes (they had only a sentence saying so) */
export function connectionModeOf(d: PanelDevice, can: Can): ConnectionModeView {
	const policy = obj(d.connection_mode);
	const command = obj(policy.command);
	const remembered = obj(policy.policy);
	const identity = identityOf(d);
	const locked = !!policy.companion || !!policy.support_agent || isCompanion(identity);
	const controllable = !!policy.controllable;
	return {
		shown: locked || controllable,
		locked,
		effective: str(remembered.effective_mode) || str(identity.conn_mode),
		desired: str(remembered.desired_mode),
		status: str(command.status),
		rejection: str(command.rejection_code),
		canChange:
			!locked &&
			controllable &&
			!!policy.can_change &&
			!d.banned &&
			!d.soft_deleted &&
			can('device.connection_mode')
	};
}

/** "Normal" / "Incoming only" mode summary for the Metrics tab (raw value as the server has it) */
export function effectiveMode(d: PanelDevice): string {
	const policy = obj(d.connection_mode);
	return str(policy.effective_mode) || str(policy.desired_mode) || str(obj(policy.policy).effective_mode);
}

/** Facts without the empty ones */
export const keep = (...items: (Fact | false | '' | 0 | null | undefined)[]): Fact[] =>
	items.filter((f): f is Fact => !!f);
