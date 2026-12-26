/** The sign-in page's data, and a server that answers it from a queue, for the tests of the sign-in page */
import { cleanup } from '@testing-library/svelte';
import { afterEach, beforeEach, vi } from 'vitest';
import type { LoginPage } from '../../../src/lib/api/signin.ts';

type Branding = LoginPage['branding'];

export const loginBranding = (over: Partial<Branding> = {}): Branding => ({
	logo_type: 'default',
	logo_svg: '',
	logo_url: '',
	logo_text: '',
	logo_text_accent: '',
	logo_icon: '',
	login_title: '',
	login_subtitle: '',
	login_promo_mode: 'classic',
	login_slides: [],
	footer_text: '',
	show_powered_by: true,
	...over
});

export const loginPage = (over: Partial<LoginPage> = {}, branding: Partial<Branding> = {}): LoginPage => ({
	success: true,
	csrf_token: 'tok',
	app_name: 'NeoDesk',
	app_version: '3.5.0',
	desktop_mode: false,
	signed_in: false,
	branding: loginBranding(branding),
	languages: [
		{ code: 'en', name: 'English', native: 'English', flag: '', rtl: false },
		{ code: 'de', name: 'German', native: 'Deutsch', flag: '', rtl: false }
	],
	attestation: null,
	...over
});

type Reply = { status?: number; body: unknown };
let replies: Record<string, Reply[]>;
export let sent: { url: string; body: Record<string, unknown> | null }[];

/** Queues answers of a path; a path without one answers 404 */
export function reply(path: string, ...r: Reply[]) {
	replies[path] = [...(replies[path] ?? []), ...r];
}

/** The bodies sent to a path, whatever its query */
export const posted = (path: string) => sent.filter((s) => s.url.split('?')[0] === path).map((s) => s.body);

/** Answers fetch from the queue in every test of the file */
export function serveLogin() {
	beforeEach(() => {
		replies = {};
		sent = [];
		vi.stubGlobal(
			'fetch',
			vi.fn(async (input: string, init?: RequestInit) => {
				const url = new URL(input, 'http://localhost');
				sent.push({
					url: url.pathname + url.search,
					body: init?.body ? JSON.parse(String(init.body)) : null
				});
				const next = replies[url.pathname]?.shift() ?? { status: 404, body: { success: false } };
				return Response.json(next.body, { status: next.status ?? 200 });
			})
		);
	});

	afterEach(() => {
		cleanup();
		vi.unstubAllGlobals();
		document.body.className = '';
	});
}
