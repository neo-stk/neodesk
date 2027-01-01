/**
 * Client setup (/keys): the values a RustDesk client needs, the server API
 * key for scripts, and what the connection diagram needs
 * (routes/dashboard.routes.js, routes/keys.routes.js, routes/settings.routes.js).
 */

import * as v from 'valibot';
import { api } from './client.ts';

const Text = v.optional(
	v.pipe(
		v.nullable(v.union([v.string(), v.number()])),
		v.transform((s) => (s === null ? '' : String(s)))
	),
	''
);

/** GET /api/dashboard/client-config: every value, the config string and the QR's text in one answer */
const ApiKey = v.object({ data: v.object({ key: Text, masked: v.optional(v.boolean(), true) }) });

/** What the server shows when it has no API key file */
export const NO_API_KEY = '••••••••';

/**
 * The server API key, shortened (any signed-in account), from the server
 * info: unlike /api/keys/api it answers without a 404 when there is no key.
 */
export async function getMaskedApiKey(signal?: AbortSignal): Promise<string> {
	const out = await api(v.object({ data: v.object({ api_key_masked: Text }) }), '/api/keys/server-info', {
		signal
	});
	return out.data.api_key_masked;
}

/** The whole server API key: super admins only */
export async function getFullApiKey(): Promise<string> {
	return (await api(ApiKey, '/api/keys/api', { query: { show: 'true' } })).data.key;
}

/** The key file (id_ed25519.pub) as text, for a download made in the browser */
export const KEY_FILE_URL = '/api/keys/public/download';
