/**
 * The shared UI kit is the git submodule web-ui/kit (neo-stk/ui). The
 * console's import paths stay as they were: the `imports` map of
 * package.json sends #lib/ui/*, #lib/styles/* and each kit file of the
 * mixed folders into kit/src/lib (the kit's scripts/imports.mjs writes it).
 * This checks that the map and the kit agree, that the kit's packages are
 * the console's, that there is one copy of each kit module at run time,
 * that NeoDesk's brand sets what the kit leaves to it, and that every
 * string the kit names is in each of NeoDesk's 26 language files.
 */
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { render, screen } from '@testing-library/svelte';
import { describe, expect, test } from 'vitest';
// @ts-expect-error a plain ES module of the kit, run with node too
import { diffImports } from '../../../kit/scripts/imports.mjs';

const UI = path.resolve(__dirname, '../../..');
const KIT = path.join(UI, 'kit');
const LANG = path.resolve(UI, '../neodesk-server/console/static/files/lang');
const pkg = JSON.parse(fs.readFileSync(path.join(UI, 'package.json'), 'utf8')) as {
	imports: Record<string, string>;
	dependencies: Record<string, string>;
	devDependencies: Record<string, string>;
};
const kitPkg = JSON.parse(fs.readFileSync(path.join(KIT, 'package.json'), 'utf8')) as {
	peerDependencies: Record<string, string>;
};

function files(dir: string): string[] {
	return fs.readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
		const full = path.join(dir, e.name);
		return e.isDirectory() ? files(full) : [full];
	});
}

const kitLib = path.join(KIT, 'src', 'lib');
const kitFiles = files(kitLib).map((f) => path.relative(kitLib, f).split(path.sep).join('/'));

describe('the imports map', () => {
	test('has every line the kit needs and none it does not (node kit/scripts/imports.mjs --write)', () => {
		expect(diffImports(pkg.imports)).toEqual({ missing: [], stale: [] });
	});

	test('no copy of a kit file is left in src/lib, and no ui or styles folder', () => {
		const shadows = kitFiles.filter((f) => fs.existsSync(path.join(UI, 'src', 'lib', f)));
		expect(shadows).toEqual([]);
		for (const dir of ['ui', 'styles'])
			expect(fs.existsSync(path.join(UI, 'src', 'lib', dir)), `src/lib/${dir}`).toBe(false);
	});
});

describe("the kit's packages", () => {
	test('every package the kit needs is in package.json, at the same version', () => {
		const ours = { ...pkg.dependencies, ...pkg.devDependencies };
		const wrong = Object.entries(kitPkg.peerDependencies)
			.filter(([name, version]) => ours[name] !== version)
			.map(([name, version]) => `${name}: the kit needs ${version}, package.json has ${ours[name] ?? 'none'}`);
		expect(wrong).toEqual([]);
	});

	test("the kit's imports of Svelte resolve to the console's Svelte", () => {
		const fromKit = createRequire(path.join(kitLib, 'ui', 'Button.svelte')).resolve('svelte/package.json');
		const fromConsole = createRequire(path.join(UI, 'src', 'routes', '+layout.svelte')).resolve(
			'svelte/package.json'
		);
		expect(fromKit).toBe(fromConsole);
		// svelte-check writes generated files there ($app, .vite-temp), which are no packages
		const own = path.join(KIT, 'node_modules');
		const packages = fs.existsSync(own) ? fs.readdirSync(own).filter((n) => n !== '$app' && !n.startsWith('.')) : [];
		expect(packages).toEqual([]);
	});
});

describe('one copy of each kit module', () => {
	test('the console, the #kit path and the kit itself load the same toast list and dialog stack', async () => {
		const viaLib = await import('#lib/ui/toasts.svelte.ts');
		const viaKit = await import('#kit/ui/toasts.svelte.ts');
		expect(viaLib.toasts).toBe(viaKit.toasts);
		expect((await import('#lib/ui/dialogs.svelte.ts')).dialogRequests).toBe(
			(await import('#kit/ui/dialogs.svelte.ts')).dialogRequests
		);
		expect((await import('#lib/ui/layers.ts')).openLayers).toBe((await import('#kit/ui/layers.ts')).openLayers);
		// ToastHost imports the list with the kit's own #lib path
		const ToastHost = (await import('#lib/ui/ToastHost.svelte')).default;
		render(ToastHost);
		viaLib.toast.error('Kit and console share one list');
		expect(await screen.findByText('Kit and console share one list')).toBeInTheDocument();
		viaLib.toasts.items = [];
	});

	test("the kit's setup is the one the console filled in", async () => {
		const { host } = await import('#kit/kit/host.ts');
		expect(host().storagePrefix).toBe('neodesk_');
	});
});

describe("NeoDesk's brand", () => {
	test('brand.css sets every value the kit leaves to the product', async () => {
		const { BRAND_TOKENS } = await import('#kit/kit/brand.ts');
		const css = fs.readFileSync(path.join(UI, 'src', 'lib', 'brand', 'brand.css'), 'utf8');
		const unset = BRAND_TOKENS.filter((name) => !new RegExp(`^\\s*${name}\\s*:`, 'm').test(css));
		expect(unset).toEqual([]);
	});
});

describe("the kit's strings", () => {
	test("every key the kit names is in each of NeoDesk's language files", () => {
		const keys = Object.keys(
			JSON.parse(fs.readFileSync(path.join(kitLib, 'kit', 'strings.json'), 'utf8')) as Record<string, string>
		);
		const langs = fs.readdirSync(LANG).filter((f) => f.endsWith('.json'));
		expect(langs).toHaveLength(26);
		const missing: string[] = [];
		for (const file of langs) {
			const tree = JSON.parse(fs.readFileSync(path.join(LANG, file), 'utf8')) as Record<string, unknown>;
			for (const key of keys) {
				const value = key
					.split('.')
					.reduce<unknown>((node, part) => (node && typeof node === 'object' ? (node as Record<string, unknown>)[part] : undefined), tree);
				if (typeof value !== 'string' || !value) missing.push(`${file}: ${key}`);
			}
		}
		expect(missing).toEqual([]);
	}, 60_000);
});
