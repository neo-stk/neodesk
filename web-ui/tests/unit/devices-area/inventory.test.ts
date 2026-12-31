import * as v from 'valibot';
import { afterEach, describe, expect, test, vi } from 'vitest';
import { InventoryRow, listInventory, MAX_PAGES } from '../../../src/lib/api/inventory.ts';
import {
	countLine,
	fullDisks,
	fullMemory,
	hasDiskData,
	matches,
	osFamily,
	osName,
	osSummary,
	osText,
	rowName,
	updatedAt
} from '../../../src/lib/devices-area/inventory.ts';
import { joinSentences } from '../../../src/lib/devices-area/sentences.ts';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';
import { percent } from '#lib/util/numbers.ts';

const row = (o: Record<string, unknown>) => v.parse(InventoryRow, { device_id: '1', ...o });

afterEach(() => vi.unstubAllGlobals());

describe('names and systems', () => {
	test('the host name unless it is the ID again', () => {
		expect(rowName(row({ device_id: '900', hostname: 'reception' }))).toBe('reception');
		expect(rowName(row({ device_id: '900', hostname: '900' }))).toBe('');
		expect(rowName(row({ device_id: '900', hostname: null }))).toBe('');
	});

	test('the version is not said twice', () => {
		expect(osText({ os: 'macOS 15.1 15.1', os_name: 'macOS 15.1' })).toBe('macOS 15.1');
		expect(osText({ os: 'Debian 12 12', os_name: 'Debian 12' })).toBe('Debian 12');
		expect(osText({ os: 'Windows 11 Pro 23H2 (22631.4460)', os_name: 'Windows 11 Pro' })).toBe(
			'Windows 11 Pro 23H2 (22631.4460)'
		);
		expect(osText({ os: 'Ubuntu 24.04', os_name: '' })).toBe('Ubuntu 24.04');
	});

	test('the system without build numbers, and its family', () => {
		expect(osName({ os: 'Windows 11 Pro 23H2 (22631.4460)', os_name: '' })).toBe('Windows 11 Pro 23H2');
		expect(osName({ os: 'whatever', os_name: ' Windows 11 Pro ' })).toBe('Windows 11 Pro');
		expect(osFamily('Windows 10 Pro')).toBe('windows');
		expect(osFamily('Ubuntu 24.04')).toBe('linux');
		expect(osFamily('macOS 15.1')).toBe('apple');
		expect(osFamily('Android 14')).toBe('other');
	});

	test('search: ID, host name, system or CPU, any case', () => {
		const r = row({ device_id: '900100001', hostname: 'Reception', os: 'Windows 11', cpu: 'Intel Core i5' });
		expect(matches(r, 'recep')).toBe(true);
		expect(matches(r, '0100001')).toBe(true);
		expect(matches(r, 'windows')).toBe(true);
		expect(matches(r, 'i5')).toBe(true);
		expect(matches(r, 'linux')).toBe(false);
		expect(matches(r, '  ')).toBe(true);
	});
});

describe('updated', () => {
	test('the collection time, else the last time seen, as RFC 3339 with a zone', () => {
		const at = (o: Record<string, unknown>) => updatedAt(row(o))?.toISOString() ?? null;
		// the API writes no time without a zone, and such text is no time
		expect(at({ last_seen: '2026-11-21 10:00:00' })).toBeNull();
		expect(at({ last_seen: '2026-11-21T10:00:00Z' })).toBe('2026-11-21T10:00:00.000Z');
		expect(at({ last_seen: '2026-11-21T10:00:00.123456Z' })).toBe('2026-11-21T10:00:00.123Z');
		expect(at({ last_seen: '2026-11-21T11:00:00+01:00' })).toBe('2026-11-21T10:00:00.000Z');
		expect(at({ collected_at: '2026-11-21T09:00:00.000Z', last_seen: '2026-11-21T10:00:00.000Z' })).toBe(
			'2026-11-21T09:00:00.000Z'
		);
		expect(at({})).toBeNull();
	});
});

describe('count line', () => {
	const rows = [
		row({ cpu_percent: 10 }),
		row({ device_id: '2', cpu_percent: '31' }),
		row({ device_id: '3' })
	];

	test('devices, average load and what the search shows', () => {
		// The load comes as a percent in the reader's format, the text holds no % sign
		setFormatPrefs({ formats: 'de-DE' });
		expect(countLine(rows, false, false, 3)).toEqual([
			{ key: 'inventory.count_many', params: { count: 3 } },
			{ key: 'inventory.count_cpu', params: { cpu: '21\u00a0%' } }
		]);
		setFormatPrefs({ formats: 'auto' });
		expect(countLine(rows.slice(2), false, true, 0)).toEqual([
			{ key: 'inventory.count_one', params: { count: 1 } },
			{ key: 'inventory.count_shown', params: { count: 0 } }
		]);
		expect(countLine([], false, false, 0)).toEqual([]);
		expect(countLine(rows, true, false, 3)).toEqual([
			{ key: 'inventory.count_no_reports', params: { count: 3 } }
		]);
		expect(countLine(rows, false, false, 3, 6200)).toEqual([
			{ key: 'inventory.count_partial', params: { loaded: 3, total: 6200 } },
			{ key: 'inventory.count_cpu', params: { cpu: '21%' } }
		]);
	});

	test('sentences with the same placeholder keep their own numbers', () => {
		const strings: Record<string, string> = {
			'inventory.count_many': '{count} devices.',
			'inventory.count_shown': '{count} shown.'
		};
		const out = joinSentences(
			[
				{ key: 'inventory.count_many', params: { count: 12 } },
				{ key: 'inventory.count_shown', params: { count: 3 } }
			],
			(k) => strings[k] ?? k
		);
		expect(out.text).toBe('{0_count} devices. {1_count} shown.');
		expect(out.values).toEqual({ '0_count': 12, '1_count': 3 });
	});
});

