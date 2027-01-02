// @vitest-environment node
import { describe, expect, test } from 'vitest';
import {
	activityOf,
	availabilityStrip,
	connectionModeOf,
	editChanges,
	editValuesOf,
	filesOf,
	footerSlots,
	hasChanges,
	inventoryView,
	liveViews,
	panelActions,
	panelStatus,
	panelTabs,
	processesOf,
	shiftDay,
	sysinfoOf,
	usageChart,
	type EditValues,
	type PanelDevice
} from '../../src/lib/devices/panel-logic.ts';

/* The permissions each demo role gets from /api/console/bootstrap */
const ROLES = {
	admin: null, // super admin: everything
	operator: [
		'device.edit',
		'device.view',
		'device.connect',
		'device.connection_mode',
		'remote_target.view',
		'remote_target.connect',
		'remote_target.test',
		'guest.create',
		'cdap.view',
		'cdap.command',
		'mesh.power'
	],
	viewer: ['device.view', 'remote_target.view', 'cdap.view']
} as const;

const canFor = (role: keyof typeof ROLES) => (p: string) => {
	const perms = ROLES[role];
	return perms === null || (perms as readonly string[]).includes(p);
};

const device = (over: Partial<PanelDevice> = {}): PanelDevice => ({
	id: '900100001',
	hostname: 'demo-reception-01',
	display_name: '',
	username: 'demo.front',
	note: '',
	online: true,
	banned: false,
	soft_deleted: false,
	tags: ['office', 'ground-floor'],
	folder_id: 1,
	device_type: 'rustdesk',
	...over
});

