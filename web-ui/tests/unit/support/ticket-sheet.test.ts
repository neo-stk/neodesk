/**
 * The ticket sheet offers the comment box only to accounts that may
 * comment (device.edit, as the server asks since TK5).
 */
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import TicketSheet from '../../../src/routes/(console)/tickets/TicketSheet.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';

const dialogs = vi.hoisted(() => ({ answer: true, asked: [] as unknown[] }));
vi.mock('#lib/ui/dialogs.svelte.ts', () => ({
	confirm: async (options: unknown) => {
		dialogs.asked.push(options);
		return dialogs.answer;
	}
}));

beforeEach(() => {
	vi.stubGlobal('fetch', async () => {
		const ticket = { id: 3, title: 'Kiosk', status: 'open', priority: 'high', comments: [], attachments: [] };
		return new Response(JSON.stringify(ticket), {
			status: 200,
			headers: { 'Content-Type': 'application/json' }
		});
	});
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.permissions = [];
	session.user = null;
});

function signIn(role: string, permissions: string[]) {
	session.isSuperAdmin = false;
	session.permissions = permissions;
	session.user = { id: 1, username: 'demo', role, preferred_language: null, avatar_version: null };
}

const props = {
	id: 3,
	onclose: () => {},
	onchanged: () => {},
	onedit: () => {},
	ondelete: async () => false
};

describe('ticket sheet', () => {
	test.each([
		['viewer', ['device.view'], false],
		['operator', ['device.view', 'device.edit'], true]
	])('%s: the comment box only with device.edit', async (role, permissions, shown) => {
		signIn(role, permissions);
		render(TicketSheet, props);
		await vi.waitFor(() => expect(screen.queryByText('tickets.no_comments')).not.toBeNull());
		expect(!!screen.queryByRole('button', { name: 'tickets.add_comment' })).toBe(shown);
		expect(!!screen.queryByLabelText('tickets.comment_label')).toBe(shown);
	});
});

describe('a ticket from a computer', () => {
	test('the creator and the replies from the app read as the person at the computer', async () => {
		vi.stubGlobal('fetch', async () => {
			const ticket = {
				id: 4,
				title: 'Printer',
				status: 'open',
				priority: 'medium',
				source: 'device',
				reporter: 'Erika Muster',
				created_by: 'agent:900100001',
				device_id: '900100001',
				comments: [
					{
						id: 1,
						author: 'agent:900100001',
						body: 'It stopped again',
						from: 'device',
						created_at: '2026-11-27 10:00:00'
					},
					{ id: 2, author: 'demo', body: 'On my way', from: 'staff', created_at: '2026-11-27 10:05:00' }
				],
				attachments: [
					{ id: 7, filename: 'computer-info.json', size_bytes: 900, uploaded_by: 'agent:900100001' }
				]
			};
			return new Response(JSON.stringify(ticket), {
				status: 200,
				headers: { 'Content-Type': 'application/json' }
			});
		});
		signIn('operator', ['device.view', 'device.edit']);
		render(TicketSheet, { ...props, id: 4 });
		await vi.waitFor(() => expect(screen.queryByText('It stopped again')).not.toBeNull());
		// Created by, the reply and the file: the person at the computer, never agent:<id>
		expect(screen.getAllByText('tickets.at_computer_named').length).toBe(2);
		expect(screen.queryByText(/agent:900100001/)).toBeNull();
	});
});

