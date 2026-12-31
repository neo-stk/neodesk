/**
 * NeoDesk Companion releases (console/routes/phase45): the signed
 * Companion release this server imported from GitHub and serves on
 * /portal. Reading and importing need enrollment.manage.
 */

import * as v from 'valibot';
import { api } from './client.ts';

export const CompanionRelease = v.looseObject({
	tag: v.optional(v.nullable(v.string()), ''),
	imported_at: v.optional(v.nullable(v.union([v.string(), v.number()])), null),
	manifest: v.optional(
		v.nullable(v.looseObject({ assets: v.optional(v.nullable(v.array(v.unknown()))) })),
		null
	)
});
export type CompanionRelease = v.InferOutput<typeof CompanionRelease>;

/** Imported releases, the newest first */
export async function listReleases(signal?: AbortSignal): Promise<CompanionRelease[]> {
	const out = await api(
		v.looseObject({ releases: v.optional(v.nullable(v.array(CompanionRelease))) }),
		'/api/companion-releases',
		{
			signal
		}
	);
	return out.releases ?? [];
}

/** A release the configured source offers, newest first */
export const CompanionAvailable = v.looseObject({
	tag: v.optional(v.string(), ''),
	version: v.optional(v.string(), ''),
	prerelease: v.optional(v.boolean(), false),
	/** The tag is in the local cache already */
	imported: v.optional(v.boolean(), false)
});
export type CompanionAvailable = v.InferOutput<typeof CompanionAvailable>;

/**
 * The releases the configured source offers (GitHub, a folder or an HTTPS
 * mirror), newest first, each marked whether it is imported already. A
 * source that cannot be reached throws ApiError (502 with its code).
 */
export async function availableReleases(signal?: AbortSignal): Promise<CompanionAvailable[]> {
	const out = await api(
		v.looseObject({ releases: v.optional(v.nullable(v.array(CompanionAvailable))) }),
		'/api/companion-releases/available',
		{ signal }
	);
	return out.releases ?? [];
}

/**
 * Start importing a release: the server checks its tag and answers at once,
 * then downloads and checks its files; getAutoImport says importing until
 * the import has ended and what it found. With no tag (or an empty one) it
 * takes the newest the source offers. Resolves the release's tag. A 409
 * import_running means another import runs.
 */
export async function importRelease(tag?: string): Promise<string> {
	const out = await api(
		v.looseObject({
			tag: v.optional(v.nullable(v.string())),
			running: v.optional(v.nullable(v.boolean()))
		}),
		'/api/companion-releases/sync',
		{
			method: 'POST',
			body: { tag: tag ?? '' }
		}
	);
	return out.tag ?? '';
}

/** Installers in a release */
export function installerCount(r: CompanionRelease): number {
	return r.manifest?.assets?.length ?? 0;
}

/** How many Companions of a kind (generic, embedded) run a version; '' is no version reported */
export const CompanionVersionCount = v.looseObject({
	kind: v.optional(v.nullable(v.string()), ''),
	version: v.optional(v.nullable(v.string()), ''),
	count: v.optional(v.nullable(v.number()), 0)
});
export type CompanionVersionCount = v.InferOutput<typeof CompanionVersionCount>;

/**
 * The automatic import of new releases (GET and PUT
 * /api/companion-releases/auto-import): whether it is paused, what its last
 * look found, the release installed Companions update to (offered) and the
 * versions of the Companions seen in the last 90 days.
 */
export const AutoImport = v.looseObject({
	paused: v.optional(v.nullable(v.boolean()), false),
	paused_by: v.optional(v.nullable(v.string()), ''),
	paused_at: v.optional(v.nullable(v.string()), ''),
	last_check: v.optional(v.nullable(v.string()), ''),
	/** imported, up_to_date or failed */
	last_result: v.optional(v.nullable(v.string()), ''),
	last_import: v.optional(v.nullable(v.string()), ''),
	last_import_at: v.optional(v.nullable(v.string()), ''),
	last_error: v.optional(v.nullable(v.string()), ''),
	/** How many of the newest releases stay, 0 for all (null from an older server) */
	keep_releases: v.optional(v.nullable(v.number()), null),
	interval_hours: v.optional(v.nullable(v.number()), 6),
	/** An import runs, by hand or the automatic one */
	importing: v.optional(v.nullable(v.boolean()), false),
	/** NEODESK_COMPANION_AUTO_IMPORT=off: the import doesn't run on this server */
	off: v.optional(v.nullable(v.boolean()), false),
	offered: v.optional(v.nullable(v.string()), null),
	versions: v.optional(v.nullable(v.array(CompanionVersionCount)), [])
});
export type AutoImport = v.InferOutput<typeof AutoImport>;

