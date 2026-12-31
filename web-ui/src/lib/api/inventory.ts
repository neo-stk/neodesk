/**
 * The hardware list (routes/inventory.routes.js, GET /api/inventory): one
 * row per device whose agent sent a report, or the plain device list
 * (source "peer_list") when no agent ever did. Paged by the server; the
 * page reads every page. A device's full report is in the device panel
 * (api/device-agent.ts).
 */

import * as v from 'valibot';
import { api } from './client.ts';

const Str = v.optional(
	v.pipe(
		v.nullable(v.union([v.string(), v.number()])),
		v.transform((s) => (s === null ? '' : String(s)))
	),
	''
);

/** A number the server may leave out or send as text; null when unknown */
const Num = v.optional(
	v.pipe(
		v.nullable(v.union([v.number(), v.string()])),
		v.transform((n) => {
			if (n === null || n === '') return null;
			const num = Number(n);
			return Number.isFinite(num) ? num : null;
		})
	),
	null
);

export const InventoryRow = v.looseObject({
	device_id: v.pipe(v.union([v.string(), v.number()]), v.transform(String)),
	hostname: Str,
	os: Str,
	os_name: Str,
	cpu: Str,
	cpu_cores: Num,
	cpu_percent: Num,
	memory_total_bytes: Num,
	memory_used_bytes: Num,
	disk_count: Num,
	/** The fullest disk: its use in percent, mount point and free bytes */
	disk_max_used_percent: Num,
	disk_max_mount: Str,
	disk_max_free_bytes: Num,
	collected_at: Str,
	last_seen: Str,
	source: Str
});
export type InventoryRow = v.InferOutput<typeof InventoryRow>;

const Page = v.looseObject({
	devices: v.optional(v.nullable(v.array(InventoryRow)), null),
	total: Num,
	total_pages: Num
});

/** The most pages read in one batch (100 rows each), as the old page did */
export const MAX_PAGES = 50;

function getPage(page: number, signal?: AbortSignal) {
	return api(Page, '/api/inventory', { query: { limit: 100, page }, signal });
}

/**
 * A batch of up to MAX_PAGES pages starting at `startPage`, returning the
 * deduplicated rows plus totals so the page can tell the person when more
 * pages remain and load them on demand. `peerList` is true when the rows are
 * the plain device list (no agent sent a report).
 */
export async function listInventory(
	signal?: AbortSignal,
	startPage = 1
): Promise<{
	rows: InventoryRow[];
	peerList: boolean;
	total: number;
	totalPages: number;
	loadedPages: number;
}> {
	const first = await getPage(startPage, signal);
	const totalPages = Math.max(startPage, first.total_pages ?? startPage);
	const endPage = Math.min(startPage + MAX_PAGES - 1, totalPages);
	const rest = await Promise.all(
		Array.from({ length: Math.max(0, endPage - startPage) }, (_, i) => getPage(startPage + 1 + i, signal))
	);
	// A device that moved between pages while they were read comes twice: keep the first
	const seen = new Set<string>();
	const rows = [first, ...rest]
		.flatMap((p) => p.devices ?? [])
		.filter((r) => !seen.has(r.device_id) && !!seen.add(r.device_id));
	const total = first.total ?? rows.length;
	return {
		rows,
		peerList: rows.some((r) => r.source === 'peer_list'),
		total,
		totalPages,
		loadedPages: endPage
	};
}