describe('side column', () => {
	test('systems: families in order, the most common names first', () => {
		const rows = [
			row({ device_id: 'a', os: 'Windows 11 Pro 23H2 (1)', os_name: 'Windows 11 Pro' }),
			row({ device_id: 'b', os: 'Windows 11 Pro 23H2 (2)', os_name: 'Windows 11 Pro' }),
			row({ device_id: 'c', os: 'Windows 10 Pro', os_name: 'Windows 10 Pro' }),
			row({ device_id: 'd', os: 'Ubuntu 24.04', os_name: 'Ubuntu 24.04' }),
			row({ device_id: 'e', os: 'macOS 15.1', os_name: 'macOS 15.1' }),
			row({ device_id: 'f', os: '', os_name: '' })
		];
		const s = osSummary(rows);
		expect(s.families).toEqual([
			{ id: 'windows', count: 3 },
			{ id: 'linux', count: 1 },
			{ id: 'apple', count: 1 }
		]);
		expect(s.top[0]).toEqual({ name: 'Windows 11 Pro', count: 2 });
		expect(s.top.map((x) => x.name).slice(1)).toEqual(['macOS 15.1', 'Ubuntu 24.04', 'Windows 10 Pro']);
		expect(s.more).toBe(0);
	});

	test('more than six systems: the rest are counted', () => {
		const rows = Array.from({ length: 9 }, (_, i) => row({ device_id: String(i), os_name: `System ${i}` }));
		const s = osSummary(rows);
		expect(s.top).toHaveLength(6);
		expect(s.more).toBe(3);
	});

	test('almost full: disks and memory over 90 %, fullest first', () => {
		const rows = [
			row({ device_id: 'a', disk_max_used_percent: 93.6 }),
			row({ device_id: 'b', disk_max_used_percent: 90 }),
			row({ device_id: 'c', disk_max_used_percent: 99, memory_total_bytes: 1000, memory_used_bytes: 950 }),
			row({ device_id: 'd', memory_total_bytes: 1000, memory_used_bytes: 920 }),
			row({ device_id: 'e', memory_total_bytes: 1000, memory_used_bytes: 900 })
		];
		expect(fullDisks(rows).map((r) => r.device_id)).toEqual(['c', 'a']);
		expect(fullMemory(rows).map((m) => [m.row.device_id, m.pct])).toEqual([
			['c', 95],
			['d', 92]
		]);
		expect(hasDiskData(rows)).toBe(true);
		expect(hasDiskData([row({})])).toBe(false);
		expect(percent(5, 0)).toBeNull();
		expect(percent(null, 10)).toBeNull();
		expect(percent(15, 10)).toBe(100);
	});
});

describe('GET /api/inventory', () => {
	function pages(total: number) {
		const seen: number[] = [];
		vi.stubGlobal('fetch', async (input: string) => {
			const url = new URL(input, location.origin);
			const page = Number(url.searchParams.get('page'));
			seen.push(page);
			const body = {
				devices: [{ device_id: `d${page}`, source: page === 2 ? 'peer_list' : undefined }],
				total_pages: total
			};
			return new Response(JSON.stringify(body), {
				status: 200,
				headers: { 'Content-Type': 'application/json' }
			});
		});
		return seen;
	}

	test('reads every page, the rest after the first all at once', async () => {
		const seen = pages(3);
		const out = await listInventory();
		expect(out.rows.map((r) => r.device_id)).toEqual(['d1', 'd2', 'd3']);
		expect(seen[0]).toBe(1);
		expect([...seen].sort()).toEqual([1, 2, 3]);
		expect(out.peerList).toBe(true);
	});

	test('a device on two pages (it moved while they were read) is listed once', async () => {
		vi.stubGlobal('fetch', async (input: string) => {
			const page = Number(new URL(input, location.origin).searchParams.get('page'));
			const devices =
				page === 1 ? [{ device_id: 'a' }, { device_id: 'b' }] : [{ device_id: 'b' }, { device_id: 'c' }];
			return new Response(JSON.stringify({ devices, total_pages: 2 }), {
				status: 200,
				headers: { 'Content-Type': 'application/json' }
			});
		});
		const out = await listInventory();
		expect(out.rows.map((r) => r.device_id)).toEqual(['a', 'b', 'c']);
	});

	test('stops after fifty pages, as the old page did', async () => {
		const seen = pages(400);
		const out = await listInventory();
		expect(seen).toHaveLength(MAX_PAGES);
		expect(out.rows).toHaveLength(MAX_PAGES);
		expect(out.totalPages).toBe(400);
		expect(out.loadedPages).toBe(MAX_PAGES);

		const next = await listInventory(undefined, out.loadedPages + 1);
		expect(next.rows[0]?.device_id).toBe(`d${MAX_PAGES + 1}`);
		expect(next.loadedPages).toBe(MAX_PAGES * 2);
	});
});
