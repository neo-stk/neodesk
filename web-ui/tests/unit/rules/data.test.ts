// @vitest-environment node
/** Data loss prevention, USB and drive access, device identity, and who may open the pages */
import { describe, expect, test } from 'vitest';
import type { AttestationRecord } from '../../../src/lib/api/attestation.ts';
import type { DlpEvent, DlpPolicy } from '../../../src/lib/api/dataguard.ts';
import type { RcDevice } from '../../../src/lib/api/resourceControl.ts';
import { isAdminRole } from '../../../src/lib/rules/access.ts';
import {
	acceptChipHash,
	attStatus,
	canAccept,
	canClear,
	canLift,
	canRecheck,
	canRevoke,
	countParts,
	sortRecords,
	twoChips
} from '../../../src/lib/rules/attestation.ts';
import {
	detailText,
	dgTabFrom,
	filterEvents,
	filterPolicies,
	mergeOlderEvents,
	parseRules,
	rulesText,
	typeOf
} from '../../../src/lib/rules/dataguard.ts';
import {
	changedCategories,
	complianceView,
	filterRcDevices,
	isOnline,
	rcBody,
	rcValuesFrom,
	rulesSummary
} from '../../../src/lib/rules/resourceControl.ts';

describe('who may open the pages', () => {
	test('Policies and Device identity: the four admin roles, as requireAdmin', () => {
		for (const r of ['admin', 'super_admin', 'global_admin', 'server_admin'])
			expect(isAdminRole(r)).toBe(true);
		for (const r of ['operator', 'viewer', 'guest_issuer', '', null, undefined])
			expect(isAdminRole(r)).toBe(false);
	});
});

const policy = (over: Partial<DlpPolicy> = {}): DlpPolicy => ({
	id: '1',
	name: 'Block sticks',
	description: 'No USB storage',
	policy_type: 'usb',
	type: '',
	action: 'block',
	scope: '',
	enabled: true,
	show_file_names: false,
	rules: [],
	...over
});
const event = (over: Partial<DlpEvent> = {}): DlpEvent => ({
	device_id: '900100001',
	event_source: 'usb',
	event_type: 'info',
	policy_id: '1',
	policy_name: 'Block sticks',
	action: 'block',
	details: {},
	created_at: '2026-11-09T10:00:00Z',
	...over
});

describe('data loss prevention', () => {
	test('the rules field: empty for none, JSON for a list; only a JSON list is accepted', () => {
		expect(rulesText(undefined)).toBe('');
		expect(rulesText([])).toBe('');
		expect(rulesText([{ key: 'file_ext' }])).toBe('[\n  {\n    "key": "file_ext"\n  }\n]');
		expect(parseRules('')).toEqual([]);
		expect(parseRules(' [{"a":1}] ')).toEqual([{ a: 1 }]);
		expect(parseRules('{"a":1}')).toBeNull();
		expect(parseRules('[oops')).toBeNull();
	});

	test('older rows keep the type in "type"', () => {
		expect(typeOf(policy())).toBe('usb');
		expect(typeOf(policy({ policy_type: '', type: 'clipboard' }))).toBe('clipboard');
	});

	test('the policy search covers name, description, scope and the type label', () => {
		const list = [
			policy(),
			policy({ id: '2', name: 'Clip', description: '', policy_type: 'clipboard', scope: '900100002' })
		];
		const label = (t: string) => (t === 'clipboard' ? 'Zwischenablage' : t);
		expect(filterPolicies(list, 'zwischen', label).map((p) => p.id)).toEqual(['2']);
		expect(filterPolicies(list, '9001000', label).map((p) => p.id)).toEqual(['2']);
		expect(filterPolicies(list, 'no usb', label).map((p) => p.id)).toEqual(['1']);
		expect(filterPolicies(list, ' ', label)).toHaveLength(2);
	});

	test('events filter by action and by device, policy and details', () => {
		const list = [event(), event({ device_id: '2', action: 'log', details: { file: 'report.xlsx' } })];
		expect(filterEvents(list, '', 'log').map((e) => e.device_id)).toEqual(['2']);
		expect(filterEvents(list, 'xlsx', '').map((e) => e.device_id)).toEqual(['2']);
		expect(filterEvents(list, 'xlsx', 'block')).toEqual([]);
		expect(detailText(event({ details: {} }))).toBe('');
		expect(detailText(event({ details: 'plain' }))).toBe('plain');
	});

	test('an older page drops the events of the oldest time it repeats', () => {
		const shown = [event({ id: '9' }), event({ id: '8' })];
		const older = [event({ id: '8' }), event({ id: '7' }), event({ device_id: 'no id' })];
		expect(mergeOlderEvents(shown, older).map((e) => e.id ?? e.device_id)).toEqual(['9', '8', '7', 'no id']);
	});

	test('?tab=events opens the events, anything else the policies', () => {
		expect(dgTabFrom('events')).toBe('events');
		expect(dgTabFrom(null)).toBe('policies');
		expect(dgTabFrom('x')).toBe('policies');
	});
});