describe('a ticket a mail opened', () => {
	test('the sender, their replies and files read "by mail", and the composer says who gets the comment', async () => {
		vi.stubGlobal('fetch', async () => {
			const ticket = {
				id: 6,
				title: 'VPN',
				status: 'open',
				priority: 'medium',
				source: 'mail',
				reporter: 'Erika Muster',
				requester_email: 'erika@example.com',
				created_by: 'mail:erika@example.com',
				comments: [
					{
						id: 1,
						author: 'Erika Muster',
						body: 'Still broken',
						from: 'mail',
						created_at: '2026-11-27 10:00:00'
					},
					{ id: 2, author: 'demo', body: 'Looking', from: 'staff', created_at: '2026-11-27 10:05:00' }
				],
				attachments: [{ id: 8, filename: 'screenshot.png', size_bytes: 900, uploaded_by: 'Erika Muster' }]
			};
			return new Response(JSON.stringify(ticket), {
				status: 200,
				headers: { 'Content-Type': 'application/json' }
			});
		});
		signIn('operator', ['device.view', 'device.edit']);
		render(TicketSheet, { ...props, id: 6 });
		await vi.waitFor(() => expect(screen.queryByText('Still broken')).not.toBeNull());
		// Created by and the reply; the file's line holds it too
		expect(screen.getAllByText('tickets.by_mail_named').length).toBe(2);
		expect(screen.getByText(/screenshot\.png/).closest('a')?.textContent).toContain('tickets.by_mail_named');
		expect(screen.queryByText(/mail:erika@example\.com/)).toBeNull();
		expect(screen.getByRole('link', { name: 'erika@example.com' }).getAttribute('href')).toBe(
			'mailto:erika@example.com'
		);
		expect(screen.queryByText('tickets.mail_hint')).not.toBeNull();
	});
});

describe('an internal note', () => {
	test('the comma after the time sits with the time, not a gap away', async () => {
		vi.stubGlobal('fetch', async () => {
			const ticket = {
				id: 5,
				title: 'Scanner',
				status: 'open',
				priority: 'medium',
				comments: [
					{
						id: 1,
						author: 'demo',
						body: 'Driver 3.2',
						is_internal: true,
						from: 'staff',
						created_at: '2026-11-27 10:00:00'
					}
				],
				attachments: []
			};
			return new Response(JSON.stringify(ticket), {
				status: 200,
				headers: { 'Content-Type': 'application/json' }
			});
		});
		signIn('operator', ['device.view', 'device.edit']);
		render(TicketSheet, { ...props, id: 5 });
		await vi.waitFor(() => expect(screen.queryByText('Driver 3.2')).not.toBeNull());
		// The head is a row with a gap between its items: a comma of its own there gets a space before it
		const head = screen.getByText('tickets.internal_label').closest('.comment-head')!;
		const loose = [...head.childNodes].filter(
			(n) => n.nodeType === Node.TEXT_NODE && n.textContent!.includes(',')
		);
		expect(loose).toEqual([]);
		expect(head.textContent).toMatch(/,\s*tickets\.internal_label/);
	});
});

describe('reopening', () => {
	test.each([
		['open', false],
		['in_progress', false],
		['resolved', true],
		['closed', true]
	])('a ticket that is %s offers Reopen ticket: %s', async (state, shown) => {
		const calls: string[] = [];
		vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input);
			calls.push(`${init?.method ?? 'GET'} ${url}`);
			if (url.endsWith('/reopen')) state = 'open';
			const body = url.endsWith('/reopen')
				? { success: true }
				: { id: 3, title: 'Kiosk', status: state, priority: 'high', comments: [], attachments: [] };
			return new Response(JSON.stringify(body), {
				status: 200,
				headers: { 'Content-Type': 'application/json' }
			});
		});
		signIn('operator', ['device.view', 'device.edit']);
		render(TicketSheet, props);
		await vi.waitFor(() => expect(screen.queryByText('tickets.no_comments')).not.toBeNull());
		const button = screen.queryByRole('button', { name: 'tickets.reopen' });
		expect(!!button).toBe(shown);
		if (!button) return;
		button.click();
		await vi.waitFor(() => expect(screen.queryByRole('button', { name: 'tickets.reopen' })).toBeNull());
		expect(calls.filter((c) => c.startsWith('POST'))).toEqual(['POST /api/tickets/3/reopen']);
		expect(screen.queryByRole('button', { name: 'tickets.mark_in_progress' })).not.toBeNull();
	});
});

