/**
 * NeoDesk's side of the shared UI kit (web-ui/kit): setupNeoDeskKit hands
 * the kit the signed-in person, the server's navigation found by page key,
 * NeoDesk's links, the counts, its picture addresses and what saving
 * means here.
 */
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, describe, expect, test, vi } from 'vitest';
import adminNav from '../../fixtures/nav-admin.json';
import type { NavArea } from '../../../src/lib/api/console.ts';
import { ApiError } from '#lib/api/client.ts';
import { host } from '#kit/kit/host.ts';
import { session, type User } from '#lib/state/session.svelte.ts';
import { PREF } from '#lib/util/storage.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));

afterEach(() => {
	session.user = null;
	session.nav = [];
});

describe('what the kit reads', () => {
	test('saving the accessibility settings sends them under the API\'s names', async () => {
		const fetchMock = vi.fn(() => Promise.resolve(new Response('{"success":true}', { status: 200 })));
		vi.stubGlobal('fetch', fetchMock);
		await host().saveA11y({
			reduceMotion: 'on',
			moreContrast: 'system',
			underlineLinks: false,
			readableFont: true,
			noSingleKeyShortcuts: false,
			pauseLiveUpdates: false
		});
		const init = (fetchMock.mock.calls[0] as unknown[])[1] as RequestInit;
		expect(JSON.parse(String(init.body))).toEqual({
			reduce_motion: 'on',
			more_contrast: 'system',
			underline_links: false,
			readable_font: true,
			no_single_key_shortcuts: false,
			pause_live_updates: false
		});
		vi.unstubAllGlobals();
	});

	test("the browser keys are NeoDesk's, the ones /console-boot.js reads", () => {
		const boot = readFileSync(resolve(__dirname, '../../../../neodesk-server/console/routes/console/boot.go'), 'utf8');
		expect(PREF.a11y).toBe('neodesk_accessibility');
		expect(boot).toContain(`'${PREF.a11y}'`);
		expect(PREF.lang).toBe('neodesk_lang');
		expect(PREF.presence).toBe('neodesk_my_presence');
	});

	test('the signed-in person: display name, and the role in words', () => {
		session.user = { id: 7, username: 'olga', role: 'operator', display_name: 'Olga Berg', avatar_version: 3 } as User;
		expect(host().user()).toMatchObject({
			id: '7',
			username: 'olga',
			displayName: 'Olga Berg',
			avatarVersion: '3'
		});
		session.user = { id: 8, username: 'x', role: 'help_desk', role_label: 'Help desk team' } as User;
		expect(host().user()?.roleLabel).toBe('Help desk team');
	});

	test("the navigation is the server's, and an address finds its place by page key", () => {
		session.nav = adminNav as NavArea[];
		const nav = host().nav();
		expect(nav.map((a) => a.id)).toEqual(['support', 'manage', 'settings']);
		const m = host().matchNav!(nav, '/settings', new URLSearchParams('tab=ldap'));
		expect([m.area?.id, m.entry?.id, m.tab?.id]).toEqual(['settings', 'signin', 'settings:ldap']);
	});

	test('a text logo names the install over the entry list', () => {
		expect(host().serverName()).toBe('');
		session.raw = { branding: { logo_type: 'text', logo_text: 'Example', logo_text_accent: 'Core Server' } } as typeof session.raw;
		expect(host().serverName()).toBe('Example Core Server');
		session.raw = null;
	});

	test("an API error's message and field reach the form", () => {
		expect(host().readError(new ApiError('Use a port from 1 to 65535.', 400, { data: { field: 'port' } }))).toEqual({
			message: 'Use a port from 1 to 65535.',
			field: 'port'
		});
		expect(host().readError(new TypeError('x'))).toBeNull();
	});

	test("an erased account's name shows in the reader's words", () => {
		expect(host().personName?.('Erased account')).toBe('users.erased_account');
		expect(host().personName?.('Olga Berg')).toBe('Olga Berg');
	});

	test('a picture address names the account and the version', () => {
		expect(host().avatarUrl('7', 'v 2')).toBe('/api/users/7/avatar?v=v%202');
	});

	test('a key on the remote screen is the remote side\'s', () => {
		const canvas = document.createElement('canvas');
		canvas.className = 'session-canvas';
		document.body.append(canvas);
		const e = new KeyboardEvent('keydown', { key: 'k', ctrlKey: true });
		Object.defineProperty(e, 'target', { value: canvas, configurable: true });
		expect(host().ownsKey?.(e)).toBe(true);
		Object.defineProperty(e, 'target', { value: document.body, configurable: true });
		expect(host().ownsKey?.(e)).toBe(false);
		canvas.remove();
	});
});