describe('USB and drive access', () => {
	test('a device without rules shows defaults that allow everything', () => {
		const v = rcValuesFrom(null);
		expect(v.usb).toEqual({ storage_policy: 'allowed', whitelist: [], audit_log: true });
		expect(v.monitors.brightness_percent).toBe(100);
		// No limit is an empty field, not a 0 the admin has to know about
		expect(v.monitors.max_count).toBeNull();
		expect(v.quotas).toMatchObject({
			cpu_limit_percent: 100,
			ram_limit_percent: 100,
			bandwidth_limit_mbit: null,
			disk_quota_gb: null
		});
		// ...and goes back to the server as the 0 it stores for no limit
		expect(rcBody('quotas', v)).toMatchObject({ bandwidth_limit_bps: 0, disk_quota_bytes: 0 });
	});

	test('saved rules are shown and saved back in the same shape', () => {
		const saved = {
			usb: { storage_policy: 'whitelist', whitelist: ['0781:5583', '046d:c52b'], audit_log: false },
			disks: { readonly: true, hidden_partitions: ['D:', '/mnt/x'] },
			quotas: { cpu_limit_percent: 50, process_whitelist: ['chrome.exe'] }
		};
		const v = rcValuesFrom(saved);
		// One entry per row, no comma or line lists
		expect(v.usb.whitelist).toEqual(['0781:5583', '046d:c52b']);
		expect(v.disks.hidden_partitions).toEqual(['D:', '/mnt/x']);
		expect(rcBody('usb', v)).toEqual(saved.usb);
		expect(rcBody('disks', v)).toEqual({
			readonly: true,
			encryption_required: false,
			smart_monitoring: false,
			hidden_partitions: ['D:', '/mnt/x']
		});
		expect(rcBody('quotas', v)).toEqual({
			cpu_limit_percent: 50,
			ram_limit_percent: 100,
			bandwidth_limit_bps: 0,
			disk_quota_bytes: 0,
			process_whitelist: ['chrome.exe']
		});
	});

	test('bandwidth is typed in Mbit/s and disk space in GB, and saved in bit/s and bytes', () => {
		const v = rcValuesFrom({ quotas: { bandwidth_limit_bps: 20_000_000, disk_quota_bytes: 10_000_000_000 } });
		expect(v.quotas.bandwidth_limit_mbit).toBe(20);
		expect(v.quotas.disk_quota_gb).toBe(10);
		v.quotas.bandwidth_limit_mbit = 100;
		v.quotas.disk_quota_gb = 250;
		expect(rcBody('quotas', v)).toMatchObject({
			bandwidth_limit_bps: 100_000_000,
			disk_quota_bytes: 250_000_000_000
		});
		// The names before the units were in them are not read
		expect(rcValuesFrom({ quotas: { bandwidth_limit: 20, cpu_limit: 50 } }).quotas).toMatchObject({
			bandwidth_limit_mbit: null,
			cpu_limit_percent: 100
		});
	});

	test('numbers: empty or negative fall back, a fraction of a limit is kept', () => {
		const v = rcValuesFrom(null);
		v.monitors.max_count = null;
		v.quotas.bandwidth_limit_mbit = -3;
		v.quotas.disk_quota_gb = 2.7;
		expect(rcBody('monitors', v).max_count).toBe(0);
		expect(rcBody('quotas', v)).toMatchObject({ bandwidth_limit_bps: 0, disk_quota_bytes: 2_700_000_000 });
		// A small limit is never saved as 0, which means no limit
		v.quotas.bandwidth_limit_mbit = 0.5;
		v.quotas.disk_quota_gb = 1e-12;
		expect(rcBody('quotas', v)).toMatchObject({ bandwidth_limit_bps: 500_000, disk_quota_bytes: 1 });
	});

	test('only changed kinds of rules are saved', () => {
		const loaded = rcValuesFrom(null);
		const v = rcValuesFrom(null);
		v.optical.policy = 'blocked';
		v.quotas.cpu_limit_percent = 80;
		expect(changedCategories(v, loaded)).toEqual(['optical', 'quotas']);
	});

	const dev = (over: Partial<RcDevice> = {}): RcDevice => ({
		id: '900100001',
		hostname: 'demo-reception-01',
		platform: 'Windows 11 Pro',
		status: 'OFFLINE',
		device_type: 'rustdesk',
		resources: null,
		...over
	});

	test('online from the flag or the status word; search by ID, name or platform', () => {
		expect(isOnline(dev({ status: 'ONLINE' }))).toBe(true);
		expect(isOnline(dev({ online: true }))).toBe(true);
		expect(isOnline(dev())).toBe(false);
		const list = [dev(), dev({ id: '2', hostname: 'mac', platform: 'macOS 15' })];
		expect(filterRcDevices(list, 'MACOS').map((d) => d.id)).toEqual(['2']);
		expect(filterRcDevices(list, '9001').map((d) => d.id)).toEqual(['900100001']);
	});

	test('the rules column says what a device reports, or nothing', () => {
		const t = (k: string) => k.split('.').pop() ?? k;
		expect(rulesSummary(null, t)).toBeNull();
		expect(rulesSummary({ usb: 'na' }, t)).toBeNull();
		expect(rulesSummary({ usb: 'compliant', disks: 'broken' }, t)).toEqual([
			'cat_usb: rule_state_compliant',
			'cat_disks: rule_state_noncompliant'
		]);
		expect(rulesSummary({ optical: 'unsupported', quotas: 'partial' }, t)).toEqual([
			'cat_optical: rule_state_unsupported',
			'cat_quotas: rule_state_partial'
		]);
	});

	test('the summary counts the devices that have not reported and keeps what each device reported', () => {
		const v = complianceView({
			total_devices: 5,
			compliant: 1,
			non_compliant: 1,
			unreported: 2,
			no_policy: 1,
			categories: {},
			devices: { PC1: { usb: 'compliant' }, PC2: { optical: 'unsupported' }, PC3: 'nonsense' }
		});
		expect(v).toMatchObject({ compliant: 1, nonCompliant: 1, unreported: 2, none: 1 });
		expect(v.devices).toEqual({ PC1: { usb: 'compliant' }, PC2: { optical: 'unsupported' }, PC3: {} });
	});

	test('the summary reads both category shapes and both spellings of non-compliant', () => {
		const a = complianceView({
			total_devices: 4,
			compliant: 1,
			noncompliant: 2,
			no_policy: 1,
			categories: { usb: { enforced: 3, total: 4 } }
		});
		expect(a).toMatchObject({ total: 4, compliant: 1, nonCompliant: 2, none: 1 });
		expect(a.rows[0]).toEqual({ key: 'usb', enforced: 3, total: 4, pct: null });
		expect(a.rows).toHaveLength(5);
		const b = complianceView({
			total_devices: 1,
			compliant: 1,
			non_compliant: 0,
			no_policy: 0,
			categories: [{ key: 'usb', pct: 50 }]
		});
		expect(b.rows).toEqual([{ key: 'usb', enforced: 0, total: 0, pct: 50 }]);
	});
});

