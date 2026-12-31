/**
 * Server management (routes/server-management.routes.js): the machine that
 * runs the console, its files (to list and read only) and NeoDesk's
 * system services. Every call needs server.config.
 *
 * These routes answer `{ success: true, ...fields }` without a data
 * envelope; errors are `{ success: false, error }` with 400 or 500.
 */

import * as v from 'valibot';
import { api, TimeMsOr0 } from './client.ts';
import { Bool, NumOrNull, Str, Texts } from './lists.ts';

/* ── Info and resources ── */

export const ServerInfo = v.looseObject({
	platform: Str,
	arch: Str,
	node_version: Str,
	pid: NumOrNull,
	file_roots: Texts,
	/** The NeoDesk (Go) server; null when it did not answer */
	server: v.optional(
		v.nullable(
			v.looseObject({
				running: Bool,
				uptime_seconds: NumOrNull,
				version: v.optional(v.nullable(v.string()), null)
			})
		),
		null
	)
});
export type ServerInfo = v.InferOutput<typeof ServerInfo>;

export function getServerInfo(signal?: AbortSignal) {
	return api(ServerInfo, '/api/server-management/info', { signal });
}

const Sample = v.looseObject({ at: TimeMsOr0, cpu_percent: NumOrNull, mem_percent: NumOrNull });
export type Sample = v.InferOutput<typeof Sample>;

const Disk = v.looseObject({ mount: Str, fs: Str, size_bytes: NumOrNull, used_bytes: NumOrNull });
export type Disk = v.InferOutput<typeof Disk>;

export const Snapshot = v.looseObject({
	cpu_percent: NumOrNull,
	mem: v.optional(
		v.looseObject({ total_bytes: NumOrNull, used_bytes: NumOrNull, used_percent: NumOrNull }),
		{}
	),
	load: v.optional(v.array(v.union([v.number(), v.string()])), []),
	uptime_seconds: NumOrNull,
	node_uptime_seconds: NumOrNull,
	cpu_count: NumOrNull,
	cpu_model: Str,
	platform: Str,
	arch: Str,
	hostname: Str,
	release: Str,
	osVersion: Str,
	node_version: Str,
	disks: v.optional(v.array(Disk), []),
	history: v.optional(v.array(Sample), [])
});
export type Snapshot = v.InferOutput<typeof Snapshot>;

export async function getResources(signal?: AbortSignal): Promise<Snapshot> {
	const out = await api(v.looseObject({ snapshot: Snapshot }), '/api/server-management/resources', {
		signal
	});
	return out.snapshot;
}

/** One of the two NeoDesk servers in GET /api/server/status */
const ServerPart = v.optional(
	v.nullable(v.looseObject({ status: v.optional(v.string()), online: v.optional(v.boolean()) })),
	null
);
export type ServerPart = v.InferOutput<typeof ServerPart>;

const ServerStatus = v.pipe(
	v.looseObject({
		data: v.optional(v.looseObject({ hbbs: ServerPart, hbbr: ServerPart })),
		hbbs: ServerPart,
		hbbr: ServerPart
	}),
	v.transform((o) => ({ hbbs: o.data?.hbbs ?? o.hbbs, hbbr: o.data?.hbbr ?? o.hbbr }))
);

/** Whether the ID server (hbbs) and the relay server (hbbr) run */
export function getServerStatus(signal?: AbortSignal) {
	return api(ServerStatus, '/api/server/status', { signal });
}

/* ── Files ── */

export const FileEntry = v.looseObject({
	name: Str,
	path: Str,
	type: v.optional(v.picklist(['dir', 'file', 'symlink'])),
	is_directory: Bool,
	is_symlink: Bool,
	size_bytes: NumOrNull,
	mtime: v.optional(v.unknown()),
	mode: NumOrNull
});
export type FileEntry = v.InferOutput<typeof FileEntry>;

const Listing = v.pipe(
	v.looseObject({
		cwd: Str,
		path: Str,
		entries: v.optional(v.array(FileEntry)),
		items: v.optional(v.array(FileEntry))
	}),
	v.transform((o) => ({ cwd: o.cwd || o.path, entries: o.entries ?? o.items ?? [] }))
);
export type Listing = v.InferOutput<typeof Listing>;

const enc = encodeURIComponent;

export function listFiles(path: string, signal?: AbortSignal) {
	return api(Listing, '/api/server-management/files', { query: { path }, signal });
}

export const FileContent = v.looseObject({
	path: Str,
	size_bytes: NumOrNull,
	is_binary: Bool,
	binary: Bool,
	truncated: Bool,
	content: Str
});
export type FileContent = v.InferOutput<typeof FileContent>;

export function readFile(path: string) {
	return api(FileContent, '/api/server-management/files/read', { query: { path } });
}

/* ── Services ── */

export const Service = v.looseObject({
	name: Str,
	description: Str,
	state: Str,
	status: Str,
	sub: Str
});
export type Service = v.InferOutput<typeof Service>;

const ServiceList = v.looseObject({ platform: Str, services: v.optional(v.array(Service), []) });

export function listServices(signal?: AbortSignal) {
	return api(ServiceList, '/api/server-management/services', { signal });
}

export type ServiceAction = 'start' | 'stop' | 'restart' | 'reload' | 'enable' | 'disable';

const ActionResult = v.looseObject({ exit_code: v.optional(v.nullable(v.number())) });

export function controlService(name: string, action: ServiceAction) {
	return api(ActionResult, `/api/server-management/services/${enc(name)}/${action}`, { method: 'POST' });
}
