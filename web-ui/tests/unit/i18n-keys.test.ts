// @vitest-environment node
/**
 * Every key the console names in t() or tf() is in every language file. A
 * missing key shows the key itself (t) or the English fallback (tf) in
 * every language, so a German page shows an English label.
 */
import fs from 'node:fs';
import path from 'node:path';
import { describe, expect, test } from 'vitest';

const src = path.resolve(__dirname, '../../src');
const langDir = path.resolve(__dirname, '../../../neodesk-server/console/static/files/lang');

type Tree = { [k: string]: string | Tree };

function keysOf(tree: Tree, prefix = '', out = new Set<string>()): Set<string> {
	for (const [k, v] of Object.entries(tree)) {
		if (typeof v === 'string') out.add(prefix + k);
		else keysOf(v, `${prefix}${k}.`, out);
	}
	return out;
}

/** The other keys of count texts (tn, pluralKey), the ones a language can give more forms */
const counted = new Set<string>();

const englishKeys = keysOf(JSON.parse(fs.readFileSync(path.join(langDir, 'en.json'), 'utf8')) as Tree);

/** The literal keys of t(), tf(), tn() and pluralKey() calls, without comments (they hold made-up examples) */
function usedKeys(): Map<string, string> {
	const found = new Map<string, string>();
	const walk = (dir: string) => {
		for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
			const full = path.join(dir, entry.name);
			if (entry.isDirectory()) walk(full);
			else if (/\.(ts|svelte)$/.test(entry.name)) {
				const code = fs
					.readFileSync(full, 'utf8')
					.replace(/\/\*[\s\S]*?\*\//g, '')
					.replace(/<!--[\s\S]*?-->/g, '')
					.replace(/^\s*\/\/.*$/gm, '');
				// A key the code completes ('x.status_' + s) is not a literal key
				const where = path.relative(src, full).split(path.sep).join('/');
				for (const m of code.matchAll(/\bt[f]?\(\s*(['"])([a-z][\w-]*(?:\.[\w-]+)+)\1\s*[,)]/g)) {
					const key = m[2] ?? '';
					if (!found.has(key)) found.set(key, where);
				}
				// tn('a.b_one', 'a.b', n) and pluralKey('a.b_one', 'a.b', n) name both forms
				for (const m of code.matchAll(
					/\b(?:tn|pluralKey)\(\s*(['"])([a-z][\w-]*(?:\.[\w-]+)+)\1\s*,\s*(['"])([a-z][\w-]*(?:\.[\w-]+)+)\3\s*,/g
				)) {
					for (const key of [m[2] ?? '', m[4] ?? '']) if (!found.has(key)) found.set(key, where);
					counted.add(m[4] ?? '');
				}
				// pluralKey(`a.made_${kind}_one`, `a.made_${kind}_many`, n): every English key the other form fits
				for (const m of code.matchAll(/\b(?:tn|pluralKey)\(\s*`[^`]+`\s*,\s*`([a-z][\w.${}-]*)`\s*,/g)) {
					const pattern = new RegExp(
						`^${(m[1] ?? '').replace(/\./g, '[.]').replace(/\$\{\w+\}/g, '[a-z0-9_]+')}$`
					);
					for (const key of englishKeys) if (pattern.test(key)) counted.add(key);
				}
				// checksKey('network.x', n) counts with pluralKey('network.x_one', 'network.x', n)
				for (const m of code.matchAll(/\bchecksKey\(\s*(['"])([a-z][\w-]*(?:\.[\w-]+)+)\1\s*,/g))
					counted.add(m[2] ?? '');
			}
		}
	};
	walk(src);
	// The shared UI kit's components name keys of NeoDesk's language files too
	walk(path.resolve(src, '../kit/src/lib'));
	return found;
}

const used = usedKeys();

/** Product, protocol and system names stay as they are in every language */
const NAMES =
	/NeoDesk|MeshAgent|MeshCentral|MeshID|RustDesk|Google Fonts|Wake-on-LAN|Windows|macOS|Linux|Docker|Base64|StartTLS|NameID|Entity ID|Assertion Consumer Service|Common Event Format/;

/** Words German writes the same as English, including the Wazuh product name and the terms Cluster and Indexer. */
const SAME_IN_GERMAN = new Set(
	`adapter alias app auto branding bucket chat claims client code codec companions compliance computer container cron
	dashboards demo details display domain downloads emoji export facility firmware format gateway hardware hash
	header host hostname images import info intel internet kernel layout link links live logo mail mails name
	normal offline online operator optional organisation passkey pause payload person ping port ports position
	region relay scopes server software status support system tag tags team teams terminal test text ticket
	tickets token tokens tooltip touch touchpad transport updates version webhook webhooks website workflow workflows
	zoom mbit indigo cyan wazuh cluster indexer neopbx github`.split(/\s+/)
);
const languages = fs.readdirSync(langDir).filter((f) => f.endsWith('.json'));

describe('translation keys', () => {
	test('the scan finds the console keys', () => {
		expect(used.size).toBeGreaterThan(5000);
		expect(used.get('common.cancel')).toBeDefined();
	});

	test('the shared errors used by server routes have translations', () => {
		const routes = path.resolve(src, '../../neodesk-server/console/routes');
		const missing = new Set<string>();
		for (const file of fs.readdirSync(routes, { recursive: true, encoding: 'utf8' })) {
			if (!file.endsWith('.go') || file.endsWith('_test.go')) continue;
			const code = fs.readFileSync(path.join(routes, file), 'utf8').replace(/^\s*\/\/.*$/gm, '');
			for (const [, key] of code.matchAll(/"((?:api_)?errors\.[a-z0-9_]+)"(?!\s*\+)/g)) {
				if (key && !englishKeys.has(key)) missing.add(key);
			}
		}
		expect([...missing]).toEqual([]);
	});

	test('German translates every text the console uses, except words German shares', () => {
		const en = JSON.parse(fs.readFileSync(path.join(langDir, 'en.json'), 'utf8')) as Tree;
		const de = JSON.parse(fs.readFileSync(path.join(langDir, 'de.json'), 'utf8')) as Tree;
		const text = (tree: Tree, key: string): string | undefined => {
			let node: string | Tree | undefined = tree;
			for (const part of key.split('.')) node = typeof node === 'object' ? node[part] : undefined;
			return typeof node === 'string' ? node : undefined;
		};
		const english = [...used.keys()].filter((key) => {
			const value = text(en, key);
			if (value === undefined || text(de, key) !== value) return false;
			if (NAMES.test(value)) return false;
			const words = value.replace(/\{\w+\}/g, '').match(/\p{L}{3,}/gu) ?? [];
			return words.some((w) => w !== w.toUpperCase() && !SAME_IN_GERMAN.has(w.toLowerCase()));
		});
		expect(english.map((key) => `${key}: ${text(en, key)}`)).toEqual([]);
	});

	test.each(languages)('%s has no strings of the removed generator download mode', (file) => {
		const keys = keysOf(JSON.parse(fs.readFileSync(path.join(langDir, file), 'utf8')) as Tree);
		expect([...keys].filter((key) => /\.module_/.test(key) && !used.has(key))).toEqual([]);
	});

	test.each(languages)(
		'%s adds plural forms only to count texts, and only forms the language has',
		(file) => {
			const forms: string[] = new Intl.PluralRules(file.replace(/\.json$/, '')).resolvedOptions()
				.pluralCategories;
			const keys = keysOf(JSON.parse(fs.readFileSync(path.join(langDir, file), 'utf8')) as Tree);
			const wrong = [...keys].filter((key) => {
				if (!key.includes('#')) return false;
				const [base = '', form = ''] = key.split('#');
				return !keys.has(base) || !counted.has(base) || form === 'other' || !forms.includes(form);
			});
			expect(wrong).toEqual([]);
		}
	);

	test.each(languages)('%s has every key the console uses', (file) => {
		const keys = keysOf(JSON.parse(fs.readFileSync(path.join(langDir, file), 'utf8')) as Tree);
		const missing = [...used].filter(([key]) => !keys.has(key)).map(([key, where]) => `${key} (${where})`);
		expect(missing).toEqual([]);
	});
});
