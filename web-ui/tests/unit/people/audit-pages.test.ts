// @vitest-environment node
/**
 * The audit log tab searches on the server: the search, the kind and the
 * date range go to /api/settings/audit/search a page at a time, and the
 * export asks /api/settings/audit/export for the same entries.
 */
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { exportAuditLog, searchAuditLog } from '../../../src/lib/api/audit.ts';
import { auditQuery, labelledActions } from '../../../src/lib/people/audit.ts';

let calls: string[];

beforeEach(() => {
	calls = [];
	vi.stubGlobal('location', new URL('https://console.test/security-audit'));
});
afterEach(() => {
	vi.unstubAllGlobals();
});

const labels = {
	action_login: 'Angemeldet',
	action_logout: 'Abgemeldet',
	action_login_failed: 'Anmeldung fehlgeschlagen',
	detail_logged_in: 'Angemeldet'
};

describe('the filters as the server reads them', () => {
	test('codes whose label contains the search, details and other keys left out', () => {
		expect(labelledActions('ANGEMELDET', labels)).toEqual(['login']);
		expect(labelledActions('meld', labels)).toEqual(['login', 'logout', 'login_failed']);
		expect(labelledActions('  ', labels)).toEqual([]);
		expect(labelledActions('x', undefined)).toEqual([]);
	});

	test('dates are whole days in the browser time zone, both included', () => {
		const q = auditQuery(
			{ q: ' angemeldet ', type: 'signins', from: '2026-11-02', to: '2026-11-03' },
			labels
		);
		expect(q).toEqual({
			q: 'angemeldet',
			actions: 'login',
			type: 'signins',
			from: new Date(2026, 10, 2).toISOString(),
			to: new Date(new Date(2026, 10, 4).getTime() - 1).toISOString()
		});
	});

	test('no filters, no parameters; a date that is none is left out', () => {
		expect(auditQuery({ q: '', type: '', from: 'soon', to: '' }, labels)).toEqual({
			q: undefined,
			actions: undefined,
			type: undefined,
			from: undefined,
			to: undefined
		});
	});
});

describe('requests', () => {
	test('a page of the matches with how many match', async () => {
		vi.stubGlobal('fetch', (url: string) => {
			calls.push(url);
			const data = {
				entries: [{ id: 7, action: 'login', details: 'User logged in', created_at: '2026-11-02 10:00:00' }],
				total: 51,
				all: 900
			};
			return Promise.resolve(
				new Response(JSON.stringify({ success: true, data }), {
					headers: { 'content-type': 'application/json' }
				})
			);
		});
		const page = await searchAuditLog({ q: 'anna', type: 'people', limit: 50, offset: 50 });
		expect(page.total).toBe(51);
		expect(page.all).toBe(900);
		expect(page.rows.map((r) => r.id)).toEqual([7]);
		const url = new URL(calls[0]!, 'https://console.test');
		expect(url.pathname).toBe('/api/settings/audit/search');
		expect(Object.fromEntries(url.searchParams)).toEqual({
			q: 'anna',
			type: 'people',
			limit: '50',
			offset: '50'
		});
	});

	test('the export asks for the same filters and names the file as the server does', async () => {
		vi.stubGlobal('fetch', (url: string) => {
			calls.push(url);
			return Promise.resolve(
				new Response('\uFEFFid,time\r\n', {
					headers: {
						'content-type': 'text/csv; charset=utf-8',
						'content-disposition': 'attachment; filename="audit-log-2026-12-02.csv"'
					}
				})
			);
		});
		const { filename } = await exportAuditLog({
			q: 'anna',
			type: undefined,
			from: '2026-11-01T23:00:00.000Z'
		});
		expect(filename).toBe('audit-log-2026-12-02.csv');
		expect(calls).toEqual(['/api/settings/audit/export?q=anna&from=2026-11-01T23%3A00%3A00.000Z']);
	});

	test('a refused export says why', async () => {
		vi.stubGlobal('fetch', () =>
			Promise.resolve(
				new Response(JSON.stringify({ success: false, error: 'Enter dates as YYYY-MM-DD.' }), {
					status: 400,
					headers: { 'content-type': 'application/json' }
				})
			)
		);
		await expect(exportAuditLog({ to: 'x' })).rejects.toThrow('Enter dates as YYYY-MM-DD.');
	});
});
