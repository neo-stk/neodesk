import fs from 'node:fs';
import path from 'node:path';
import { expect, test } from 'vitest';
import { MINOR_DIGITS } from '#lib/i18n/currencies.ts';

test("the console turns minor units into amounts with the digits of the server's table", () => {
	const file = path.resolve(__dirname, '../../../../neodesk-server/money/iso4217.go');
	const entries = fs.readFileSync(file, 'utf8').matchAll(/"([A-Z]{3})": (\d)/g);
	const server = Object.fromEntries([...entries].map(([, code = '', digits]) => [code, Number(digits)]));
	expect(Object.keys(server).length).toBeGreaterThan(100);
	expect(MINOR_DIGITS).toEqual(server);
});
