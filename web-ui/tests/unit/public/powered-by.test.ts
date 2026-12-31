/**
 * The "Powered by NeoDesk" badge of the pages outside the console.
 *
 * A server in custom branding mode shows it at the bottom of every page a
 * customer sees. The server decides (`powered_by` of /console-boot.js); the
 * two group layouts and the app's error page draw it, so a page added
 * later carries it without anyone remembering. The last tests here walk
 * the route files and fail for a page that would not.
 */
import fs from 'node:fs';
import path from 'node:path';
import { cleanup, render, screen } from '@testing-library/svelte';
import { createRawSnippet, flushSync } from 'svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

const route = vi.hoisted(() => ({ id: '/(public)/login' as string | null }));
const themeState = vi.hoisted(() => ({ shown: 'light' as 'light' | 'dark' }));

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
vi.mock('$app/state', () => ({
	page: {
		get route() {
			return { id: route.id };
		},
		url: new URL('http://localhost/login'),
		status: 404,
		error: null
	}
}));
vi.mock('#lib/state/theme.svelte.ts', () => ({ theme: themeState, initTheme: () => {} }));
vi.mock('#lib/public/boot.svelte.ts', () => ({
	publicPage: { ready: true, failed: false },
	startPublic: async () => {}
}));
vi.mock('#lib/remote/boot.ts', () => ({ startRemotePage: async () => {} }));
vi.mock('#lib/remote/secure-store.ts', () => ({ watchSignOut: () => () => {} }));
// The error page itself is not what these tests look at
vi.mock('#lib/public/ErrorPage.svelte', () => ({ default: () => {} }));

const { NO_BADGE_ROUTES, POWERED_BY_URL, poweredByShown, routeCarriesBadge } =
	await import('../../../src/lib/public/powered-by.ts');
const PoweredBy = (await import('../../../src/lib/public/PoweredBy.svelte')).default;
const { setStrings } = await import('#lib/i18n/i18n.svelte.ts');

type BootWindow = { __ND_BOOT__?: Record<string, unknown> };
const boot = (value: Record<string, unknown> | undefined) =>
	((window as unknown as BootWindow).__ND_BOOT__ = value);
const badge = () => document.querySelector<HTMLElement>('footer.powered-by-badge');
const page = createRawSnippet(() => ({ render: () => '<main data-page>the page</main>' }));

beforeEach(() => {
	route.id = '/(public)/login';
	themeState.shown = 'light';
	boot({ powered_by: true });
});
afterEach(() => {
	cleanup();
	boot(undefined);
	setStrings('en', 'ltr', {});
});

describe('the badge', () => {
	test('is the light file on a light page: a link to neode.sk around the image, 48 px high', () => {
		render(PoweredBy);
		const link = screen.getByRole('link', { name: 'Powered by NeoDesk' });
		expect(link).toHaveAttribute('href', 'https://neode.sk');
		expect(POWERED_BY_URL).toBe('https://neode.sk');
		expect(link).toHaveAttribute('target', '_blank');
		expect(link).toHaveAttribute('rel', 'noopener noreferrer');
		const img = link.querySelector('img')!;
		expect(img).toHaveAttribute('src', '/img/powered-by-on-light.svg');
		expect(img).toHaveAttribute('height', '48');
		expect(img).toHaveAttribute('width', '188');
		// Pages that fill the window make room for it
		expect(document.documentElement).toHaveAttribute('data-powered-by');
	});

	test('is the dark file on a dark page', () => {
		themeState.shown = 'dark';
		render(PoweredBy);
		expect(badge()!.querySelector('img')).toHaveAttribute('src', '/img/powered-by-on-dark.svg');
	});

	test('has its alternative text in the page language; the image stays as it is', () => {
		setStrings('de', 'ltr', { branding: { powered_by_neodesk: 'Betrieben mit NeoDesk' } });
		render(PoweredBy);
		const img = screen.getByRole('img', { name: 'Betrieben mit NeoDesk' });
		expect(img).toHaveAttribute('src', '/img/powered-by-on-light.svg');
	});

	test('is the artwork the mails and the server pages use, with both texts as outlines', () => {
		for (const mode of ['light', 'dark']) {
			const web = fs.readFileSync(path.resolve(`static/img/powered-by-on-${mode}.svg`));
			const server = fs.readFileSync(
				path.resolve(`../neodesk-server/console/poweredby/art/powered-by-on-${mode}.svg`)
			);
			expect(web.equals(server), `static/img/powered-by-on-${mode}.svg differs from the server's file`).toBe(
				true
			);
			const text = web.toString('utf8');
			expect(text).toContain('viewBox="0 4.2 136.4 34.8"');
			expect(text).not.toMatch(/<text|font-family/);
		}
	});

	test.each([
		['the server says no', { powered_by: false }],
		['the server says nothing (an older server)', {}],
		['there is no boot data', undefined],
		['the value is not the boolean true', { powered_by: 'true' }]
	])('is not drawn when %s: the browser never decides', (_, value) => {
		boot(value as Record<string, unknown> | undefined);
		expect(poweredByShown()).toBe(false);
		render(PoweredBy);
		expect(badge()).toBeNull();
		expect(document.documentElement).not.toHaveAttribute('data-powered-by');
	});

	test('is not drawn in the viewer of a running session', () => {
		route.id = '/(remote)/remote/[deviceId]';
		render(PoweredBy);
		expect(badge()).toBeNull();
		expect(routeCarriesBadge('/(remote)/remote/[deviceId]')).toBe(false);
		expect(routeCarriesBadge('/(remote)/remote/login')).toBe(true);
	});
});