describe('device identity', () => {
	const rec = (status: string, id = status): AttestationRecord => ({
		device_id: id,
		hostname: '',
		fingerprint: 'fp',
		device_fingerprint: '',
		status,
		chip_kind: '',
		chip_hash: 'abcd1234',
		other_chip_hash: 'ef567890',
		known_since: '',
		other_since: '',
		first_chip_hash: '',
		chip_answered: '',
		chip_address: '',
		other_answered: '',
		other_address: '',
		no_chip_since: '',
		last_verified: '',
		last_check: ''
	});

	test('statuses map to groups and tones', () => {
		expect(attStatus('trusted')).toMatchObject({ group: 'verified', tone: 'good' });
		expect(attStatus('stale')).toMatchObject({ group: 'failed', tone: 'warning' });
		expect(attStatus('chip_changed')).toMatchObject({ group: 'failed', tone: 'warning' });
		expect(attStatus('two_computers')).toMatchObject({ group: 'failed', tone: 'danger' });
		expect(attStatus('reported_no_chip')).toMatchObject({ group: 'failed', tone: 'warning' });
		expect(attStatus('revoked')).toMatchObject({ group: 'failed', tone: 'danger' });
		expect(attStatus('failed')).toMatchObject({ group: 'failed', tone: 'danger' });
		expect(attStatus('none')).toMatchObject({ group: 'none', tone: 'neutral' });
		expect(attStatus('none', true)).toMatchObject({
			tone: 'warning',
			labelKey: 'attestation.status_chip_required'
		});
		expect(attStatus('verified', true)).toMatchObject({ group: 'verified', tone: 'good' });
		expect(attStatus('')).toMatchObject({ group: 'pending', tone: 'waiting' });
	});

	test('problems first, then waiting, then no-chip, then verified; order kept within a group', () => {
		const list = [
			rec('verified', 'a'),
			rec('pending', 'b'),
			rec('chip_changed', 'c'),
			rec('pending', 'd'),
			rec('none', 'e')
		];
		expect(sortRecords(list).map((r) => r.device_id)).toEqual(['c', 'b', 'd', 'e', 'a']);
	});

	test('the bar counts red and amber rows by the colour of the row', () => {
		const list = [
			rec('two_computers'),
			rec('failed'),
			rec('revoked'),
			rec('chip_changed'),
			rec('reported_no_chip'),
			rec('stale'),
			{ ...rec('none', 'required'), chip_required: true },
			rec('none'),
			rec('pending'),
			rec('verified')
		];
		expect(countParts(list)).toEqual({ danger: 3, warning: 4, pending: 1, none: 1, verified: 1 });
	});

	test('two computers: both chips, the one seen first in front', () => {
		const r = {
			...rec('two_computers'),
			known_since: '2026-12-30T08:00:00Z',
			chip_address: '192.0.2.10',
			other_since: '2026-12-01T08:00:00Z',
			other_answered: '2026-12-31T09:00:00Z',
			other_address: '198.51.100.20',
			first_chip_hash: 'ef567890'
		};
		expect(twoChips(r)).toEqual([
			{
				hash: 'ef567890',
				firstSeen: '2026-12-01T08:00:00Z',
				lastAnswered: '2026-12-31T09:00:00Z',
				lastAddress: '198.51.100.20',
				seenFirst: true
			},
			{
				hash: 'abcd1234',
				firstSeen: '2026-12-30T08:00:00Z',
				lastAnswered: '',
				lastAddress: '192.0.2.10',
				seenFirst: false
			}
		]);
		expect(twoChips({ ...r, first_chip_hash: 'abcd1234' })?.map((c) => c.hash)).toEqual([
			'abcd1234',
			'ef567890'
		]);
		expect(twoChips({ ...r, status: 'chip_changed' })).toBeNull();
	});

	test('no answer for want of HTTPS is not verified yet, and has nothing to check', () => {
		const r = { ...rec('unknown'), needs_https: true };
		expect(attStatus(r.status, false, true)).toEqual({
			group: 'pending',
			tone: 'neutral',
			labelKey: 'attestation.needs_https'
		});
		expect(countParts([r, { ...r, chip_required: true }])).toMatchObject({ pending: 1, warning: 1, none: 0 });
		expect(canRecheck(r)).toBe(false);
	});

	test('accept on a chip change (carrying the new chip hash), not between two computers; lift only a revoke', () => {
		expect(canAccept(rec('chip_changed'))).toBe(true);
		expect(canAccept(rec('two_computers'))).toBe(false);
		expect(canAccept(rec('verified'))).toBe(false);
		expect(canAccept(rec('pending'))).toBe(false);
		expect(acceptChipHash(rec('chip_changed'))).toBe('ef567890');
		expect(canLift(rec('revoked'))).toBe(true);
		expect(canLift(rec('verified'))).toBe(false);
		expect(canClear(rec('reported_no_chip'))).toBe(true);
		expect(canClear(rec('verified'))).toBe(false);
	});

	test('recheck needs a chip and not a revoke; revoke unless already revoked', () => {
		expect(canRecheck(rec('verified'))).toBe(true);
		expect(canRecheck(rec('none'))).toBe(false);
		expect(canRecheck(rec('revoked'))).toBe(false);
		expect(canRevoke(rec('revoked'))).toBe(false);
		expect(canRevoke(rec('verified'))).toBe(true);
	});
});
