/**
 * The device panel's Response section against recorded answers
 * (tests/fixtures/response-views.ts): each state in its own words, the
 * isolation's confirmation with the addresses by role and the override box
 * that must be ticked, a protected host the server names only at the
 * request, Withdraw with the action's name, the message form that asks
 * first, the codes of refused actions in words, and the read again while
 * the device still has to answer.
 */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { RESPONSE_VIEWS, responseView } from '../fixtures/response-views.ts';
import { ApiError } from '../../src/lib/api/client.ts';
import { session } from '../../src/lib/state/session.svelte.ts';
import { i18n } from '#lib/i18n/i18n.svelte.ts';
import enStrings from '../../../neodesk-server/console/static/files/lang/en.json';

const api = vi.hoisted(() => ({
	view: null as unknown,
	take: vi.fn(),
	cancel: vi.fn(),
	gets: 0,
	fail: null as Error | null
}));
const dialogs = vi.hoisted(() => ({
	confirm: vi.fn(async (_o: unknown) => true),
	confirmChecked: vi.fn(async (_o: unknown) => ({ confirmed: true, checked: true }))
}));

vi.mock('../../src/lib/api/response.ts', async (orig) => ({
	...(await orig<typeof import('../../src/lib/api/response.ts')>()),
	getResponse: async () => {
		api.gets++;
		if (api.fail) throw api.fail;
		return structuredClone(api.view);
	},
	takeResponse: api.take,
	cancelResponse: api.cancel
}));
vi.mock('#lib/ui/dialogs.svelte.ts', () => dialogs);

import ResponseSection from '../../src/lib/devices/panel/ResponseSection.svelte';
import { byKey, needsRefresh } from '../../src/lib/devices/panel/response-logic.ts';

function open(view: unknown) {
	api.view = view;
	render(ResponseSection, { device: { id: '900100001', hostname: 'demo-reception-01' } as never });
}

beforeEach(() => {
	session.permissions = ['device.view', 'device.respond', 'device.isolate'];
	api.take.mockReset();
	api.take.mockResolvedValue({ action: {} });
	api.cancel.mockReset();
	api.gets = 0;
	api.fail = null;
	dialogs.confirm.mockClear();
	dialogs.confirmChecked.mockClear();
});

afterEach(() => {
	i18n.strings = {};
	cleanup();
	vi.useRealTimers();
});

