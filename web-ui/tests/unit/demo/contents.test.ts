// @vitest-environment node
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { gzipSync } from 'node:zlib';
import { expect, test } from 'vitest';
import { forbidden, forbiddenInBuild } from '../../../scripts/demo/contents.ts';

const PEM = ['-----BEGIN EC', 'PRIVATE KEY-----'].join(' ') + '\nAAAA\n';
const tar = Buffer.alloc(512);
tar.write('ustar', 257);

test.each([
	['a private key', Buffer.from(PEM)],
	['a database', Buffer.from('SQLite format 3\0' + 'x'.repeat(40))],
	['a gzip archive', gzipSync('backup')],
	['a zip archive', Buffer.from('PK\x03\x04' + 'x'.repeat(40))],
	['a tar archive', tar]
])('the demo build refuses %s, as a file and in an answer', (what, data) => {
	const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'nd-demo-'));
	try {
		const write = (file: string, content: string | Buffer) => {
			fs.mkdirSync(path.dirname(path.join(dir, file)), { recursive: true });
			fs.writeFileSync(path.join(dir, file), content);
		};
		const answers = (body: unknown) => JSON.stringify({ answers: { '/api/settings/backup': { body } } });
		// The page itself with its compressed copy is fine
		write('index.html', '<p>Paste the private key</p>');
		write('index.html.gz', gzipSync('<p>Paste the private key</p>'));
		write(
			'demo/data.json',
			answers({ hint: '-----BEGIN PUBLIC KEY-----', base64: 'iVBORw0KGgoAAAANSUhEUg==' })
		);
		expect(forbiddenInBuild(dir)).toEqual([]);

		write('api/settings/backup', data);
		write('demo/data.json', answers({ base64: data.toString('base64') }));
		expect(forbiddenInBuild(dir)).toEqual([
			`api/settings/backup is or holds ${what}`,
			`demo/data.json: /api/settings/backup holds ${what}`
		]);
	} finally {
		fs.rmSync(dir, { recursive: true });
	}
});

test('the demo build finds a key in a text of an answer', () => {
	expect(forbidden({ data: [{ tls_key: PEM }] })).toBe('a private key');
});
