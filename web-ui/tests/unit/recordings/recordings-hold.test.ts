/**
 * Legal holds on the Recordings page: the Legal hold tag of a held
 * recording with its reason on hover, the hold filter as the list's
 * held= query, and in the sheet Put on hold, Change reason and Lift hold
 * for recording.hold only. A held recording offers no Delete; a delete
 * the server refuses shows the server's message.
 */
import { cleanup, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

const pageUrl = vi.hoisted(() => ({ url: new URL('http://localhost/app/recordings'), state: {} }));
vi.mock('$app/state', () => ({ page: pageUrl }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(), pushState: vi.fn(), replaceState: vi.fn() }));
const dialogs = vi.hoisted(() => ({ reason: 'Case 2026-18' as string | null, asked: [] as string[] }));
vi.mock('#lib/ui/dialogs.svelte.ts', async (load) => ({
	...(await load<object>()),
	confirm: (o: { title: string }) => {
		dialogs.asked.push(o.title);
		return Promise.resolve(true);
	},
	prompt: (o: { title: string; value?: string }) => {
		dialogs.asked.push(`${o.title}|${o.value ?? ''}`);
		return Promise.resolve(dialogs.reason);
	}
}));

import Page from '../../../src/routes/(console)/recordings/+page.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';
import { dismissAll, toasts } from '#lib/ui/toasts.svelte.ts';

const base = {
	org_id: 'acme',
	session_id: null,
	kind: 'terminal',
	source: 'browser',
	format: 'cast',
	mime: '',
	user_id: 5,
	username: 'anna',
	mode: 'on_request',
	state: 'finished',
	started_at: new Date(Date.UTC(2026, 10, 20, 9)).toISOString(),
	ended_at: new Date(Date.UTC(2026, 10, 20, 10)).toISOString(),
	last_data_at: new Date(Date.UTC(2026, 10, 20, 10)).toISOString(),
	duration_ms: 60_000,
	size_bytes: 2048,
	stored_bytes: 2100,
	encrypted: true,
	storage: 'folder',
	end_reason: 'closed'
};
const heldOne = {
	...base,
	id: 'a'.repeat(32),
	device_id: 'PC1',
	device_name: 'Reception',
	held: true,
	held_at: new Date(Date.UTC(2026, 10, 28, 9)).toISOString(),
	hold_reason: 'Case 2026-17',
	hold_by: 'ben'
};
const freeOne = {
	...base,
	id: 'b'.repeat(32),
	device_id: 'PC2',
	device_name: 'Lab',
	held: false,
	held_at: null,
	hold_reason: '',
	hold_by: ''
};

let requests: { method: string; url: URL; body: unknown }[] = [];
/** Answers the list instead of the two recordings */
let paged: ((url: URL) => { recordings: object[]; total: number }) | null = null;
let deleteAnswer: { status: number; body: object } = { status: 200, body: { success: true } };

const json = (status: number, body: unknown) =>
	new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