// t() answers with the key in the unit tests
describe('the Response section', () => {
	test('an isolation waiting for its confirmation', async () => {
		open(RESPONSE_VIEWS.pending);
		expect(await screen.findByText('device_response.isolation_pending')).toBeTruthy();
	});

	test('a confirmed isolation, its end, and a block the device enforces', async () => {
		open(RESPONSE_VIEWS.isolated);
		expect(await screen.findByText('device_response.isolated')).toBeTruthy();
		expect(screen.getByText('device_response.isolated_until')).toBeTruthy();
		expect(screen.getByText('device_response.block_enforced')).toBeTruthy();
		expect(screen.queryByText('device_response.allow_out_of_date')).toBeNull();
	});

	test('an allow list the device has in another version', async () => {
		open(RESPONSE_VIEWS.outOfDate);
		expect(await screen.findByText('device_response.allow_out_of_date')).toBeTruthy();
	});

	test('an isolation that may have rolled back', async () => {
		open(RESPONSE_VIEWS.rolledBack);
		expect(await screen.findByText('device_response.isolation_rolled_back')).toBeTruthy();
	});

	test('a release the device made, with its reason', async () => {
		open(RESPONSE_VIEWS.released);
		expect(await screen.findByText('device_response.released_local_admin')).toBeTruthy();
	});

	test('a block found on the device that it has not reported yet', async () => {
		open(RESPONSE_VIEWS.blockedUnreported);
		expect(await screen.findByText('device_response.block_not_reported')).toBeTruthy();
	});

	test('the isolation confirmation lists the addresses by role and needs the box for a protected host', async () => {
		i18n.strings = enStrings;
		open(RESPONSE_VIEWS.protectedHost);
		await fireEvent.click(await screen.findByRole('button', { name: 'Isolate from the network' }));
		await waitFor(() => expect(dialogs.confirmChecked).toHaveBeenCalled());
		const options = dialogs.confirmChecked.mock.calls[0]?.[0] as {
			items: string[];
			check: { required: boolean; hint: string };
		};
		expect(options.items).toEqual([
			'API: desk.example.com (443/tcp)',
			'ID server: id.example.com (21116/tcp, 21116/udp)',
			'Relay: relay.example.com (21117/tcp)',
			'Wazuh manager: wazuh.example.com (1514/tcp)'
		]);
		expect(options.check.required).toBe(true);
		expect(options.check.hint).toBe('Tick the box to isolate it anyway.');
		await waitFor(() => expect(api.take).toHaveBeenCalled());
		expect(api.take.mock.calls[0]?.[1]).toMatchObject({ action: 'isolate', override_protected: true });
	});

	test('a protected host the server names only at the request is asked again with its reasons', async () => {
		open(responseView());
		api.take.mockRejectedValueOnce(
			new ApiError('protected_host', 409, { data: { error: 'protected_host', reasons: ['neodesk_server'] } })
		);
		await fireEvent.click(await screen.findByRole('button', { name: 'device_response.isolate' }));
		await waitFor(() => expect(api.take).toHaveBeenCalledTimes(2));
		expect(dialogs.confirmChecked).toHaveBeenCalledTimes(2);
		const again = dialogs.confirmChecked.mock.calls[1]?.[0] as {
			check: { label: string; required: boolean };
		};
		expect(again.check.required).toBe(true);
		expect(api.take.mock.calls[1]?.[1]).toMatchObject({ action: 'isolate', override_protected: true });
	});

	test('isolate is off with the reason when the server cannot name its address', async () => {
		open(RESPONSE_VIEWS.noAddress);
		const button = await screen.findByRole('button', { name: 'device_response.isolate' });
		expect((button as HTMLButtonElement).disabled).toBe(true);
		expect(screen.getByText('device_response.error_address')).toBeTruthy();
	});

	test('withdraw names its action, and the codes of ended actions are in words', async () => {
		i18n.strings = enStrings;
		open(RESPONSE_VIEWS.withActions);
		const withdraw = await screen.findByRole('button', { name: 'Withdraw Lock screen' });
		await fireEvent.click(withdraw);
		await waitFor(() => expect(api.cancel).toHaveBeenCalledWith('900100001', 'lock_screen'.padEnd(32, '0')));
		expect(screen.getByText('Nobody is signed in on the device.')).toBeTruthy();
		expect(screen.getByText('The session service did not answer')).toBeTruthy();
	});

	test('a lock the device cannot confirm is not known, one that failed is failed', async () => {
		i18n.strings = enStrings;
		open(RESPONSE_VIEWS.lockNotKnown);
		const [unconfirmed, failed] = (await screen.findAllByText('Lock screen', { selector: 'li span' })).map(
			(el) => el.closest('li') as HTMLElement
		);
		expect(unconfirmed?.querySelector('.rs-status')?.textContent).toBe('not known');
		expect(unconfirmed?.textContent).toContain("this desktop doesn't say whether it did");
		expect(unconfirmed?.textContent).not.toContain('failed');
		expect(failed?.querySelector('.rs-status')?.textContent).toBe('failed');
	});

	test('the message form asks before it sends', async () => {
		open(responseView());
		await fireEvent.click(await screen.findByRole('button', { name: 'device_response.message' }));
		await fireEvent.input(screen.getByLabelText('device_response.message_title'), {
			target: { value: 'Patch night' }
		});
		await fireEvent.input(screen.getByLabelText('device_response.message_text'), {
			target: { value: 'Please save your work.' }
		});
		dialogs.confirm.mockResolvedValueOnce(false);
		const form = screen.getByLabelText('device_response.message_text').closest('form') as HTMLFormElement;
		await fireEvent.submit(form);
		await waitFor(() => expect(dialogs.confirm).toHaveBeenCalledTimes(1));
		expect(api.take).not.toHaveBeenCalled();
		await fireEvent.submit(form);
		await waitFor(() => expect(api.take).toHaveBeenCalledTimes(1));
		expect(api.take.mock.calls[0]?.[1]).toEqual({
			action: 'message',
			title: 'Patch night',
			text: 'Please save your work.'
		});
	});

	test('a failed read keeps the state and goes on asking', async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		open(RESPONSE_VIEWS.pending);
		expect(await screen.findByText('device_response.isolation_pending')).toBeTruthy();
		api.fail = new Error('no answer');
		await vi.advanceTimersByTimeAsync(15_000);
		expect(api.gets).toBe(2);
		expect(screen.getByText('device_response.isolation_pending')).toBeTruthy();
		await vi.advanceTimersByTimeAsync(15_000);
		expect(api.gets).toBe(3);
	});

	test('a failed first read says so and can be tried again', async () => {
		api.fail = new Error('no answer');
		open(RESPONSE_VIEWS.pending);
		expect(await screen.findByText('no answer')).toBeTruthy();
		api.fail = null;
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		expect(await screen.findByText('device_response.isolation_pending')).toBeTruthy();
	});

	test.each([
		['device_not_found', enStrings.device_response.code_device_not_found],
		['bad_answer', enStrings.errors.server_error]
	])('a first read refused with %s says it in a sentence', async (code, sentence) => {
		i18n.strings = enStrings;
		api.fail = new ApiError(code, 502, { data: { error: code } });
		open(RESPONSE_VIEWS.pending);
		expect(await screen.findByText(sentence)).toBeTruthy();
	});

	test('reads the view again only while the device still has to answer', () => {
		expect(needsRefresh(RESPONSE_VIEWS.pending as never)).toBe(true);
		expect(needsRefresh(RESPONSE_VIEWS.withActions as never)).toBe(true);
		expect(needsRefresh(RESPONSE_VIEWS.isolated as never)).toBe(false);
		expect(needsRefresh(RESPONSE_VIEWS.released as never)).toBe(false);
	});

	test('who set a part: the account, found on the device, or another organization', () => {
		expect(byKey('e2e_super_admin')).toBeNull();
		expect(byKey('unknown (found on the device)')).toBe('device_response.found_on_device');
		expect(byKey('')).toBe('device_response.by_other_org');
	});
});