describe('the layouts draw it', () => {
	test.each([
		['(public)', '/(public)/d/[publicId]'],
		['(remote)', '/(remote)/remote/guest']
	])('routes/%s/+layout.svelte: after the page', async (group, id) => {
		route.id = id;
		const Layout = (await import(`../../../src/routes/${group}/+layout.svelte`)).default;
		render(Layout, { props: { children: page } });
		await vi.waitFor(() => expect(document.querySelector('[data-page]')).not.toBeNull());
		flushSync();
		const main = document.querySelector('[data-page]')!;
		expect(badge(), `${group} layout draws no badge`).not.toBeNull();
		expect(main.compareDocumentPosition(badge()!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

		cleanup();
		boot({ powered_by: false });
		render(Layout, { props: { children: page } });
		await vi.waitFor(() => expect(document.querySelector('[data-page]')).not.toBeNull());
		expect(badge()).toBeNull();
	});

	test('routes/+error.svelte, which no group layout covers', async () => {
		route.id = null;
		const ErrorRoute = (await import('../../../src/routes/+error.svelte')).default;
		render(ErrorRoute);
		expect(badge()).not.toBeNull();
	});
});

/** Everything below a folder, as paths relative to it with forward slashes */
function walk(dir: string): string[] {
	return fs
		.readdirSync(dir, { recursive: true, encoding: 'utf8' })
		.map((file) => file.split(path.sep).join('/'));
}

describe('every page outside the console carries it', () => {
	const routes = path.resolve('src/routes');
	const GROUPS = ['(public)', '(remote)'];
	const files = GROUPS.flatMap((group) => walk(path.join(routes, group)).map((file) => `${group}/${file}`));
	const pages = files.filter((file) => /(^|\/)\+page(@[^/]*)?\.svelte$/.test(file));
	const idOf = (file: string) => '/' + file.replace(/\/\+page(@[^/]*)?\.svelte$/, '');

	test('the walk finds the pages', () => {
		// The pages a customer sees today; a missing one means the walk broke
		for (const id of [
			'/(public)/login',
			'/(public)/set-password',
			'/(public)/invite',
			'/(public)/confirm-email',
			'/(public)/join/[code]',
			'/(public)/s/[code]',
			'/(public)/portal',
			'/(public)/d/[publicId]',
			'/(public)/error/[code]',
			'/(remote)/remote',
			'/(remote)/remote/login',
			'/(remote)/remote/guest'
		])
			expect(pages.map(idOf), `no page file for ${id}`).toContain(id);
	});

	test('each group has one layout, at its top, which draws the badge after the page', () => {
		for (const group of GROUPS) {
			const layouts = files.filter(
				(file) => file.startsWith(group + '/') && /\+layout(@[^/]*)?\.svelte$/.test(file)
			);
			// A layout further down, or one that resets to another (+layout@x.svelte),
			// could show a page without the group's layout around it
			expect(
				layouts,
				`${group} must keep its one +layout.svelte: a nested layout needs a look at the badge`
			).toEqual([`${group}/+layout.svelte`]);
			const source = fs.readFileSync(path.join(routes, group, '+layout.svelte'), 'utf8');
			expect(source, `${group}/+layout.svelte must draw <PoweredBy /> right after the page`).toMatch(
				/\{@render children\(\)\}\s*<PoweredBy \/>/
			);
		}
	});

	test('no page leaves its group layout', () => {
		// +page@.svelte or +page@x.svelte is drawn without the layouts in between
		const breakouts = pages.filter((file) => /\+page@/.test(file));
		expect(breakouts, 'a page that resets its layout loses the badge').toEqual([]);
	});

	test('the only page without the badge is the viewer, and it says why', () => {
		const without = pages.map(idOf).filter((id) => !routeCarriesBadge(id));
		expect(without).toEqual(['/(remote)/remote/[deviceId]']);
		expect(Object.keys(NO_BADGE_ROUTES)).toEqual(['/(remote)/remote/[deviceId]']);
		for (const [id, reason] of Object.entries(NO_BADGE_ROUTES)) {
			expect(pages.map(idOf), `${id} is exempt but is no page`).toContain(id);
			expect(reason.length, `${id} needs a reason`).toBeGreaterThan(20);
		}
	});

	test('nothing else at the top of src/routes: a new group or page there must decide about the badge', () => {
		// (console) and (studio) need a sign-in and show the sidebar's line instead
		expect(fs.readdirSync(routes).sort()).toEqual(
			[
				'(console)',
				'(public)',
				'(remote)',
				'(studio)',
				'+error.svelte',
				'+layout.svelte',
				'+layout.ts'
			].sort()
		);
		expect(fs.readFileSync(path.join(routes, '+error.svelte'), 'utf8')).toMatch(/<PoweredBy \/>/);
	});

	test('pages that fill the window leave room for it', () => {
		// min-height: 100dvh under a 96 px badge would push it below the fold
		const sources = [
			...walk(path.resolve('src/lib/public')).map((file) => `src/lib/public/${file}`),
			...pages.filter((file) => routeCarriesBadge(idOf(file))).map((file) => `src/routes/${file}`),
			'src/lib/remote/RemoteBrand.svelte'
		].filter((file) => file.endsWith('.svelte'));
		for (const file of sources) {
			const source = fs.readFileSync(path.resolve(file), 'utf8');
			expect(source, `${file} fills the window without leaving room for the badge`).not.toMatch(
				/min-height:\s*100d?vh\s*;/
			);
		}
	});
});
