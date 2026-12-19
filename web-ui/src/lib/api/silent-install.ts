/**
 * Devices › Add › Silent install (console/routes/silentinstall): the values
 * of a silent install of NeoDesk Companion for this server, and the download
 * of the release's MSI with an install.cmd. Both need enrollment.manage.
 */

import * as v from 'valibot';
import { ApiError, api, clientMessages, getCsrfToken } from './client.ts';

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
 * body, not the address, so it stays out of logs. Errors come as JSON
 * with the server's sentence.
 */
export async function downloadInstaller(body: InstallerInput): Promise<{ blob: Blob; filename: string }> {
	let res: Response;
	try {
		res = await fetch('/api/panel/companion/installer', {
			method: 'POST',
			credentials: 'same-origin',
			headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': getCsrfToken() },
			body: JSON.stringify({ token: body.token, group: body.group || null, arch: body.arch })
		});
	} catch {
		throw new ApiError(clientMessages.network, 0);
	}
	if (!res.ok) {
		let data: unknown = null;
		try {
			data = await res.json();
		} catch {
			/* not JSON */
		}
		const o = (data && typeof data === 'object' ? data : {}) as { error?: unknown; code?: unknown };
		const message =
			res.status === 403
				? clientMessages.permission
				: typeof o.error === 'string' && o.error
					? o.error
					: clientMessages.failed.replace('{status}', String(res.status));
		throw new ApiError(message, res.status, { code: typeof o.code === 'string' ? o.code : undefined, data });
	}
	const blob = await res.blob();
	const match = (res.headers.get('Content-Disposition') ?? '').match(/filename="?([^";]+)"?/i);
	return { blob, filename: match?.[1] || 'neodesk-companion.zip' };
}
