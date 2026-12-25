/**
 * The NeoPBX link (docs/neopbx.md) with the real English strings: the
 * sheet's checks and body, the settings section's test, and the incoming
 * call notice with the caller's computers.
 */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import en from '../../../../neodesk-server/console/static/files/lang/en.json';
import type { NeoPBXIncomingCall, NeoPBXLink } from '../../../src/lib/api/neopbx.ts';
import { failureKey } from '../../../src/lib/api/neopbx.ts';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';
import NeoPBXSection from '../../../src/lib/integrations/neopbx/NeoPBXSection.svelte';
import NeoPBXSheet from '../../../src/lib/integrations/neopbx/NeoPBXSheet.svelte';
import { linkBody, linkProblems, serverOf } from '../../../src/lib/integrations/neopbx/link.ts';
import CallButton from '../../../src/lib/neopbx/CallButton.svelte';
import { callable } from '../../../src/lib/neopbx/call.ts';
import IncomingCalls from '../../../src/lib/neopbx/IncomingCalls.svelte';
import { callerName, visibleCalls } from '../../../src/lib/neopbx/incoming.ts';

type Strings = Parameters<typeof setStrings>[2];

beforeEach(() => {
	setStrings('en', 'ltr', en as unknown as Strings);
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

const json = (data: unknown, status = 200) =>
	new Response(JSON.stringify(status < 300 ? { success: true, data } : data), {
		status,
		headers: { 'Content-Type': 'application/json' }
	});

const stored: NeoPBXLink = {
	enabled: true,
	url: 'https://pbx.fernhill.example',
	token_set: true,
	extensions: {},
	match_email: false
};

describe('the sheet', () => {
	test('a stored token stays for the same server and is needed again for another', () => {
		expect(
			linkProblems(
				{ url: 'https://pbx.fernhill.example/', token: '', enabled: true, matchEmail: false, extensions: {} },
				stored
			)
		).toEqual({});
		expect(
			linkProblems(
				{ url: 'https://pbx2.fernhill.example', token: '', enabled: true, matchEmail: false, extensions: {} },
				stored
			)
		).toEqual({
			token: 'token'
		});
		expect(
			linkProblems(
				{ url: 'http://pbx.fernhill.example', token: '', enabled: true, matchEmail: false, extensions: {} },
				stored
			)
		).toEqual({ token: 'token' });
		expect(
			linkProblems(
				{
					url: 'https://pbx2.fernhill.example',
					token: '',
					enabled: false,
					matchEmail: false,
					extensions: {}
				},
				stored
			)
		).toEqual({});
	});

	test('an address must be http or https, and on needs one', () => {
		expect(
			linkProblems(
				{ url: 'ftp://pbx', token: 'x', enabled: false, matchEmail: false, extensions: {} },
				stored
			)
		).toEqual({
			url: 'address'
		});
		expect(
			linkProblems({ url: '', token: 'x', enabled: true, matchEmail: false, extensions: {} }, stored)
		).toEqual({
			url: 'address'
		});
		expect(serverOf('https://PBX.example:8443/x')).toBe('https://pbx.example:8443');
	});

	test('the body carries the token only when one was typed', () => {
		expect(
			linkBody(
				{
					url: ' https://pbx.fernhill.example ',
					token: '',
					enabled: true,
					matchEmail: false,
					extensions: {}
				},
				stored
			)
		).toEqual({
			url: 'https://pbx.fernhill.example',
			enabled: true,
			match_email: false
		});
		expect(
			linkBody(
				{
					url: 'https://pbx.fernhill.example',
					token: ' npt_x ',
					enabled: false,
					matchEmail: false,
					extensions: {}
				},
				stored
			).token
		).toBe('npt_x');
	});

	test('matching by e-mail address is off until the box is ticked, and a save sends it', async () => {
		const fetch = vi.fn(async (_input: string, init: RequestInit = {}) =>
			json({ ...stored, ...JSON.parse(String(init.body ?? '{}')) })
		);
		vi.stubGlobal('fetch', fetch);
		const onsaved = vi.fn();
		render(NeoPBXSheet, { link: stored, onclose: () => {}, onsaved });
		const box = screen.getByRole('checkbox', { name: 'Find extensions by e-mail address' });
		expect(box).not.toBeChecked();
		expect(screen.getByText(en.neopbx.match_email_hint)).toBeInTheDocument();
		await fireEvent.click(box);
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(onsaved).toHaveBeenCalled());
		const put = fetch.mock.calls.find(([, i]) => i?.method === 'PUT');
		expect(JSON.parse(String(put?.[1]?.body))).toMatchObject({ match_email: true });
	});

	test('sets, adds and takes away extensions by account, and refuses one that is no number', async () => {
		const accounts = [
			{ id: 1, username: 'clara', role: 'admin' },
			{ id: 2, username: 'ben', role: 'operator' }
		];
		const fetch = vi.fn(async (input: string, init: RequestInit = {}) =>
			String(input).endsWith('/api/users')
				? json({ users: accounts })
				: json({ ...stored, ...JSON.parse(String(init.body ?? '{}')) })
		);
		vi.stubGlobal('fetch', fetch);
		const onsaved = vi.fn();
		// Account 9 was deleted
		const link = { ...stored, extensions: { '1': '200', '9': '209' } };
		render(NeoPBXSheet, { link, onclose: () => {}, onsaved });
		const clara = await screen.findByRole('textbox', { name: 'Extension of clara' });
		expect(clara).toHaveValue('200');
		await fireEvent.input(screen.getByRole('textbox', { name: 'Extension of Account 9' }), {
			target: { value: '' }
		});
		await fireEvent.change(screen.getByRole('combobox', { name: 'Add an account' }), {
			target: { value: '2' }
		});
		const ben = await screen.findByRole('textbox', { name: 'Extension of ben' });
		await fireEvent.input(ben, { target: { value: '20a' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect(await screen.findByText('An extension is 1 to 15 digits.')).toBeInTheDocument();
		expect(ben).toHaveAttribute('aria-invalid', 'true');
		expect(clara).not.toHaveAttribute('aria-invalid');
		expect(fetch.mock.calls.some(([, i]) => i?.method === 'PUT')).toBe(false);
		await fireEvent.input(ben, { target: { value: '201' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(onsaved).toHaveBeenCalled());
		const put = fetch.mock.calls.find(([, i]) => i?.method === 'PUT');
		expect(JSON.parse(String(put?.[1]?.body)).extensions).toEqual({ '1': '200', '2': '201' });
	});

	test('a save that changes no extension leaves the stored ones alone', () => {
		const before = { ...stored, extensions: { '1': '200' } };
		const values = { url: stored.url, token: '', enabled: false, matchEmail: false };
		expect(linkBody({ ...values, extensions: { '1': '200' } }, before)).not.toHaveProperty('extensions');
		expect(linkBody({ ...values, extensions: { '1': '' } }, before).extensions).toEqual({});
	});

	test('every failure code has its words, an unknown one the unreachable ones', () => {
		expect(failureKey('sign_in')).toBe('neopbx.failure.sign_in');
		expect(failureKey('nonsense')).toBe('neopbx.failure.unreachable');
	});
});

describe('the settings section', () => {
	test('shows the link without the token and says what the test found', async () => {
		const fetch = vi.fn(async (input: string, init: RequestInit = {}) => {
			if (init.method === 'POST') return json({ ok: false, error: 'sign_in', duration_ms: 12 });
			return json(stored);
		});
		vi.stubGlobal('fetch', fetch);
		render(NeoPBXSection);
		expect(await screen.findByText('https://pbx.fernhill.example')).toBeInTheDocument();
		expect(screen.getByText('Stored')).toBeInTheDocument();
		await fireEvent.click(screen.getByRole('button', { name: 'Test' }));
		expect(await screen.findByText('NeoPBX did not accept the API token.')).toBeInTheDocument();
		expect(
			fetch.mock.calls.some(
				([u, i]) => String(u).endsWith('/api/integrations/neopbx/test') && i?.method === 'POST'
			)
		).toBe(true);
	});
});

describe('the call button', () => {
	const link = (me: object) =>
		vi.fn(async (input: string, _init: RequestInit = {}) =>
			String(input).endsWith('/me')
				? json(me)
				: json({ call_id: 'c-1', extension: '200', number: '+493023125700' })
		);

	test('calls the number when the link is on for the person', async () => {
		const fetch = link({ enabled: true, extension: '200', error: '' });
		vi.stubGlobal('fetch', fetch);
		render(CallButton, { number: '+49 30 23125700' });
		await fireEvent.click(await screen.findByRole('button', { name: 'Call +49 30 23125700' }));
		await waitFor(() => {
			const post = fetch.mock.calls.find(([u]) => String(u).endsWith('/call'));
			expect(JSON.parse(String(post?.[1]?.body))).toEqual({ number: '+49 30 23125700' });
		});
	});

	test('is not there while the person has no extension or the link is off', async () => {
		for (const me of [
			{ enabled: true, extension: '', error: 'no_extension' },
			{ enabled: false, extension: '', error: '' }
		]) {
			const fetch = link(me);
			vi.stubGlobal('fetch', fetch);
			render(CallButton, { number: '+49 30 23125700' });
			await waitFor(() => expect(fetch).toHaveBeenCalled());
			await new Promise((r) => setTimeout(r, 20));
			expect(screen.queryByRole('button')).toBeNull();
			cleanup();
		}
	});

	test('numbers NeoPBX cannot call have none', () => {
		expect(['+49 30 23125700', '(030) 231-25/700', '201'].every(callable)).toBe(true);
		expect(['', '1', 'ask reception', '030 23125700 ext. 5', '1'.repeat(33)].some(callable)).toBe(false);
	});
});

const ringing: NeoPBXIncomingCall = {
	call_id: 'c-9',
	number: '+493023125700',
	name: '',
	started_at: '2026-12-06T10:00:00.000Z',
	people: [
		{
			id: '101',
			kind: 'person',
			name: 'Nora Vogel',
			company: '',
			email: 'nora.vogel@vogel-bau.example',
			phone: '+49 30 23125700',
			open_url: 'https://desk.fernhill.example/users/101',
			devices: [
				{
					id: '481516234',
					name: 'VOGEL-LAPTOP',
					online: true,
					connect_url: 'https://desk.fernhill.example/remote/481516234'
				}
			]
		}
	]
};

describe('the incoming call notice', () => {
	test('names the caller by the first person, else NeoPBX, else the number', () => {
		expect(callerName(ringing)).toBe('Nora Vogel');
		expect(callerName({ ...ringing, people: [], name: 'Hartmann' })).toBe('Hartmann');
		expect(callerName({ ...ringing, people: [] })).toBe('+493023125700');
		expect(visibleCalls([ringing, { ...ringing, call_id: 'c-10' }], ['c-9']).map((c) => c.call_id)).toEqual([
			'c-10'
		]);
	});

	test('shows a call at the extension with Connect for each computer, and hides it on request', async () => {
		vi.stubGlobal(
			'fetch',
			vi.fn(async (input: string) =>
				String(input).endsWith('/me')
					? json({ enabled: true, extension: '200', error: '' })
					: json({ items: [ringing], total: 1 })
			)
		);
		render(IncomingCalls, { every: 60_000 });
		const connect = await screen.findByRole('link', { name: 'Connect to VOGEL-LAPTOP' });
		expect(connect).toHaveAttribute('href', 'https://desk.fernhill.example/remote/481516234');
		expect(screen.getByText('Call from Nora Vogel')).toBeInTheDocument();
		await fireEvent.click(screen.getByRole('button', { name: 'Hide this call' }));
		await waitFor(() => expect(screen.queryByText('Call from Nora Vogel')).toBeNull());
	});

	test('asks for nothing more while the link is off for the person', async () => {
		const fetch = vi.fn(async () => json({ enabled: false, extension: '', error: '' }));
		vi.stubGlobal('fetch', fetch);
		render(IncomingCalls, { every: 10 });
		await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
		await new Promise((r) => setTimeout(r, 50));
		expect(fetch).toHaveBeenCalledTimes(1);
		expect(screen.queryByRole('region')).toBeNull();
	});
});
