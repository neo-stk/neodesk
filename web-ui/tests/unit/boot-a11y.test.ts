import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { applyToRoot, load } from '#lib/shell/a11y.svelte.ts';
import { PREF, writePref } from '#lib/util/storage.ts';

// The kit's key after NeoDesk's prefix (kit-host.ts, set up before each file), the one the boot script reads
const storageKey = () => PREF.a11y;

// /console-boot.js applies the accessibility settings before the first
// paint (neodesk-server/console/routes/console/boot.go). Run the script
// from its Go source and check that it puts on <html> what the app does.
const source = readFileSync(
	resolve(__dirname, '../../../neodesk-server/console/routes/console/boot.go'),
	'utf8'
);

function goString(name: string): string {
	const start = source.indexOf(`const ${name} = \``);
	if (start < 0) throw new Error(`no ${name} in boot.go`);
	const from = start + `const ${name} = \``.length;
	let text = '';
	let i = from;
	// A Go raw string, possibly joined with other constants: ` + name + other + `
	for (;;) {
		const end = source.indexOf('`', i);
		text += source.slice(i, end);
		const rest = source.slice(end + 1);
		const joined = /^((?: \+ \w+)+) \+ `/.exec(rest);
		if (!joined) break;
		for (const name of joined[1]!
			.split('+')
			.map((n) => n.trim())
			.filter(Boolean))
			text += goString(name);
		i = end + 1 + joined[0].length;
	}
	return text;
}

const boot = {
	lang: 'en',
	dir: 'ltr',
	theme_mode: 'light',
	palettes: { light: null, dark: null },
	strings_url: '/api/console/strings/en',
	public_paths: ['/login']
};
const script = goString('bootScriptHead') + JSON.stringify(boot) + ');';

const root = document.documentElement;
const ATTRS = ['a11yReduceMotion', 'a11yMoreContrast', 'a11yUnderlineLinks', 'a11yReadableFont'] as const;

function stubSystem(answers: Record<string, boolean>) {
	vi.stubGlobal('matchMedia', (query: string) => ({
		matches: answers[query] ?? false,
		media: query,
		addEventListener: () => {},
		removeEventListener: () => {}
	}));
}

function runBoot(): Record<string, string | undefined> {
	for (const a of ATTRS) root.removeAttribute(`data-${a.replace(/[A-Z]/g, (m) => '-' + m.toLowerCase())}`);
	new Function(script)();
	return Object.fromEntries(ATTRS.map((a) => [a, root.dataset[a]]));
}

function runApp(): Record<string, string | undefined> {
	for (const a of ATTRS) root.removeAttribute(`data-${a.replace(/[A-Z]/g, (m) => '-' + m.toLowerCase())}`);
	applyToRoot(load());
	return Object.fromEntries(ATTRS.map((a) => [a, root.dataset[a]]));
}

beforeEach(() => {
	vi.stubGlobal(
		'fetch',
		vi.fn(() => new Promise(() => {}))
	);
	localStorage.clear();
	writePref(storageKey(), null);
});
afterEach(() => vi.unstubAllGlobals());

const cases: { name: string; v2?: unknown; system?: Record<string, boolean> }[] = [
	{ name: 'nothing stored', system: {} },
	{
		name: 'nothing stored, the system asks for less motion and more contrast',
		system: { '(prefers-reduced-motion: reduce)': true, '(prefers-contrast: more)': true }
	},
	{
		name: 'on overrides the system',
		v2: { reduceMotion: 'on', moreContrast: 'on', underlineLinks: true },
		system: {}
	},
	{
		name: 'off overrides the system',
		v2: { reduceMotion: 'off', moreContrast: 'off', readableFont: true },
		system: { '(prefers-reduced-motion: reduce)': true, '(prefers-contrast: more)': true }
	},
	{
		name: 'unknown values follow the system',
		v2: { reduceMotion: 'maybe', readableFont: 'yes' },
		system: { '(prefers-reduced-motion: reduce)': true }
	}
];

for (const c of cases) {
	test(`the boot script and the app agree: ${c.name}`, () => {
		stubSystem(c.system ?? {});
		const store = () => {
			localStorage.clear();
			writePref(storageKey(), null);
			if (c.v2) localStorage.setItem(storageKey(), JSON.stringify(c.v2));
		};
		store();
		const fromBoot = runBoot();
		store();
		const fromApp = runApp();
		expect(fromBoot).toEqual(fromApp);
		for (const a of ATTRS) expect(fromBoot[a]).toMatch(/^(true|false)$/);
	});
}

test('blocked storage: the defaults, no error', () => {
	stubSystem({ '(prefers-contrast: more)': true });
	const spy = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
		throw new Error('blocked');
	});
	expect(runBoot()).toEqual({
		a11yReduceMotion: 'false',
		a11yMoreContrast: 'true',
		a11yUnderlineLinks: 'false',
		a11yReadableFont: 'false'
	});
	spy.mockRestore();
});
