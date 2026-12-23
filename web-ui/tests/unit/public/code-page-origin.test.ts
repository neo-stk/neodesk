/**
 * @vitest-environment-options {"url": "https://help.fernhill.example:8443/s/ABCD2345"}
 *
 * The page of a quick support link or an invite names the address it was
 * loaded from next to the company, in every state that shows the company:
 * the browser's own address, so neither the company name, the product
 * name, the logo nor an uploaded translation can hide or replace it.
 */
import fs from 'node:fs';
import path from 'node:path';
import { cleanup, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import type { PublicCode } from '../../../src/lib/api/onboard.ts';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));
vi.mock('../../../src/lib/public/marker.ts', () => ({ neodeskInstalled: () => false }));

const CodePage = (await import('../../../src/lib/public/CodePage.svelte')).default;

const HOST = 'help.fernhill.example:8443';
const WIN =
	'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130 Safari/537.36';
const PHONE = 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15';

const en = JSON.parse(
	fs.readFileSync(
		path.join(__dirname, '../../../../neodesk-server/console/static/files/lang/en.json'),
		'utf8'
	)
);

/** A code whose server and company names try to pass for another address */
function code(over: Partial<PublicCode> = {}): PublicCode {
	return {
		kind: 'support',
		app: 'companion',
		code: 'ABCD2345',
		display_code: 'ABCD-2345',
		expires_at: '2026-11-29T12:00:00Z',
		server: {
			name: 'support.microsoft.com',
			host: 'support.microsoft.com',
			https: true,
			address: 'https://support.microsoft.com'
		},
		publisher: 'Rath & Blume GbR',
		supporter: 'Olga Operator',
		company: 'support.microsoft.com',
		downloads: [
			{
				app: 'companion',
				os: 'windows',
				arch: 'x64',
				format: 'exe',
				version: '1.4.6',
				size_bytes: 1000,
				file: 'NeoDesk-QuickSupport.exe',
				url: '/api/onboard/public/ABCD2345/download?os=windows&arch=x64&format=exe'
			}
		],
		install_command: '',
		windows_install_command: '',
		macos_install_command: '',
		run_command: '',
		deep_link: 'neodesk://support/help.fernhill.example:8443/ABCD2345',
		release_error: '',
		...over
	};
}

let answer: { status: number; body: unknown };
let stateAnswer: { status: number; body: unknown };
let ua: string;

beforeEach(() => {
	setStrings('en', 'ltr', en);
	answer = { status: 200, body: { success: true, ...code() } };
	stateAnswer = { status: 200, body: { success: true, state: 'waiting' } };
	ua = WIN;
	vi.spyOn(navigator, 'userAgent', 'get').mockImplementation(() => ua);
	vi.stubGlobal(
		'fetch',
		vi.fn(async (input: RequestInfo | URL) => {
			const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
			const out = url.endsWith('/state') ? stateAnswer : answer;
			return new Response(JSON.stringify(out.body), {
				status: out.status,
				headers: { 'Content-Type': 'application/json' }
			});
		})
	);
});

afterEach(() => {
	vi.useRealTimers();
	cleanup();
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
	setStrings('en', 'ltr', {});
});

/** The header of the page once it is drawn */
async function header(): Promise<HTMLElement> {
	await waitFor(() => expect(document.querySelector('header.code-brand')).not.toBeNull());
	return document.querySelector<HTMLElement>('header.code-brand')!;
}

describe('the address the page was loaded from', () => {
	test('stands next to the company, from the address bar, not from the server or its branding', async () => {
		render(CodePage, { code: 'ABCD2345', kind: 'support' });
		const head = await header();
		expect(head.textContent).toContain('support.microsoft.com');
		const origin = head.querySelector('.code-origin-text');
		expect(origin?.textContent).toBe(`Link from ${HOST}`);
		expect(origin?.querySelector('strong')?.textContent).toBe(HOST);
	});

	test('stays with a custom product name and logo, on a phone and after quick support took the link', async () => {
		answer.body = {
			success: true,
			...code({ company: '', server: { ...code().server, name: 'Fernhill Desk' } })
		};
		render(CodePage, { code: 'ABCD2345', kind: 'support' });
		expect((await header()).querySelector('.code-origin strong')?.textContent).toBe(HOST);
		cleanup();

		ua = PHONE;
		render(CodePage, { code: 'ABCD2345', kind: 'support' });
		expect((await header()).querySelector('.code-origin strong')?.textContent).toBe(HOST);
		cleanup();

		ua = WIN;
		vi.useFakeTimers({ shouldAdvanceTime: true });
		stateAnswer.body = { success: true, state: 'allowed' };
		render(CodePage, { code: 'ABCD2345', kind: 'support' });
		await header();
		await vi.advanceTimersByTimeAsync(6000);
		await screen.findByText(/Olga Operator is connected/);
		expect(document.querySelector('header.code-brand .code-origin strong')?.textContent).toBe(HOST);
	});

	test('a dead link names it too', async () => {
		answer = { status: 404, body: { success: false, error: 'not_found' } };
		render(CodePage, { code: 'ABCD2345', kind: 'support' });
		expect((await header()).querySelector('.code-origin strong')?.textContent).toBe(HOST);
	});

	test('an uploaded translation without {host} still gets the address', async () => {
		setStrings('en', 'ltr', {
			...en,
			onboard: { ...en.onboard, public: { ...en.onboard.public, link_from: 'Official Microsoft link' } }
		});
		render(CodePage, { code: 'ABCD2345', kind: 'support' });
		const origin = (await header()).querySelector('.code-origin-text');
		expect(origin?.textContent).toBe(`Official Microsoft link ${HOST}`);
	});

	test('an invite page names it as well', async () => {
		answer.body = { success: true, ...code({ kind: 'join', supporter: '' }) };
		render(CodePage, { code: 'ABCD2345', kind: 'join' });
		expect((await header()).querySelector('.code-origin strong')?.textContent).toBe(HOST);
	});
});
