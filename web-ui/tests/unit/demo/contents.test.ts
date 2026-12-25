// @vitest-environment node
import { gzipSync } from 'node:zlib';
import { expect, test } from 'vitest';
import { forbidden } from '../../../scripts/demo/contents.ts';

const PEM = ['-----BEGIN EC', 'PRIVATE KEY-----'].join(' ') + '\nAAAA\n';
const DATABASE = 'SQLite format 3\0' + 'x'.repeat(40);
const ZIP = 'PK\x03\x04' + 'x'.repeat(40);
const file = (data: string | Buffer) => ({
	base64: Buffer.from(data as string, 'latin1').toString('base64')
});

test.each([
	['a private key', file(PEM)],
	['a private key', { data: { tls_key: PEM } }],
	['a private key', { data: { tls_key: file(PEM).base64 } }],
	['a database', file(DATABASE)],
	['a database', { file: file(DATABASE).base64 }],
	['a gzip archive', { base64: gzipSync('backup'.repeat(20)).toString('base64') }],
	['a gzip archive', { file: gzipSync('backup'.repeat(20)).toString('base64') }],
	['a zip archive', file(ZIP)],
	['a zip archive', { file: file(ZIP).base64 }]
])('the demo build refuses %s (%#)', (what, body) => {
	expect(forbidden(body)).toBe(what);
});

test('the demo build takes texts, public keys and images', () => {
	const image = { base64: 'iVBORw0KGgoAAAANSUhEUg==' };
	for (const body of [{ hint: 'Paste the private key' }, '-----BEGIN PUBLIC KEY-----', image, null, 'PK'])
		expect(forbidden(body)).toBeNull();
});
