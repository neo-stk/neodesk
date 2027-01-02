/**
 * Contents that never belong in the public demo: a private key, a database
 * or an archive, such as the instance's backup. build.ts writes nothing when
 * an answer of the recording holds one, and looks through the finished build
 * once more: at its files and at every value in demo/data.json.
 */
import fs from 'node:fs';
import path from 'node:path';
import zlib from 'node:zlib';

const PRIVATE_KEY = /-----BEGIN [A-Z ]*PRIVATE KEY-----\s*(?:\\n)?\s*[\w+/]/;
const BASE64 = /^(?:data:[^,]*;base64,)?([A-Za-z0-9+/\s]{16,}={0,2})\s*$/;

/** What a file is that must not be published, null for nothing */
function forbiddenFile(data: Buffer): string | null {
	const starts = data.subarray(0, 16).toString('latin1');
	if (starts.startsWith('SQLite format 3')) return 'a database';
	if (starts.startsWith('\x1f\x8b')) return 'a gzip archive';
	if (starts.startsWith('PK\x03\x04')) return 'a zip archive';
	if (data.subarray(257, 262).toString('latin1') === 'ustar') return 'a tar archive';
	return PRIVATE_KEY.test(data.toString('latin1')) ? 'a private key' : null;
}

/** What a recorded answer holds that must not be published, Base64 decoded, null for nothing */
export function forbidden(body: unknown): string | null {
	if (typeof body === 'string') {
		const encoded = BASE64.exec(body)?.[1];
		return (
			forbiddenFile(Buffer.from(body, 'latin1')) ??
			(encoded ? forbiddenFile(Buffer.from(encoded, 'base64')) : null)
		);
	}
	if (!body || typeof body !== 'object') return null;
	for (const value of Object.values(body)) {
		const what = forbidden(value);
		if (what) return what;
	}
	return null;
}

/** The answers that hold something forbidden, as "<path> holds <what>" */
export function forbiddenAnswers(answers: Record<string, { body: unknown }>): string[] {
	return Object.entries(answers).flatMap(([key, a]) => {
		const what = forbidden(a.body);
		return what ? [`${key} holds ${what}`] : [];
	});
}

/** The same for a finished build: its files, and the answers in demo/data.json */
export function forbiddenInBuild(dir: string): string[] {
	const found: string[] = [];
	for (const entry of fs.readdirSync(dir, { recursive: true, withFileTypes: true })) {
		if (!entry.isFile()) continue;
		const file = path.join(entry.parentPath, entry.name);
		const data = fs.readFileSync(file);
		// nginx sends <file>.gz for <file>: fine while it is that file
		const plain = file.replace(/\.gz$/, '');
		if (plain !== file && fs.existsSync(plain) && zlib.gunzipSync(data).equals(fs.readFileSync(plain)))
			continue;
		const what = forbiddenFile(data);
		if (what) found.push(`${path.relative(dir, file).replaceAll(path.sep, '/')} is or holds ${what}`);
	}
	const { answers } = JSON.parse(fs.readFileSync(path.join(dir, 'demo/data.json'), 'utf8')) as {
		answers: Record<string, { body: unknown }>;
	};
	return [...found, ...forbiddenAnswers(answers).map((x) => `demo/data.json: ${x}`)];
}
