/**
 * Devices › Add › Silent install (console/routes/silentinstall): the values
 * of a silent install of NeoDesk Companion for this server, and the download
 * of the release's MSI with an install.cmd. Both need enrollment.manage.
 */

import * as v from 'valibot';
import { api, download } from './client.ts';

const Str = v.optional(
	v.pipe(
		v.nullable(v.string()),
		v.transform((s) => s ?? '')
	),
	''
);

export const SilentInstallServer = v.object({ id_server: Str, key: Str, api_server: Str });
export type SilentInstallServer = v.InferOutput<typeof SilentInstallServer>;

export const SilentInstallPackage = v.object({
	arch: v.string(),
	name: v.string(),
	size_bytes: v.number(),
	download_url: v.optional(Str, '')
});
export type SilentInstallPackage = v.InferOutput<typeof SilentInstallPackage>;

export const SilentInstallSetup = v.object({
	server: SilentInstallServer,
	release: v.nullable(v.object({ tag: v.string(), packages: v.array(SilentInstallPackage) }))
});
export type SilentInstallSetup = v.InferOutput<typeof SilentInstallSetup>;

export function getSilentInstallSetup(signal?: AbortSignal): Promise<SilentInstallSetup> {
	return api(SilentInstallSetup, '/api/panel/companion/setup', { signal });
}

export interface InstallerInput {
	token: string;
	/** A folder id; 0 for none */
	group: number;
	arch: string;
}

/**
 * The zip with the Companion's MSI and install.cmd. The token is in the
 * body, not the address, so it stays out of logs.
 */
export function downloadInstaller(body: InstallerInput): Promise<{ blob: Blob; filename: string }> {
	return download('/api/panel/companion/installer', 'neodesk-companion.zip', {
		token: body.token,
		group: body.group || null,
		arch: body.arch
	});
}
