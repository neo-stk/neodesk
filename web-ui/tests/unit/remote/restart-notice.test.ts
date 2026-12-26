/**
 * Being told in the viewer that a restarted device is back online: the
 * request for the watch, what the page says when no mail can come, and the
 * wait for the bell's entry of this restart.
 */
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { setUnauthorizedHandler } from '../../../src/lib/api/client.ts';
import {
	FAST_FOR_MS,
	FAST_MS,
	GIVE_UP_MS,
	SLOW_MS,
	forgetRestarts,
	mailChoice,
	rememberMailChoice,
	tellWhenBack
} from '../../../src/lib/remote/restart-notice.svelte.ts';
import { toast, toasts } from '#lib/ui/toasts.svelte.ts';

const AT = '2026-12-03T21:00:00.000Z';
let hidden = false;
/** What POST .../restart-notice answers */
let watch: { status: number; body: unknown };
/** What the bell lists */
let items: unknown[];
let listStatus = 200;
const fetchMock = vi.fn();

function json(body: unknown, code = 200): Response {
	return Response.json(body, { status: code });
}

const back = (device: string, restartedAt: string) => ({
	id: `restart_back:${device}:1`,
	kind: 'restart_back',
	title: 'Reception PC',
	device_id: device,
	link: `/devices?open=${device}`,
	read: false,
	created_at: '2026-12-03T21:04:00.000Z',
	restarted_at: restartedAt
});

const posts = () => fetchMock.mock.calls.filter(([, init]) => init?.method === 'POST');
const lists = () => fetchMock.mock.calls.filter(([url]) => String(url).startsWith('/api/nd/notifications?'));
const shown = () => toasts.items.map((i) => `${i.type}: ${i.message}`);

beforeEach(() => {
	hidden = false;
	listStatus = 200;
	items = [];
	watch = { status: 200, body: { success: true, mail: false, at: AT } };
	Object.defineProperty(document, 'visibilityState', {
		configurable: true,
		get: () => (hidden ? 'hidden' : 'visible')
	});
	vi.useFakeTimers();
	fetchMock.mockReset();
	fetchMock.mockImplementation(async (url: string, init?: RequestInit) => {
		if (init?.method === 'POST') return json(watch.body, watch.status);
		if (url.startsWith('/api/nd/notifications?')) {
			if (listStatus !== 200) return json({ success: false, error: 'Unauthorized' }, listStatus);
			return json({ success: true, items, unread_count: items.length });
		}
		return json({ success: true });
	});
	vi.stubGlobal('fetch', fetchMock);
	setUnauthorizedHandler(() => {});
	localStorage.clear();
	toast.dismissAll();
});

afterEach(() => {
	forgetRestarts();
	toast.dismissAll();
	vi.useRealTimers();
	vi.unstubAllGlobals();
});

describe('asking for the watch', () => {
	test('posts the device and the mail choice', async () => {
		await tellWhenBack('900100012', 'Reception PC', true);
		expect(posts()).toHaveLength(1);
		const [url, init] = posts()[0]!;
		expect(url).toBe('/api/devices/900100012/restart-notice');
		expect(JSON.parse(String(init.body))).toEqual({ mail: true });
	});

	test('says why no mail will come', async () => {
		watch.body = { success: true, mail: false, reason: 'no_address', at: AT };
		await tellWhenBack('900100012', 'Reception PC', true);
		watch.body = { success: true, mail: false, reason: 'mail_off', at: AT };
		await tellWhenBack('900100012', 'Reception PC', true);
		expect(shown()).toEqual(['warning: remote.restart_mail_no_address', 'warning: remote.restart_mail_off']);
	});

	test('says nothing when a mail comes, or none was asked for', async () => {
		watch.body = { success: true, mail: true, at: AT };
		await tellWhenBack('900100012', 'Reception PC', true);
		watch.body = { success: true, mail: false, at: AT };
		await tellWhenBack('900100012', 'Reception PC', false);
		expect(shown()).toEqual([]);
	});

	test('a refusal says that no notification comes, and nothing is waited for', async () => {
		watch = { status: 403, body: { success: false, error: 'errors.forbidden' } };
		await expect(tellWhenBack('900100012', 'Reception PC', false)).resolves.toBeUndefined();
		expect(shown()).toEqual(['warning: remote.restart_notice_failed']);
		await vi.advanceTimersByTimeAsync(FAST_MS * 4);
		expect(lists()).toHaveLength(0);
	});
});

describe('waiting for the device', () => {
	test('asks the bell every 15 s and says once that the device is back', async () => {
		const told = vi.spyOn(toast, 'success');
		await tellWhenBack('900100012', 'Reception PC', false);
		expect(lists()).toHaveLength(0);
		await vi.advanceTimersByTimeAsync(FAST_MS * 2);
		expect(lists()).toHaveLength(2);
		expect(shown()).toEqual([]);

		items = [back('900100012', AT)];
		await vi.advanceTimersByTimeAsync(FAST_MS);
		expect(shown()).toEqual(['success: remote.restart_back']);
		// Told: no more questions, and the entry that stays in the bell is not told again
		await vi.advanceTimersByTimeAsync(FAST_MS * 10);
		expect(lists()).toHaveLength(3);
		expect(told).toHaveBeenCalledOnce();
	});

	test('an entry of another restart or another device is not this one', async () => {
		await tellWhenBack('900100012', 'Reception PC', false);
		items = [back('900100012', '2026-12-03T09:00:00.000Z'), back('900100099', AT)];
		await vi.advanceTimersByTimeAsync(FAST_MS * 3);
		expect(shown()).toEqual([]);
		expect(lists()).toHaveLength(3);
	});

	test('slows to once a minute after ten minutes and gives up after a day', async () => {
		await tellWhenBack('900100012', 'Reception PC', false);
		await vi.advanceTimersByTimeAsync(FAST_FOR_MS);
		const fast = lists().length;
		expect(fast).toBe(FAST_FOR_MS / FAST_MS);
		await vi.advanceTimersByTimeAsync(SLOW_MS * 5);
		expect(lists().length - fast).toBe(5);

		await vi.advanceTimersByTimeAsync(GIVE_UP_MS);
		const end = lists().length;
		await vi.advanceTimersByTimeAsync(SLOW_MS * 30);
		expect(lists().length).toBe(end);
	});

	test('asks nothing while the tab is hidden, and at once when it is shown', async () => {
		await tellWhenBack('900100012', 'Reception PC', false);
		hidden = true;
		items = [back('900100012', AT)];
		await vi.advanceTimersByTimeAsync(FAST_MS * 4);
		expect(lists()).toHaveLength(0);
		hidden = false;
		document.dispatchEvent(new Event('visibilitychange'));
		await vi.advanceTimersByTimeAsync(0);
		expect(lists()).toHaveLength(1);
		expect(shown()).toEqual(['success: remote.restart_back']);
	});

	test('a console session that ended stops the wait and does not leave the viewer', async () => {
		const signedOut = vi.fn();
		setUnauthorizedHandler(signedOut);
		await tellWhenBack('900100012', 'Reception PC', false);
		listStatus = 401;
		await vi.advanceTimersByTimeAsync(FAST_MS * 5);
		expect(lists()).toHaveLength(1);
		expect(signedOut).not.toHaveBeenCalled();
	});
});

test('the mail box remembers its last answer in this browser', () => {
	expect(mailChoice()).toBe(false);
	rememberMailChoice(true);
	expect(mailChoice()).toBe(true);
	rememberMailChoice(false);
	expect(mailChoice()).toBe(false);
});
