import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { setCsrfToken, setUnauthorizedHandler } from '../../../src/lib/api/client.ts';
import {
	POLL_MS,
	describe as describeRow,
	kindText,
	markAllRead,
	markRead,
	notifications,
	onPanelEvent,
	resetNotifications,
	startNotifications
} from '../../../src/lib/shell/notifications.svelte.ts';
import type { Notification } from '../../../src/lib/shell/api.ts';

let hidden = false;
let status = 200;
const fetchMock = vi.fn();

function json(body: unknown, code = 200): Response {
	return Response.json(body, { status: code });
}

const ITEMS = [
	{
		id: 'registration:lan:13',
		kind: 'registration',
		title: 'demo-lan-printer-pc',
		message: '900300001 · Windows · 10.0.9.14',
		link: '/registrations',
		read: false,
		created_at: '2026-11-08T18:24:40.000Z',
		device_id: '900300001',
		hostname: 'demo-lan-printer-pc'
	},
	{
		id: 29,
		kind: 'help_request',
		title: 'demo-reception-01',
		message: 'Printer',
		read: 1,
		created_at: '2026-11-08T17:00:00Z'
	}
];

const listCalls = () =>
	fetchMock.mock.calls.filter(([url]) => String(url).startsWith('/api/nd/notifications?')).length;

beforeEach(() => {
	hidden = false;
	status = 200;
	Object.defineProperty(document, 'visibilityState', {
		configurable: true,
		get: () => (hidden ? 'hidden' : 'visible')
	});
	vi.useFakeTimers();
	fetchMock.mockReset();
	fetchMock.mockImplementation(async (url: string) => {
		if (status !== 200)
			return json({ success: false, error: 'Unauthorized', code: 'session_required' }, status);
		if (url.startsWith('/api/nd/notifications?'))
			return json({ success: true, items: ITEMS, unread_count: 7 });
		return json({ success: true });
	});
	vi.stubGlobal('fetch', fetchMock);
	setUnauthorizedHandler(() => {});
	resetNotifications();
});

afterEach(() => {
	resetNotifications();
	vi.useRealTimers();
	vi.unstubAllGlobals();
});

function setHidden(h: boolean) {
	hidden = h;
	document.dispatchEvent(new Event('visibilitychange'));
}

describe('polling', () => {
	test('loads at start and every 30 s; the count is the server’s', async () => {
		startNotifications();
		await vi.advanceTimersByTimeAsync(0);
		expect(listCalls()).toBe(1);
		expect(fetchMock.mock.calls[0]![0]).toBe('/api/nd/notifications?limit=10');
		expect(notifications.unread).toBe(7);
		expect(notifications.items.map((i) => i.id)).toEqual(['registration:lan:13', '29']);
		expect(notifications.items[1]!.read).toBe(true);
		await vi.advanceTimersByTimeAsync(POLL_MS * 2);
		expect(listCalls()).toBe(3);
	});

	test('makes no requests while the tab is hidden, and loads when it is shown', async () => {
		startNotifications();
		await vi.advanceTimersByTimeAsync(0);
		setHidden(true);
		await vi.advanceTimersByTimeAsync(POLL_MS * 5);
		expect(listCalls()).toBe(1);
		setHidden(false);
		await vi.advanceTimersByTimeAsync(0);
		expect(listCalls()).toBe(2);
	});

	test('stops after a 401 (the sign-in page takes over)', async () => {
		const signedOut = vi.fn();
		setUnauthorizedHandler(signedOut);
		startNotifications();
		await vi.advanceTimersByTimeAsync(0);
		status = 401;
		await vi.advanceTimersByTimeAsync(POLL_MS);
		expect(listCalls()).toBe(2);
		expect(signedOut).toHaveBeenCalledWith('session_required');
		expect(notifications.failed).toBe(true);
		await vi.advanceTimersByTimeAsync(POLL_MS * 20);
		setHidden(true);
		setHidden(false);
		await vi.advanceTimersByTimeAsync(POLL_MS * 2);
		expect(listCalls()).toBe(2);
	});
});

describe('read state', () => {
	test('mark one read: POST with the CSRF token, one fewer unread', async () => {
		setCsrfToken('tok-123');
		startNotifications();
		await vi.advanceTimersByTimeAsync(0);
		await markRead('registration:lan:13');
		const call = fetchMock.mock.calls.find(([url]) => String(url).includes('/read'))!;
		expect(call[0]).toBe('/api/nd/notifications/registration%3Alan%3A13/read');
		expect(call[1]).toMatchObject({
			method: 'POST',
			headers: expect.objectContaining({ 'X-CSRF-Token': 'tok-123' })
		});
		expect(notifications.unread).toBe(6);
		expect(notifications.items[0]!.read).toBe(true);
		// Already read: no request
		fetchMock.mockClear();
		await markRead('registration:lan:13');
		expect(fetchMock).not.toHaveBeenCalled();
	});

	test('mark all read', async () => {
		setCsrfToken('tok-123');
		startNotifications();
		await vi.advanceTimersByTimeAsync(0);
		await markAllRead();
		const call = fetchMock.mock.calls.find(([url]) => String(url) === '/api/nd/notifications/read-all')!;
		expect(call[1]).toMatchObject({
			method: 'POST',
			headers: expect.objectContaining({ 'X-CSRF-Token': 'tok-123' })
		});
		expect(notifications.unread).toBe(0);
		expect(notifications.items.every((i) => i.read)).toBe(true);
	});
});