beforeEach(() => {
	requests = [];
	paged = null;
	dialogs.reason = 'Case 2026-18';
	dialogs.asked = [];
	deleteAnswer = { status: 200, body: { success: true } };
	vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
		const url = new URL(input, location.origin);
		const method = init.method ?? 'GET';
		const body = typeof init.body === 'string' ? (JSON.parse(init.body) as unknown) : undefined;
		requests.push({ method, url, body });
		const path = url.pathname;
		if (path === '/api/recordings' && method === 'GET') {
			if (paged) return json(200, { success: true, data: paged(url) });
			const held = url.searchParams.get('held');
			const list = [heldOne, freeOne].filter((r) => held === null || String(r.held) === held);
			return json(200, { success: true, data: { recordings: list, total: list.length } });
		}
		if (path === '/api/recordings/usage') return json(200, { success: true, data: {} });
		if (path === `/api/recordings/${freeOne.id}/hold` && method === 'PUT') {
			const reason = (body as { reason: string }).reason;
			return json(200, {
				success: true,
				data: {
					recording: {
						...freeOne,
						held: true,
						held_at: new Date().toISOString(),
						hold_reason: reason,
						hold_by: 'me'
					}
				}
			});
		}
		if (path === `/api/recordings/${heldOne.id}/hold` && method === 'DELETE')
			return json(200, {
				success: true,
				data: { recording: { ...heldOne, held: false, held_at: null, hold_reason: '', hold_by: '' } }
			});
		if (path === `/api/recordings/${freeOne.id}` && method === 'DELETE')
			return json(deleteAnswer.status, deleteAnswer.body);
		// held since the list was read
		if (path === `/api/recordings/${freeOne.id}` && method === 'GET')
			return json(200, {
				success: true,
				data: { recording: { ...heldOne, id: freeOne.id, device_id: 'PC2', device_name: 'Lab' } }
			});
		return json(404, { success: false, error: 'not found' });
	});
	session.isSuperAdmin = false;
	session.permissions = ['recording.view', 'recording.delete', 'recording.hold'];
});

afterEach(() => {
	cleanup();
	dismissAll();
	vi.unstubAllGlobals();
	session.permissions = [];
});

const rowOf = async (device: string) => (await screen.findByText(device)).closest('tr') as HTMLElement;
const lists = () => requests.filter((r) => r.method === 'GET' && r.url.pathname === '/api/recordings');

async function openSheet(device: string) {
	await userEvent.click(await rowOf(device));
	return screen.findByRole('dialog');
}

describe('Recordings without Recordings view (#635)', () => {
	test('the page says there is no access and asks the server nothing', async () => {
		session.permissions = [];
		render(Page);
		await new Promise((done) => setTimeout(done, 400));
		expect(requests.filter((r) => r.url.pathname.startsWith('/api/recordings'))).toEqual([]);
	});
});

