// @vitest-environment node
/**
 * Every CSS custom property a console page reads without a fallback is set
 * somewhere: in the kit (tokens, components) or in the console itself. A
 * token the kit drops (as `--radius-sm` and `--shadow-float` went with the
 * Tidy look) otherwise turns a page's corner square or its shadow off
 * without a word, because an unknown var() makes the whole declaration
 * invalid.
 */
import fs from 'node:fs';
import path from 'node:path';
import { expect, test } from 'vitest';

const UI = path.resolve(__dirname, '../../..');

function files(dir: string): string[] {
	return fs.readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
		const full = path.join(dir, e.name);
		if (e.isDirectory()) return e.name === 'node_modules' ? [] : files(full);
		return /\.(svelte|css|ts|html)$/.test(e.name) ? [full] : [];
	});
}

const sources = [...files(path.join(UI, 'src')), ...files(path.join(UI, 'kit', 'src', 'lib'))].map((f) => ({
	file: path.relative(UI, f).split(path.sep).join('/'),
	text: fs.readFileSync(f, 'utf8')
}));

/** Properties something sets: in a rule, as style:--x, through setProperty or by name in a string */
const defined = new Set<string>();
for (const { text } of sources) {
	for (const re of [
		/(--[\w-]+)\s*:/g,
		/style:(--[\w-]+)/g,
		/setProperty\(\s*['"`](--[\w-]+)/g,
		/['"`](--[\w-]+)['"`]/g
	]) {
		for (const m of text.matchAll(re)) defined.add(m[1]!);
	}
}

test('no console page reads a CSS token that nothing sets', () => {
	const unknown: string[] = [];
	for (const { file, text } of sources) {
		if (!file.startsWith('src/')) continue;
		// var(--name) with nothing after the name: no fallback
		for (const m of text.matchAll(/var\(\s*(--[\w-]+)\s*\)/g)) {
			if (!defined.has(m[1]!)) unknown.push(`${file}: ${m[1]}`);
		}
	}
	expect([...new Set(unknown)]).toEqual([]);
});