describe('panel events', () => {
	test('a new help request goes on top as unread; a status change reloads instead', async () => {
		startNotifications();
		await vi.advanceTimersByTimeAsync(0);
		onPanelEvent({
			type: 'help_request',
			id: 77,
			hostname: 'kiosk',
			device_id: '900100020',
			message: 'Help',
			status: 'pending'
		});
		expect(notifications.items[0]).toMatchObject({
			id: '77',
			hostname: 'kiosk',
			read: false,
			link: '/help-requests'
		});
		expect(notifications.unread).toBe(8);
		// The same request again does not count twice
		onPanelEvent({ type: 'help_request', id: 77, hostname: 'kiosk', status: 'open' });
		expect(notifications.unread).toBe(8);
		const before = listCalls();
		onPanelEvent({ type: 'help_request', id: 77, status: 'resolved' });
		await vi.advanceTimersByTimeAsync(0);
		expect(listCalls()).toBe(before + 1);
		onPanelEvent({ type: 'registration_pending' });
		await vi.advanceTimersByTimeAsync(0);
		expect(listCalls()).toBe(before + 2);
	});
});

describe('rows', () => {
	const base: Notification = {
		id: '1',
		kind: '',
		title: '',
		hostname: '',
		device_id: '',
		platform: '',
		ip: '',
		message: '',
		link: '',
		status: '',
		read: false,
		created_at: '',
		reporter: '',
		source: ''
	};

	test('a ticket or a reply from a mail names the sender in its first line, and no computer', () => {
		const ticket = describeRow({
			...base,
			id: 'ticket:40',
			kind: 'ticket',
			title: 'VPN does not connect',
			reporter: 'Erika Muster',
			device_id: '',
			source: 'mail',
			link: '/tickets?ticket=40'
		});
		expect(ticket).toMatchObject({
			byMail: true,
			name: 'Erika Muster',
			deviceId: '',
			detail: 'VPN does not connect'
		});
		expect(kindText(ticket)).toBe('mailintake.bell_ticket');
		const reply = describeRow({
			...base,
			id: 'ticket_reply:41',
			kind: 'ticket_reply',
			message: 'Still broken',
			reporter: 'Erika Muster',
			source: 'mail'
		});
		expect(kindText(reply)).toBe('mailintake.bell_reply');
		// One from a computer keeps the computer's words
		const fromComputer = describeRow({
			...base,
			kind: 'ticket',
			reporter: 'Erika',
			device_id: '9',
			source: 'device'
		});
		expect(fromComputer.byMail).toBe(false);
		expect(kindText(fromComputer)).toBe('notifications.kind_ticket');
		expect(kindText(describeRow({ ...base, kind: 'ticket_reply', source: 'device' }))).toBe(
			'notifications.kind_ticket_reply'
		);
	});

	test('a ticket from a computer names the person, the computer and the title, and opens the ticket', () => {
		const ticket = describeRow({
			...base,
			id: 'ticket:24',
			kind: 'ticket',
			title: 'The printer is jammed',
			message: 'Since this morning',
			reporter: 'Erika Muster',
			device_id: '900100001',
			link: '/tickets?ticket=24'
		});
		expect(ticket).toMatchObject({
			kind: 'ticket',
			isRegistration: false,
			name: 'Erika Muster',
			deviceId: '900100001',
			detail: 'The printer is jammed',
			link: '/tickets?ticket=24'
		});
		const reply = describeRow({
			...base,
			id: 'ticket_reply:31',
			kind: 'ticket_reply',
			title: 'The printer is jammed',
			message: 'It works again',
			link: '//evil.example'
		});
		expect(reply).toMatchObject({ kind: 'ticket_reply', detail: 'It works again', link: '/tickets' });
		expect(describeRow({ ...base, kind: 'help_request' }).kind).toBe('help_request');
	});

	test('a registration splits its message into platform and address, without dot separators', () => {
		const v = describeRow({
			...base,
			id: 'registration:lan:1',
			title: 'pc',
			device_id: '9001',
			message: '9001 · Windows · 10.0.0.5'
		});
		expect(v).toMatchObject({
			isRegistration: true,
			name: 'pc',
			platform: 'Windows',
			detail: 'Windows, 10.0.0.5'
		});
		expect(v.link).toBe('/registrations');
	});

	test('a device back after a restart names the device and opens it', () => {
		const v = describeRow({
			...base,
			id: 'restart_back:900100012:1796331600000',
			kind: 'restart_back',
			title: 'Reception PC',
			hostname: 'Reception PC',
			device_id: '900100012',
			link: '/devices?open=900100012',
			restarted_at: '2026-12-03T21:00:00.000Z'
		});
		expect(v).toMatchObject({
			kind: 'restart_back',
			isRegistration: false,
			name: 'Reception PC',
			deviceId: '900100012',
			detail: '',
			link: '/devices?open=900100012'
		});
		expect(kindText(v)).toBe('notifications.kind_restart_back');
		// One without a name shows its ID alone, and a link that leaves the console is not followed
		const bare = describeRow({
			...base,
			kind: 'restart_back',
			title: '900100012',
			device_id: '900100012',
			link: '//evil.example'
		});
		expect(bare).toMatchObject({ name: '', deviceId: '900100012', link: '/devices' });
	});

	test('links from the server stay inside the console', () => {
		expect(describeRow({ ...base, link: 'javascript:alert(1)' }).link).toBe('/help-requests');
		expect(describeRow({ ...base, link: '//evil.example/x' }).link).toBe('/help-requests');
		expect(describeRow({ ...base, link: '/help-requests?id=3' }).link).toBe('/help-requests?id=3');
	});
});