/** The automatic import's state */
export async function getAutoImport(signal?: AbortSignal): Promise<AutoImport> {
	return api(AutoImport, '/api/companion-releases/auto-import', { signal });
}

/** Pause or resume the automatic import; importing by hand works either way */
export async function setAutoImportPaused(paused: boolean): Promise<AutoImport> {
	return api(AutoImport, '/api/companion-releases/auto-import', { method: 'PUT', body: { paused } });
}

/** How many of the newest imported releases stay; 0 keeps all */
export async function setKeepReleases(keep_releases: number): Promise<AutoImport> {
	return api(AutoImport, '/api/companion-releases/auto-import', { method: 'PUT', body: { keep_releases } });
}

/** Where releases are imported from: GitHub, a server folder or an HTTPS mirror */
export type ImportSourceKind = 'github' | 'folder' | 'https';

/**
 * The import source (GET and PUT /api/companion-releases/source): which
 * kind, the folder's absolute path to copy releases into, and whether an
 * HTTPS mirror is set with its host. The raw mirror URL is never returned.
 */
export const ImportSource = v.looseObject({
	source: v.optional(v.picklist(['github', 'folder', 'https']), 'github'),
	path: v.optional(v.nullable(v.string()), ''),
	url_set: v.optional(v.nullable(v.boolean()), false),
	url_host: v.optional(v.nullable(v.string()), ''),
	own_key: v.optional(v.nullable(v.boolean()), false),
	require_approval: v.optional(v.nullable(v.boolean()), false),
	approved_tag: v.optional(v.nullable(v.string()), '')
});
export type ImportSource = v.InferOutput<typeof ImportSource>;

/** Where releases are imported from. Needs an admin. */
export async function getImportSource(signal?: AbortSignal): Promise<ImportSource> {
	return api(ImportSource, '/api/companion-releases/source', { signal });
}

/**
 * Change the import source. The mirror URL must be https; the server checks
 * it too and may answer a 400 with the reason. A folder import reads from
 * NEODESK_COMPANION_RELEASE_DIR or the data folder, so there is nothing more
 * to send for it. Needs an admin.
 */
export async function setImportSource(body: {
	source: ImportSourceKind;
	url: string;
}): Promise<ImportSource> {
	return api(ImportSource, '/api/companion-releases/source', { method: 'PUT', body });
}

const UpdateGroup = v.picklist(['pilot', 'production', '']);
export type UpdateGroup = v.InferOutput<typeof UpdateGroup>;

const Rollout = v.object({
	groups: v.array(
		v.object({
			name: UpdateGroup,
			tag: v.string(),
			version: v.string(),
			rollback_from: v.string(),
			rollback_tags: v.array(v.string()),
			results: v.record(v.string(), v.number())
		})
	),
	devices: v.array(
		v.object({
			device_id: v.string(),
			group: UpdateGroup,
			kind: v.string(),
			version: v.string(),
			platform: v.string(),
			assignable: v.boolean(),
			result: v.string(),
			seen_at: v.string()
		})
	),
	releases: v.array(v.string()),
	/** Companions without a group follow Production's release while it is on */
	require_approval: v.optional(v.boolean(), false)
});
export type Rollout = v.InferOutput<typeof Rollout>;

export type RolloutChange =
	| { action: 'assign'; device_id: string; group: UpdateGroup }
	| { action: 'pin' | 'rollback'; group: UpdateGroup; tag: string; expected_tag: string }
	| { action: 'promote'; tag: string; expected_tag: string };

const rolloutPath = '/api/companion-releases/rollout';

export function getRollout(): Promise<Rollout> {
	return api(Rollout, rolloutPath);
}

export function changeRollout(body: RolloutChange): Promise<Rollout> {
	return api(Rollout, rolloutPath, { method: 'PUT', body });
}

/**
 * Whether an ungrouped Companion needs the admin's approval before it
 * updates, and the release it updates to while approval is on ('' for none
 * yet). From the rollout state; needs an admin.
 */
const RolloutApproval = v.looseObject({
	require_approval: v.optional(v.nullable(v.boolean()), false),
	approved_tag: v.optional(v.nullable(v.string()), '')
});

export async function getRolloutApproval(
	signal?: AbortSignal
): Promise<{ requireApproval: boolean; approvedTag: string }> {
	const out = await api(RolloutApproval, rolloutPath, { signal });
	return { requireApproval: !!out.require_approval, approvedTag: out.approved_tag ?? '' };
}

/** Turn approval before rollout on or off. Needs an admin. */
export async function setApproval(on: boolean): Promise<void> {
	await api(RolloutApproval, rolloutPath, { method: 'PUT', body: { action: 'approval', on } });
}