describe('legal hold on the Recordings page', () => {
	test('a held recording has the Legal hold tag with when, who and why; the other none', async () => {
		render(Page);
		const held = await rowOf('Reception');
		const tag = within(held).getByText('Legal hold');
		await userEvent.hover(tag);
		expect(await screen.findByText(/Held since .* by ben: Case 2026-17/)).toBeInTheDocument();
		expect(within(await rowOf('Lab')).queryByText('Legal hold')).toBeNull();
	});

	test('the filter asks the server for held=true and held=false, and All for both', async () => {
		render(Page);
		await rowOf('Lab');
		expect(lists().at(-1)?.url.searchParams.has('held')).toBe(false);
		const filter = screen.getByRole('group', { name: 'Legal hold' });
		await userEvent.click(within(filter).getByRole('button', { name: 'Held' }));
		await vi.waitFor(() => expect(lists().at(-1)?.url.searchParams.get('held')).toBe('true'));
		await vi.waitFor(() => expect(screen.queryByText('Lab')).toBeNull());
		await userEvent.click(within(filter).getByRole('button', { name: 'Not held' }));
		await vi.waitFor(() => expect(lists().at(-1)?.url.searchParams.get('held')).toBe('false'));
		await userEvent.click(within(filter).getByRole('button', { name: 'All' }));
		await vi.waitFor(() => expect(lists().at(-1)?.url.searchParams.has('held')).toBe(false));
	});

	test('Put on hold sends the reason and the sheet shows the hold', async () => {
		render(Page);
		const sheet = await openSheet('Lab');
		expect(within(sheet).queryByRole('button', { name: 'Lift hold' })).toBeNull();
		await userEvent.click(within(sheet).getByRole('button', { name: 'Put on hold' }));
		await vi.waitFor(() =>
			expect(requests.find((r) => r.method === 'PUT')).toMatchObject({
				url: expect.objectContaining({ pathname: `/api/recordings/${freeOne.id}/hold` }),
				body: { reason: 'Case 2026-18' }
			})
		);
		expect(await within(sheet).findByText('Case 2026-18')).toBeInTheDocument();
		expect(within(sheet).getByRole('button', { name: 'Lift hold' })).toBeInTheDocument();
		expect(within(sheet).queryByRole('button', { name: 'Delete' })).toBeNull();
	});

	test('a cancelled reason sends nothing', async () => {
		dialogs.reason = null;
		render(Page);
		const sheet = await openSheet('Lab');
		await userEvent.click(within(sheet).getByRole('button', { name: 'Put on hold' }));
		await vi.waitFor(() => expect(dialogs.asked.length).toBe(1));
		expect(requests.filter((r) => r.method !== 'GET')).toEqual([]);
	});

	test('a held recording offers Change reason and Lift hold but no Delete; Lift hold lifts it', async () => {
		render(Page);
		const sheet = await openSheet('Reception');
		expect(within(sheet).getByText('Case 2026-17')).toBeInTheDocument();
		expect(within(sheet).queryByRole('button', { name: 'Delete' })).toBeNull();
		await userEvent.click(within(sheet).getByRole('button', { name: 'Change reason' }));
		expect(dialogs.asked[0]).toBe('Change the reason of the hold|Case 2026-17');
		await userEvent.click(within(sheet).getByRole('button', { name: 'Lift hold' }));
		await vi.waitFor(() =>
			expect(
				requests.some((r) => r.method === 'DELETE' && r.url.pathname === `/api/recordings/${heldOne.id}/hold`)
			).toBe(true)
		);
		expect(await within(sheet).findByRole('button', { name: 'Delete' })).toBeInTheDocument();
		expect(within(sheet).getByRole('button', { name: 'Put on hold' })).toBeInTheDocument();
	});

	test('without recording.hold the sheet shows the hold but offers no hold buttons', async () => {
		session.permissions = ['recording.view', 'recording.delete'];
		render(Page);
		const sheet = await openSheet('Reception');
		expect(within(sheet).getByText('Case 2026-17')).toBeInTheDocument();
		for (const name of ['Put on hold', 'Change reason', 'Lift hold'])
			expect(within(sheet).queryByRole('button', { name })).toBeNull();
	});

	test('a delete the server refuses for a hold shows its message, and the sheet then shows the hold', async () => {
		deleteAnswer = {
			status: 409,
			body: {
				success: false,
				code: 'recording_held',
				error: "This recording is under a legal hold and can't be deleted. Lift the hold first."
			}
		};
		render(Page);
		const sheet = await openSheet('Lab');
		await userEvent.click(within(sheet).getByRole('button', { name: 'Delete' }));
		await vi.waitFor(() =>
			expect(toasts.items.map((x) => x.message)).toContain(
				"This recording is under a legal hold and can't be deleted. Lift the hold first."
			)
		);
		// someone put it on hold meanwhile: the sheet reads it again
		expect(await within(sheet).findByText('Case 2026-17')).toBeInTheDocument();
		expect(within(sheet).queryByRole('button', { name: 'Delete' })).toBeNull();
		expect(within(sheet).getByRole('button', { name: 'Lift hold' })).toBeInTheDocument();
	});

	test('the last recording of page 2 deleted: page 1 shows', async () => {
		let left = 51;
		paged = (url) => {
			const second = url.searchParams.get('offset') === '50' || url.searchParams.get('page') === '2';
			const rows = second ? (left > 50 ? [freeOne] : []) : [heldOne];
			return { recordings: rows, total: left };
		};
		render(Page);
		await rowOf('Reception');
		await userEvent.click(screen.getByRole('button', { name: /next/i }));
		const sheet = await openSheet('Lab');
		left = 50;
		await userEvent.click(within(sheet).getByRole('button', { name: 'Delete' }));
		expect(await screen.findByText('Reception')).toBeInTheDocument();
	});
});
