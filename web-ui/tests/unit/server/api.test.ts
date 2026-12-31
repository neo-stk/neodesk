import * as v from 'valibot';
import { afterEach, describe, expect, test, vi } from 'vitest';
import {
	BillingSession,
	Contract,
	listOrgs,
	sessionsExportUrl,
	reportsExportUrl
} from '../../../src/lib/api/billing.ts';
import { listRelays, getCapacity } from '../../../src/lib/api/scaling.ts';
import { Status as AttestationStatus } from '../../../src/lib/api/serverAttestation.ts';
import { listFiles, ServerInfo } from '../../../src/lib/api/serverManagement.ts';

function answer(body: unknown, status = 200) {
	return vi
		.spyOn(globalThis, 'fetch')
		.mockResolvedValue(
			new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
		);
}

afterEach(() => vi.restoreAllMocks());

describe('server management answers', () => {
	test('info as the dev server sends it', () => {
		const out = v.safeParse(ServerInfo, {
			success: true,
			platform: 'linux',
			node_version: 'v22.23.2',
			pid: 45,
			file_roots: ['/opt/rustdesk', '/app', 7],
			server: { running: true, uptime_seconds: 25792, version: '3.5.219' }
		});
		expect(out.issues).toBeUndefined();
		expect(out.output).toMatchObject({
			server: { version: '3.5.219' },
			file_roots: ['/opt/rustdesk', '/app']
		});
	});

	test('a folder listing takes cwd or path, entries or items', async () => {
		answer({
			success: true,
			path: '/app',
			items: [{ name: 'a', path: '/app/a', is_directory: true, mode: 493 }]
		});
		const out = await listFiles('/app');
		expect(out.cwd).toBe('/app');
		expect(out.entries[0]).toMatchObject({
			name: 'a',
			is_directory: true,
			is_symlink: false,
			mode: 493,
			size_bytes: null
		});
		expect(String(vi.mocked(fetch).mock.calls[0]?.[0])).toBe('/api/server-management/files?path=%2Fapp');
	});
});

describe('relay server answers', () => {
	test('a list in { data } or bare, numbers from strings', async () => {
		answer({ data: [{ id: 'r-1', name: 'A', address: 'a:1', max_sessions: '20', status: null }] });
		const list = await listRelays();
		expect(list[0]).toMatchObject({ id: 'r-1', max_sessions: 20, status: '', cpu_percent: 0 });
	});

	test('capacity is unwrapped from { data }', async () => {
		answer({ data: { relay_count: 0, max_devices: 500, max_sessions: 50, max_bandwidth_bps: 100e6 } });
		expect(await getCapacity()).toMatchObject({ max_devices: 500 });
	});
});

describe('capacity test answers', () => {
	test('a status with a running test and no result yet', () => {
		const s = v.parse(AttestationStatus, {
			success: true,
			running: true,
			phase: 'ramp-up',
			progress: { phase: 'ramp-up', connections: 40 },
			last_result: null
		});
		expect(s).toMatchObject({
			running: true,
			progress: { phase: 'ramp-up', connections: 40 },
			last_result: null
		});
	});

	test('a result keeps the fields the page does not read (for the report download)', () => {
		const s = v.parse(AttestationStatus, {
			running: false,
			last_result: {
				tier: 'iron',
				max_connections: 60,
				ramp_steps: [1, 2],
				final_metrics: { cpu_percent: 80, mem_percent: 40, disk_percent: 10 }
			}
		});
		expect(s.last_result).toMatchObject({ tier: 'iron', ramp_steps: [1, 2], valid: false, aborted: false });
	});
});

describe('billing answers', () => {
	test('a running session has no end and nulls become empty values', () => {
		const s = v.parse(BillingSession, {
			id: 'demo-bs-010',
			status: 'active',
			started_at: '2026-11-08T17:59:40Z',
			ended_at: null,
			raw_seconds: 0,
			clock_synced_at_start: 1
		});
		expect(s).toMatchObject({
			ended_at: '',
			raw_seconds: 0,
			billed_minutes: null,
			clock_synced_at_start: true
		});
	});

	test('an assignment without dates or its own overage rate', () => {
		const c = v.parse(Contract, { id: 'c1', status: 'active', remaining_minutes: 940 });
		expect(c).toMatchObject({
			valid_from: '',
			valid_until: '',
			overage_rate_minor: null,
			remaining_minutes: 940
		});
	});

	test('organizations are read from the organizations list', async () => {
		answer({ organizations: [{ id: 'o1', name: 'Harbor' }] });
		expect(await listOrgs()).toEqual([{ id: 'o1', name: 'Harbor' }]);
	});

	test('export URLs carry the filters', () => {
		expect(sessionsExportUrl({ org_id: 'o1', status: '', device_id: '9001' })).toBe(
			'/api/panel/billing/sessions/export?format=csv&org_id=o1&device_id=9001'
		);
		expect(reportsExportUrl('pdf')).toBe('/api/panel/billing/reports/export?format=pdf');
		expect(reportsExportUrl('csv', 'o 1')).toBe('/api/panel/billing/reports/export?format=csv&org_id=o+1');
	});
});
