import * as v from 'valibot';
import { describe, expect, test } from 'vitest';
import { listServerEvents, Overview } from '../../../src/lib/api/audit.ts';
import {
	actionLabel,
	auditTab,
	checksTab,
	formatDetails,
	toAuditEntries
} from '../../../src/lib/people/audit.ts';
import { dayKey } from '#lib/i18n/format.ts';
import { countPerDay, coversDays, lastDays } from '../../../src/lib/people/dates.ts';

const t = (key: string) => ({ 'audit.action_login': 'Signed in' })[key] ?? key;

const rows = [
	{
		id: 1,
		user_id: 7,
		username: 'anna',
		action: 'login',
		details: 'User logged in; ua=Firefox',
		ip_address: '10.0.0.1',
		created_at: '2026-11-09 10:00:00'
	},
	{
		id: 2,
		user_id: 7,
		username: 'anna',
		action: 'device_banned',
		details: 'Device 900100019 banned',
		ip_address: '',
		created_at: '2026-11-09 10:01:00'
	},
	{
		id: 3,
		user_id: null,
		username: '',
		action: 'login_failed',
		details: 'Bad password',
		ip_address: '10.0.0.9',
		created_at: '2026-11-09 10:02:00'
	},
	{
		id: 4,
		user_id: 8,
		username: '',
		action: 'settings_update',
		details: 'Changed SMTP host',
		ip_address: '',
		created_at: '2026-11-09 10:03:00'
	},
	{
		id: 5,
		user_id: 7,
		username: 'anna',
		action: 'user_created',
		details: 'Created ben',
		ip_address: '',
		created_at: '2026-11-09 10:04:00'
	}
];

describe('tabs in the URL', () => {
	test('known tabs, anything else is the audit log', () => {
		expect(auditTab('events')).toBe('events');
		// Your sessions are on Your account (/account#sessions)
		expect(auditTab('sessions')).toBe('audit');
		// The checks are on Security checks now (lib/redirects.ts sends the old addresses there)
		expect(auditTab('overview')).toBe('audit');
		expect(auditTab('hardening')).toBe('audit');
		expect(auditTab('nonsense')).toBe('audit');
		expect(auditTab(null)).toBe('audit');
	});

	test('Security checks: Checks first, then Hardening', () => {
		expect(checksTab('hardening')).toBe('hardening');
		expect(checksTab('vulnerabilities')).toBe('hardening');
		expect(checksTab('checks')).toBe('checks');
		expect(checksTab('overview')).toBe('checks');
		expect(checksTab(null)).toBe('checks');
	});
});

describe('audit log', () => {
	const entries = toAuditEntries(rows, t);

	test('entries: the device named in the details, the person or #id, the action in words', () => {
		expect(entries[1]?.device).toBe('900100019');
		expect(entries[0]?.device).toBe('');
		expect(entries[0]?.label).toBe('Signed in');
		expect(entries[4]?.label).toBe('User created');
		expect(entries[3]?.who).toBe('#8');
		expect(entries[2]?.who).toBe('');
		expect(entries[2]?.userId).toBeNull();
	});

	test('the device in other wordings: deleted, restored, lower case', () => {
		const more = toAuditEntries(
			[
				{ id: 9, action: 'device_deleted', details: 'Deleted 900100028 (old laptop)' },
				{ id: 10, action: 'peer_restore', details: 'Restored ab12cd' },
				{ id: 11, action: 'x', details: 'Approved enrollment for device 900200005' }
			].map((r) => ({ user_id: null, username: '', ip_address: '', created_at: '', ...r })),
			t
		);
		expect(more.map((e) => e.device)).toEqual(['900100028', 'ab12cd', '900200005']);
	});

	test('unknown action codes become a sentence', () => {
		expect(actionLabel('device_group_saved', t)).toBe('Device group saved');
		expect(actionLabel('', t)).toBe('');
	});
});

describe('the device of an audit entry', () => {
	const deviceOf = (details: string) =>
		toAuditEntries(
			[
				{
					id: 1,
					user_id: 1,
					username: 'a',
					action: 'x',
					details,
					ip_address: '',
					created_at: '2026-12-01 10:00:00'
				}
			],
			t
		)[0]?.device;

	test('an entry about several devices names the first', () => {
		expect(deviceOf('Tenant Acme (3): devices 900100013, 900100014 assigned')).toBe('900100013');
		expect(deviceOf('Tenant Acme (3): devices 900100013 assigned')).toBe('900100013');
	});

	test('a count of devices is no device', () => {
		expect(deviceOf('Moved 3 devices to folder ID: 5')).toBe('');
		expect(deviceOf('Device 900100019 banned')).toBe('900100019');
	});
});

describe('server events', () => {
	test('event details become one line, empty values left out', () => {
		expect(formatDetails({ mode: 'all', version: '3.5', empty: '', nested: { a: 1 } })).toBe(
			'mode: all, version: 3.5, nested: {"a":1}'
		);
		expect(formatDetails('plain')).toBe('plain');
		expect(formatDetails(null)).toBe('');
	});

	test('checks: either "pass" or "passed", missing stats and TLS as unknown', () => {
		const o = v.parse(Overview, {
			checks: [
				{ id: 'a', name: 'A', passed: true },
				{ id: 'b', pass: false }
			],
			stats: { active_bans: 3 }
		});
		expect(o.checks).toEqual([
			{ id: 'a', name: 'A', pass: true },
			{ id: 'b', name: '', pass: false }
		]);
		expect(o.stats.bans).toBe(3);
		expect(o.stats.failed_logins).toBeNull();
		expect(o.tls).toEqual({ signal: null, relay: null, api: null, wss: null });
	});

	test('the events come with their total, which is missing without an audit log', async () => {
		const answers = [
			{ events: [{ action: 'server_start', timestamp: 't1' }], total: 9 },
			{ events: null, limited: true }
		];
		const realFetch = globalThis.fetch;
		try {
			const got = [];
			for (const body of answers) {
				globalThis.fetch = (async () =>
					new Response(JSON.stringify(body), {
						headers: { 'content-type': 'application/json' }
					})) as typeof fetch;
				got.push(await listServerEvents({ limit: 25 }));
			}
			expect(got[0]).toMatchObject({ events: [{ action: 'server_start' }], total: 9, limited: false });
			expect(got[1]).toEqual({ events: [], total: null, limited: true });
		} finally {
			globalThis.fetch = realFetch;
		}
	});
});

describe('days', () => {
	const now = new Date(2026, 10, 9, 15, 0, 0);
	const days = lastDays(14, now);

	test('the last 14 days end today', () => {
		expect(days).toHaveLength(14);
		expect(dayKey(days[13]!)).toBe('2026-11-09');
		expect(dayKey(days[0]!)).toBe('2026-10-27');
	});

	test('times count on their local day; times outside the range are left out', () => {
		const counts = countPerDay(
			[
				new Date(2026, 10, 9, 1),
				new Date(2026, 10, 9, 23),
				new Date(2026, 10, 1, 12).getTime(),
				new Date(2026, 9, 1),
				null
			],
			days
		);
		expect(counts[13]).toBe(2);
		expect(counts[5]).toBe(1);
		expect(counts.reduce((a, b) => a + b, 0)).toBe(3);
	});

	test('the chart needs events back to the first day', () => {
		expect(coversDays(new Date(2026, 9, 27, 0, 0), days)).toBe(true);
		expect(coversDays(new Date(2026, 9, 27, 9, 0), days)).toBe(false);
	});
});