describe('your own comments', () => {
	/** A ticket with a comment by demo (edited once), one by admin and one from the computer */
	function serve(pending?: Promise<void>) {
		const calls: string[] = [];
		const comments = [
			{
				id: 1,
				author: 'demo',
				body: 'Mine',
				from: 'staff',
				created_at: '2026-11-27 10:00:00',
				edited_at: null
			},
			{ id: 2, author: 'admin', body: 'Not mine', from: 'staff', created_at: '2026-11-27 10:01:00' },
			{
				id: 3,
				author: 'agent:900100001',
				body: 'From the app',
				from: 'device',
				created_at: '2026-11-27 10:02:00'
			}
		];
		vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
			const url = String(input);
			const method = init?.method ?? 'GET';
			calls.push(`${method} ${url}${init?.body ? ' ' + String(init.body) : ''}`);
			if (method !== 'GET' && pending) await pending;
			if (method === 'PATCH') {
				const mine: Record<string, unknown> = comments[0]!;
				mine.body = JSON.parse(String(init!.body)).body;
				mine.edited_at = '2026-11-28 09:30:00';
			}
			if (method === 'DELETE') comments.splice(0, 1);
			const body =
				method === 'GET'
					? { id: 3, title: 'Kiosk', status: 'open', priority: 'high', comments, attachments: [] }
					: { success: true };
			return new Response(JSON.stringify(body), {
				status: 200,
				headers: { 'Content-Type': 'application/json' }
			});
		});
		signIn('operator', ['device.view', 'device.edit']);
		render(TicketSheet, props);
		return calls;
	}

	test.each(['add', 'edit'])('keeps new typing while saving a comment (%s)', async (mode) => {
		let release!: () => void;
		const wait = new Promise<void>((r) => {
			release = r;
		});
		HTMLElement.prototype.scrollIntoView = vi.fn();
		serve(wait);
		await screen.findByText('Mine');
		if (mode === 'edit') {
			await fireEvent.click(screen.getByRole('button', { name: 'tickets.comment_actions' }));
			await fireEvent.click(await screen.findByRole('menuitem', { name: 'actions.edit' }));
		}
		const label = mode === 'edit' ? 'tickets.comment_edit_label' : 'tickets.comment_label';
		const field = await screen.findByLabelText(label);
		await fireEvent.input(field, { target: { value: 'First' } });
		await fireEvent.submit(field.closest('form')!);
		await fireEvent.input(field, { target: { value: 'Next' } });
		release();
		await screen.findByText(mode === 'edit' ? 'tickets.comment_saved' : 'tickets.comment_added');
		expect(screen.getByLabelText(label)).toHaveValue('Next');
	});

	test('only your own comment has the menu', async () => {
		serve();
		await vi.waitFor(() => expect(screen.queryByText('From the app')).not.toBeNull());
		const menus = screen.getAllByRole('button', { name: 'tickets.comment_actions' });
		expect(menus.length).toBe(1);
		expect(menus[0]!.closest('[data-comment]')?.getAttribute('data-comment')).toBe('1');
		expect(screen.queryByText('tickets.comment_edited')).toBeNull();
	});

	test('a viewer gets no menu, also on a comment with its name', async () => {
		vi.stubGlobal('fetch', async () => {
			const ticket = {
				id: 3,
				title: 'Kiosk',
				status: 'open',
				comments: [{ id: 1, author: 'demo', body: 'Mine', from: 'staff', created_at: '2026-11-27 10:00:00' }],
				attachments: []
			};
			return new Response(JSON.stringify(ticket), {
				status: 200,
				headers: { 'Content-Type': 'application/json' }
			});
		});
		signIn('viewer', ['device.view']);
		render(TicketSheet, props);
		await vi.waitFor(() => expect(screen.queryByText('Mine')).not.toBeNull());
		expect(screen.queryByRole('button', { name: 'tickets.comment_actions' })).toBeNull();
	});

	test('edit in place: Save sends the trimmed text, and the comment says edited', async () => {
		const calls = serve();
		await vi.waitFor(() => expect(screen.queryByText('Mine')).not.toBeNull());
		await fireEvent.click(screen.getByRole('button', { name: 'tickets.comment_actions' }));
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'actions.edit' }));
		const field = (await screen.findByLabelText('tickets.comment_edit_label')) as HTMLTextAreaElement;
		expect(field.value).toBe('Mine');
		await fireEvent.input(field, { target: { value: '  Mine, corrected  ' } });
		await fireEvent.click(screen.getByRole('button', { name: 'actions.save' }));
		await vi.waitFor(() => expect(screen.queryByText('Mine, corrected')).not.toBeNull());
		expect(calls.filter((c) => !c.startsWith('GET'))).toEqual([
			'PATCH /api/tickets/3/comments/1 {"body":"Mine, corrected"}'
		]);
		const mark = screen.getByText('tickets.comment_edited');
		expect(mark.getAttribute('title')).toBe('tickets.comment_edited_at');
		expect(screen.queryByLabelText('tickets.comment_edit_label')).toBeNull();
	});

	test('Cancel leaves the comment as it was', async () => {
		const calls = serve();
		await vi.waitFor(() => expect(screen.queryByText('Mine')).not.toBeNull());
		await fireEvent.click(screen.getByRole('button', { name: 'tickets.comment_actions' }));
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'actions.edit' }));
		const field = (await screen.findByLabelText('tickets.comment_edit_label')) as HTMLTextAreaElement;
		await fireEvent.input(field, { target: { value: 'Changed my mind' } });
		await fireEvent.click(screen.getByRole('button', { name: 'actions.cancel' }));
		expect(screen.queryByLabelText('tickets.comment_edit_label')).toBeNull();
		expect(screen.queryByText('Mine')).not.toBeNull();
		expect(calls.filter((c) => !c.startsWith('GET'))).toEqual([]);
	});

	test('delete asks first, and only a yes deletes', async () => {
		const calls = serve();
		await vi.waitFor(() => expect(screen.queryByText('Mine')).not.toBeNull());
		dialogs.asked = [];
		dialogs.answer = false;
		await fireEvent.click(screen.getByRole('button', { name: 'tickets.comment_actions' }));
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'tickets.comment_delete' }));
		await vi.waitFor(() => expect(dialogs.asked.length).toBe(1));
		expect(calls.filter((c) => !c.startsWith('GET'))).toEqual([]);

		dialogs.answer = true;
		await fireEvent.click(screen.getByRole('button', { name: 'tickets.comment_actions' }));
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'tickets.comment_delete' }));
		await vi.waitFor(() => expect(screen.queryByText('Mine')).toBeNull());
		expect(dialogs.asked[1]).toMatchObject({ title: 'tickets.comment_delete_title', danger: true });
		expect(calls.filter((c) => !c.startsWith('GET'))).toEqual(['DELETE /api/tickets/3/comments/1']);
	});
});