describe('permission gates per role', () => {
	test('viewer: read-only tabs, no Actions, no Edit or Connect, no Files', () => {
		const can = canFor('viewer');
		expect(panelTabs(device(), can)).toEqual(['overview', 'hardware', 'metrics', 'live', 'tags']);
		expect(liveViews(device(), can)).not.toContain('files');
		expect(footerSlots(device(), can)).toEqual({ edit: false, editTarget: false, connect: false });
	});

	test('operator: edit and connect, but no change ID, ban or delete, and no Files', () => {
		const can = canFor('operator');
		expect(panelTabs(device(), can)).toContain('actions');
		// Files on NeoDesk agents is a permission of its own, not part of Edit devices (L388)
		expect(liveViews(device(), can)).not.toContain('files');
		expect(liveViews(device(), (p) => p === 'agent.files')).toContain('files');
		expect(liveViews(device(), (p) => p === 'device.edit')).not.toContain('files');
		expect(footerSlots(device(), can)).toEqual({ edit: true, editTarget: false, connect: true });
		const a = panelActions(device(), can);
		expect(a.connect).toEqual([
			'connect-web',
			'connect-desktop',
			'connect-rustdesk',
			'cdap-viewer',
			'guest-access'
		]);
		// An Operator edits devices but not who may connect without asking
		expect(a.manage).toEqual(['edit', 'groups', 'issue-token']);
		expect(a.danger).toEqual([]);
	});

	test('admin: every action, ban turns into unban on a banned device', () => {
		const can = canFor('admin');
		const a = panelActions(device(), can);
		expect(a.manage).toEqual([
			'edit',
			'groups',
			'access-policy',
			'signin',
			'device-password',
			'change-id',
			'issue-token',
			'ban'
		]);
		expect(a.danger).toEqual(['delete']);
		expect(panelActions(device({ banned: true }), can).manage).toContain('unban');
	});

	test('Saved sign-in needs Manage saved sign-in and is not offered for an RDP/VNC target (L469)', () => {
		const admin = canFor('admin');
		expect(panelActions(device(), canFor('operator')).manage).not.toContain('signin');
		expect(panelActions(device(), (p) => admin(p) && p !== 'device.signin_manage').manage).not.toContain(
			'signin'
		);
		expect(panelActions(device(), (p) => p === 'device.signin_manage').manage).toEqual(['signin']);
		const target = device({ id: 'rt_1', remote_target: true, device_type: 'rdp' });
		expect(panelActions(target, admin).manage).not.toContain('signin');
	});

	test('Device password with any of its three permissions, not for an RDP/VNC target', () => {
		expect(panelActions(device(), canFor('operator')).manage).not.toContain('device-password');
		for (const perm of ['device.password_set', 'device.password_use', 'device.password_view'])
			expect(panelActions(device(), (p) => p === perm).manage).toEqual(['device-password']);
		const target = device({ id: 'rt_1', remote_target: true, device_type: 'rdp' });
		expect(panelActions(target, canFor('admin')).manage).not.toContain('device-password');
	});

	test('Access policy with org.edit, as the organization policy (A279, security review)', () => {
		expect(panelActions(device(), canFor('admin')).manage).toContain('access-policy');
		expect(panelActions(device(), canFor('viewer')).manage).not.toContain('access-policy');
		expect(panelActions(device(), canFor('operator')).manage).not.toContain('access-policy');
		expect(panelActions(device(), (p) => p === 'org.edit').manage).toEqual(['access-policy']);
		const target = device({ id: 'rt_1', remote_target: true, device_type: 'rdp' });
		expect(panelActions(target, canFor('admin')).manage).not.toContain('access-policy');
	});

	test('a new token needs device.edit; a banned, deleted or RDP/VNC device gets none', () => {
		const admin = canFor('admin');
		expect(panelActions(device(), canFor('viewer')).manage).not.toContain('issue-token');
		expect(panelActions(device(), (p) => admin(p) && p !== 'device.edit').manage).not.toContain(
			'issue-token'
		);
		expect(panelActions(device({ banned: true }), admin).manage).toEqual([
			'edit',
			'groups',
			'access-policy',
			'signin',
			'device-password',
			'change-id',
			'unban'
		]);
		const deleted = panelActions(device({ soft_deleted: true }), admin);
		expect([...deleted.manage, ...deleted.deleted]).not.toContain('issue-token');
		const target = device({ id: 'rt_1', remote_target: true, device_type: 'rdp' });
		expect(panelActions(target, admin).manage).not.toContain('issue-token');
	});

	test('a deleted device: no footer actions, only restore and delete for good (device.delete)', () => {
		const d = device({ soft_deleted: true });
		expect(footerSlots(d, canFor('admin'))).toEqual({ edit: false, editTarget: false, connect: false });
		expect(panelActions(d, canFor('admin')).deleted).toEqual(['restore', 'permanent-delete']);
		expect(panelTabs(d, canFor('operator'))).not.toContain('actions');
		// The server no longer answers agent requests for it
		expect(panelTabs(d, canFor('admin'))).not.toContain('live');
	});

	test('Fields shows after Tags and notes when the device has a device field the person sees', () => {
		const can = canFor('viewer');
		expect(panelTabs(device(), can, true)).toEqual([
			'overview',
			'hardware',
			'metrics',
			'live',
			'tags',
			'fields'
		]);
		expect(panelTabs(device(), can, false)).not.toContain('fields');
		expect(panelTabs(device(), canFor('admin'), true).slice(-2)).toEqual(['fields', 'actions']);
		// RDP/VNC targets have no device fields
		expect(panelTabs(device({ id: 'rt_1', remote_target: true }), canFor('admin'), true)).not.toContain(
			'fields'
		);
	});

	test('RDP/VNC target: no hardware, metrics or live data; its own edit and connect permissions', () => {
		const d = device({ id: 'rt_1', remote_target: true, device_type: 'rdp' });
		expect(panelTabs(d, canFor('admin'))).toEqual(['overview', 'tags', 'actions']);
		expect(footerSlots(d, canFor('admin'))).toEqual({ edit: false, editTarget: true, connect: true });
		expect(footerSlots(d, canFor('operator'))).toEqual({ edit: false, editTarget: false, connect: true });
		expect(panelActions(d, canFor('admin'))).toMatchObject({
			connect: ['connect-web'],
			manage: ['edit-target', 'groups'],
			danger: ['delete-target']
		});
	});

	test('a managed Companion offers live views and a fleet task shortcut', () => {
		const d = device({
			device_type: 'neodesk-support',
			telemetry: {
				snapshots: { identity: { data: { product_sku: 'neodesk-support', companion: true } } }
			}
		});
		const admin = canFor('admin');
		expect(liveViews(d, admin)).toContain('services');
		expect(panelActions(d, admin).manage).toContain('run-task');
		expect(panelActions(d, canFor('viewer')).manage).not.toContain('run-task');
		expect(panelActions({ ...d, banned: true }, admin).manage).not.toContain('run-task');
		expect(footerSlots(d, admin).edit).toBe(false);
	});

	test.each(['neodesk-companion', 'neodesk-support'])(
		'Incoming-only build without managed support (sku %s): live views and fleet stay closed',
		(sku) => {
			const d = device({
				telemetry: { snapshots: { identity: { data: { product_sku: sku } } } }
			} as Partial<PanelDevice>);
			const can = canFor('admin');
			expect(liveViews(d, can)).toEqual([]);
			expect(panelTabs(d, can)).not.toContain('live');
			expect(footerSlots(d, can).edit).toBe(false);
			const a = panelActions(d, can);
			expect(a.support).toBe(true);
			// The Companion's access policy is the one thing to manage (A279)
			expect(a.manage).toEqual(['access-policy']);
			expect(panelActions(d, canFor('viewer')).manage).toEqual([]);
			expect(a.danger).toEqual([]);
		}
	);

	test('MeshAgent: tools only while online, wake also offline (mesh.power)', () => {
		const online = device({ device_type: 'mesh_agent', mesh_connected: true });
		const offline = device({ device_type: 'mesh_agent', online: false, mesh_connected: false });
		expect(panelActions(online, canFor('admin')).mesh).toEqual([
			'mesh-terminal',
			'mesh-files',
			'mesh-run-command',
			'mesh-link-peer',
			'mesh-share',
			'mesh-port-tcp',
			'mesh-port-udp',
			'mesh-power-wake',
			'mesh-power-sleep',
			'mesh-power-reset',
			'mesh-power-off'
		]);
		// operator has no mesh.terminal or mesh.files, so no shell and no command either
		expect(panelActions(online, canFor('operator')).mesh).not.toContain('mesh-terminal');
		expect(panelActions(online, canFor('operator')).mesh).not.toContain('mesh-run-command');
		expect(panelActions(offline, canFor('operator')).mesh).toEqual(['mesh-power-wake']);
		expect(panelActions(offline, canFor('viewer')).mesh).toEqual([]);
	});

	test('connection mode: shown only where it can switch; the form needs device.connection_mode', () => {
		const plain = device({ connection_mode: { controllable: false, can_change: true } });
		expect(connectionModeOf(plain, canFor('admin')).shown).toBe(false);
		const ctl = device({ connection_mode: { controllable: true, can_change: true } });
		expect(connectionModeOf(ctl, canFor('operator')).canChange).toBe(true);
		expect(connectionModeOf(ctl, canFor('viewer')).canChange).toBe(false);
		expect(connectionModeOf({ ...ctl, banned: true }, canFor('admin')).canChange).toBe(false);
	});

	test('connection mode: the server flags the Companion as companion, or as support_agent before the rename', () => {
		for (const flag of ['companion', 'support_agent']) {
			const d = device({ connection_mode: { controllable: false, [flag]: true } });
			expect(connectionModeOf(d, canFor('admin')).locked, flag).toBe(true);
		}
		expect(
			connectionModeOf(device({ connection_mode: { controllable: true } }), canFor('admin')).locked
		).toBe(false);
	});
});

