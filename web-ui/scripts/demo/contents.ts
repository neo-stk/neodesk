/**
 * Contents that never belong in the public demo: a private key, a database
 * or an archive, such as the instance's backup. build.ts writes nothing when
 * an answer of the recording holds one.
 */

const FORBIDDEN: [what: string, starts: string][] = [
	['a database', 'SQLite format 3\0'],
	['a gzip archive', '\x1f\x8b'],
	['a zip archive', 'PK\x03\x04']
];
const PRIVATE_KEY = /-----BEGIN [A-Z ]*PRIVATE KEY/;
/** The same as Base64, as JSON or a text file may hold it; each starts a value */
const ENCODED: [what: string, rx: RegExp][] = [
	['a database', /(?<![\w+/])U1FMaXRlIGZvcm1hdCAz/],
	['a gzip archive', /(?<![\w+/])H4sI[\w+/]{20}/],
	['a zip archive', /(?<![\w+/])UEsDB[\w+/]{20}/],
	['a private key', /(?<![\w+/])LS0tLS1CRUdJTi[\w+/]{4,24}(?:UFJJVkFUR|BSSVZBVE|QUklWQVRF)/]
];

/** What an answer's body holds that must not be published, null for nothing */
export function forbidden(body: unknown): string | null {
	const file = body as { base64?: unknown } | null;
	const text =
		file && typeof file.base64 === 'string'
			? Buffer.from(file.base64, 'base64').toString('latin1')
			: typeof body === 'string'
				? body
				: (JSON.stringify(body) ?? '');
	const found =
		FORBIDDEN.find(([, starts]) => text.startsWith(starts)) ?? ENCODED.find(([, rx]) => rx.test(text));
	return PRIVATE_KEY.test(text) ? 'a private key' : (found?.[0] ?? null);
}