describe('external ticket links and synced comments', () => {
	test('renders safe https link, refuses javascript URL as anchor, and locks synced comment', async () => {
		vi.stubGlobal('fetch', async () => {
			const ticket = {
				id: 9,
				title: 'VPN',
				status: 'open',
				priority: 'medium',
				comments: [
					{
						id: 11,
						author: 'demo',
						body: 'From Zammad',
						from: 'sync',
						created_at: '2026-12-28 10:00:00'
					}
				],
				attachments: [],
				external_links: [
					{
						connection_id: 'tsy_1',
						connection_name: 'Zammad',
						kind: 'zammad',
						remote_id: '50',
						remote_number: '90050',
						remote_url: 'https://zammad.example/#ticket/zoom/50'
					},
					{
						connection_id: 'tsy_2',
						connection_name: 'Unsafe',
						kind: 'zammad',
						remote_id: '51',
						remote_number: '90051',
						remote_url: 'javascript:alert(1)'
					}
				]
			};
			return new Response(JSON.stringify(ticket), {
				status: 200,
				headers: { 'Content-Type': 'application/json' }
			});
		});
		signIn('operator', ['device.view', 'device.edit']);
		render(TicketSheet, { ...props, id: 9 });
		await vi.waitFor(() => expect(screen.queryByText('From Zammad')).not.toBeNull());
		const link = screen.getByRole('link', { name: 'Zammad #90050' });
		expect(link.getAttribute('href')).toBe('https://zammad.example/#ticket/zoom/50');
		expect(screen.queryByRole('link', { name: 'Unsafe #90051' })).toBeNull();
		expect(screen.getByText('Unsafe #90051')).toBeTruthy();
		expect(screen.getByText(/ticketsync\.comment_synced/)).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'tickets.comment_actions' })).toBeNull();
	});
});