describe('status', () => {
	test('deleted and banned win; online shows the tier', () => {
		expect(panelStatus(device({ soft_deleted: true, banned: true })).key).toBe('devices.deleted_badge');
		expect(panelStatus(device({ banned: true })).tone).toBe('danger');
		expect(panelStatus(device({ status_tier: 'DEGRADED' })).tone).toBe('warning');
		expect(panelStatus(device({ online: false, no_signal: true })).titleKey).toBe(
			'devices.no_signal_tooltip'
		);
		expect(panelStatus(device({ online: false })).key).toBe('status.offline');
		expect(panelStatus(device({ online: false, paused: true }))).toEqual({
			tone: 'neutral',
			key: 'network.status_paused'
		});
	});
});

describe('edit: only what changed is sent', () => {
	const before: EditValues = editValuesOf(device({ display_name: 'Front desk', note: 'n', folder_id: 1 }));

	test('nothing changed: no call at all', () => {
		const c = editChanges(before, { ...before, display_name: ' Front desk ' });
		expect(hasChanges(c)).toBe(false);
	});

	test('one text field: only that field', () => {
		const c = editChanges(before, { ...before, user: 'someone' });
		expect(c.fields).toEqual({ user: 'someone' });
		expect(c.tags).toBeNull();
		expect(c.folderId).toBeUndefined();
	});

	test('tags: a reorder is no change; a typed tag counts as added unless it is there already', () => {
		expect(editChanges(before, { ...before, tags: ['ground-floor', 'office'] }).tags).toBeNull();
		expect(editChanges(before, { ...before, tagInput: ' lab ' }).tags).toEqual([
			'office',
			'ground-floor',
			'lab'
		]);
		expect(editChanges(before, { ...before, tagInput: 'OFFICE' }).tags).toBeNull();
	});

	test('folder: to none is null, unchanged is left out', () => {
		expect(editChanges(before, { ...before, folder: '' }).folderId).toBeNull();
		expect(editChanges(before, { ...before, folder: '3' }).folderId).toBe(3);
		expect('folderId' in editChanges(before, before)).toBe(false);
	});
});

describe('device data', () => {
	test('display sizes from the client are numbers or nothing', () => {
		const s = sysinfoOf(
			device({
				sysinfo: { displays_json: JSON.stringify([{ name: 'A', width: '<b>1920</b>', height: 1080 }]) }
			} as Partial<PanelDevice>)
		);
		expect(s?.displays[0]).toEqual({ name: 'A', width: null, height: 1080 });
	});

	test('total memory: bytes from the hardware snapshot and from the console', () => {
		const fromSnapshot = sysinfoOf(
			device({
				telemetry: {
					snapshots: { hardware: { status: 'ok', data: { memory_bytes: 17_179_869_184, memory: '16GB' } } }
				}
			} as Partial<PanelDevice>)
		);
		expect(fromSnapshot).toMatchObject({ memoryBytes: 17_179_869_184, memory: '' });
		const asText = sysinfoOf(device({ sysinfo: { memory: '16GB' } } as Partial<PanelDevice>));
		expect(asText).toMatchObject({ memoryBytes: null, memory: '16GB' });
		const fromConsole = sysinfoOf(
			device({ sysinfo: { memory_bytes: 16 * 1024 ** 3, memory_gb: 99 } } as Partial<PanelDevice>)
		);
		expect(fromConsole?.memoryBytes).toBe(16 * 1024 ** 3);
	});

	test('inventory report: sizes, cores and programs sorted by name', () => {
		const r = inventoryView({
			hardware: {
				cpu: { brand: 'i5', logical_cores: 8, physical_cores: 4 },
				disks: [{ mount_point: 'C:\\', device: 'C:', total_gb: 100, used_gb: 50 }],
				memory: { total_bytes: 1024, used_bytes: 512 }
			},
			software: { apps: [{ name: 'Zed' }, { name: 'Atom', version: '1' }] }
		});
		expect(r.cores).toBe(8);
		expect(r.physicalCores).toBe(4);
		expect(r.disks[0]).toMatchObject({
			name: 'C:\\',
			device: 'C:',
			total: 100 * 1024 ** 3,
			used: 50 * 1024 ** 3
		});
		expect(r.apps.map((a) => a.name)).toEqual(['Atom', 'Zed']);
	});

	test('processes busiest first, activity shares of the busiest', () => {
		expect(
			processesOf({
				processes: [
					{ pid: 1, cpu_percent: 1, memory_bytes: 2_000_000 },
					{ pid: 2, cpu_percent: 9, memory_bytes: 5_000_000 }
				]
			}).map((p) => [p.pid, p.memoryBytes])
		).toEqual([
			[2, 5_000_000],
			[1, 2_000_000]
		]);
		expect(
			activityOf([
				{ name: 'a', seconds: 50 },
				{ name: 'b', seconds: 100 }
			]).map((a) => a.share)
		).toEqual([100, 50]);
		expect(filesOf({ entries: [{ name: 'x', is_dir: true }] }, '/').entries[0]?.dir).toBe(true);
		expect(filesOf({ entries: [{ name: 'a.txt', size_bytes: 11 }] }, '/').entries[0]?.size).toBe(11);
	});

	test('availability: before the first change the device was in its "from" state', () => {
		const day = '2026-11-09';
		const start = new Date(2026, 10, 9).getTime();
		const at = new Date(2026, 10, 9, 6).toISOString();
		const strip = availabilityStrip(
			day,
			[{ from_status: 'OFFLINE', to_status: 'ONLINE', source: '', created_at: at }],
			start + 12 * 3600e3,
			'ONLINE'
		);
		expect(strip?.spans.map((s) => s.status)).toEqual(['OFFLINE', 'ONLINE']);
		expect(strip?.totals.OFFLINE).toBe(6 * 3600e3);
		expect(strip?.totals.ONLINE).toBe(6 * 3600e3);
		expect(availabilityStrip(shiftDay(day, 1), [], start, 'ONLINE')).toBeNull();
	});

	test('usage: a long pause breaks the lines', () => {
		const t0 = Date.UTC(2026, 10, 9, 0);
		const c = usageChart(
			[0, 1, 2, 30].map((m) => ({ t: t0 + m * 60_000, cpu: 1, memory: 2, disk: 3, netRx: null, netTx: null }))
		);
		expect(c.times.filter((x) => x === null)).toHaveLength(1);
		expect(c.cpu).toHaveLength(5);
	});
});
