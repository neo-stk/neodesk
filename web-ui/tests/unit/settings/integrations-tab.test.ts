/**
 * Settings › Integrations: the webhooks and the notification channels of
 * one targets list, the notice for what the server switched off, the
 * channel sheet (service first, only that service's fields, quick picks,
 * masked secrets, refusals on their field) and the test button.
 */
import { cleanup, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, onTestFinished, test, vi } from 'vitest';
import { Reply, serve } from './serve.ts';
import { i18n } from '#lib/i18n/i18n.svelte.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));

import IntegrationsTab from '../../../src/lib/settings/tabs/IntegrationsTab.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';
import { toasts } from '#lib/ui/toasts.svelte.ts';

const MASK = '********';
const TARGETS = '/api/integrations/targets';
const EVENTS = [
	'alert.raised',
	'alert.acknowledged',
	'device.online',
	'device.offline',
	'help_request.opened',
	'help_request.closed',
	'ticket.created',
	'ticket.changed',
	'ticket.commented',
	'ticket.closed',
	'chat.waiting',
	'workflow.alert',
	'workflow.message'
];

const base = {
	url: '',
	scope_type: '',
	scope_id: '',
	headers: {},
	secret: '',
	secrets: {},
	settings: {},
	enabled: true,
	disabled_reason: '',
	notice: '',
	failures: 0,
	last_success_at: null,
	last_failure_at: null
};
const hook = {
	...base,
	id: 'int_hook',
	kind: 'webhook',
	name: 'Ticket bot',
	url: 'https://bot.example.com/hook',
	events: ['ticket.created']
};
const slack = {
	...base,
	id: 'int_slack',
	kind: 'slack',
	name: 'Ops room',
	events: ['alert.raised', 'help_request.opened', 'chat.waiting'],
	secrets: { webhook_url: MASK },
	settings: { language: 'de', time_zone: 'Europe/Berlin' },
	enabled: false,
	notice: 'gone'
};

function routes(extra: Record<string, unknown> = {}) {
	return serve({
		'GET /api/integrations/events': { events: EVENTS, payload_version: 1 },
		'GET /api/integrations/wazuh/connections': { connections: [], organizations: [] },
		'GET /api/integrations/ticket-sync/connections': { connections: [] },
		[`GET ${TARGETS}`]: { targets: [hook, slack] },
		'GET /api/panel/org': { organizations: [{ id: 'org_1', name: 'Fernhill' }] },
		'GET /api/device-groups': { groups: [] },
		[`POST ${TARGETS}`]: (body: unknown) => ({ ...base, id: 'int_new', ...(body as object) }),
		[`PATCH ${TARGETS}/int_slack`]: (body: unknown) => ({ ...slack, ...(body as object) }),
		...extra
	});
}

beforeEach(() => {
	session.permissions = ['server.config'];
	toasts.items = [];
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.permissions = [];
});

const channels = () => document.getElementById('channels-section')!;

describe('the lists', () => {
	test('webhooks and channels each list their own kind; the notice names the channel the server switched off', async () => {
		i18n.strings = {
			channels: { ui: { events_more_one: 'and {count} more', events_more_many: 'and {count} more' } }
		};
		onTestFinished(() => void (i18n.strings = {}));
		routes();
		render(IntegrationsTab);
		const section = await vi.waitFor(() => {
			const el = channels();
			expect(el).toBeTruthy();
			return el;
		});
		const row = within(section).getByText('Ops room').closest('tr')!;
		expect(row).toHaveTextContent('Slack');
		expect(row).toHaveTextContent('Alert raised, Help request opened and 1 more');
		expect(row).toHaveTextContent('Switched off: address gone');
		expect(within(section).queryByText('Ticket bot')).toBeNull();
		expect(within(document.getElementById('webhooks-section')!).getByText('Ticket bot')).toBeTruthy();
		expect(document.getElementById('integrations-notice')).toHaveTextContent(
			'Ops room: the address answered 410 Gone'
		);
	});

	test('the test button shows what the service answered', async () => {
		routes({
			'POST /api/integrations/targets/int_slack/test': {
				id: 'dlv_1',
				target_id: 'int_slack',
				event_type: 'webhook.test',
				status: 'failed',
				attempts: 1,
				last_status: 404,
				last_error: 'HTTP 404',
				response_excerpt: 'no_service'
			}
		});
		const user = userEvent.setup();
		render(IntegrationsTab);
		await user.click(await screen.findByRole('button', { name: 'Actions for Ops room' }));
		await user.click(await screen.findByRole('menuitem', { name: 'Send a test' }));
		const dialog = await screen.findByRole('dialog', { name: 'Test of Ops room' });
		expect(dialog).toHaveTextContent('Failed');
		expect(dialog).toHaveTextContent('404');
		expect(dialog).toHaveTextContent('HTTP 404');
		expect(dialog).toHaveTextContent('no_service');
	});
});

describe('the channel sheet', () => {
	test('asks for the service first, then only for what it needs', async () => {
		routes();
		const user = userEvent.setup();
		render(IntegrationsTab);
		await user.click(await screen.findByRole('button', { name: 'Add channel' }));
		const sheet = await screen.findByRole('dialog', { name: 'Add notification channel' });
		expect(within(sheet).queryByLabelText(/Name/)).toBeNull();
		await user.click(within(sheet).getByRole('radio', { name: /Pushover/ }));
		expect(within(sheet).getByLabelText(/User key/)).toBeTruthy();
		expect(within(sheet).getByLabelText(/API token/)).toBeTruthy();
		expect(within(sheet).queryByLabelText(/Webhook URL/)).toBeNull();
		expect(within(sheet).getByText(/Your user key is on the Pushover dashboard/)).toBeTruthy();
		await user.click(within(sheet).getByRole('radio', { name: /Slack/ }));
		expect(within(sheet).getByLabelText(/Webhook URL/)).toBeTruthy();
		expect(within(sheet).queryByLabelText(/User key/)).toBeNull();
		// Channels have no custom headers and no signing secret
		expect(within(sheet).queryByText(/Custom headers/)).toBeNull();
		expect(within(sheet).queryByText(/signing secret/i)).toBeNull();
	});

	test('adds an ntfy channel with the default events, a quick pick and the priority as a number', async () => {
		const server = routes();
		const user = userEvent.setup();
		render(IntegrationsTab);
		await user.click(await screen.findByRole('button', { name: 'Add channel' }));
		const sheet = await screen.findByRole('dialog', { name: 'Add notification channel' });
		await user.click(within(sheet).getByRole('radio', { name: /ntfy/ }));
		await user.type(within(sheet).getByLabelText(/^Name/), 'Phones');
		await user.type(within(sheet).getByLabelText(/^Topic/), 'neodesk-alerts');
		const tickets = within(sheet).getByRole('button', { name: 'Tickets' });
		expect(tickets).toHaveAttribute('aria-pressed', 'false');
		await user.click(tickets);
		expect(tickets).toHaveAttribute('aria-pressed', 'true');
		expect(within(sheet).getByRole('checkbox', { name: 'Ticket closed' })).toBeChecked();
		await user.click(sheet.querySelector<HTMLButtonElement>('button[type="submit"]')!);
		await vi.waitFor(() => expect(server.sent('POST', TARGETS)).toHaveLength(1));
		expect(server.sent('POST', TARGETS)[0]).toEqual({
			kind: 'ntfy',
			name: 'Phones',
			events: [
				'alert.raised',
				'help_request.opened',
				'ticket.created',
				'ticket.changed',
				'ticket.commented',
				'ticket.closed',
				'chat.waiting'
			],
			scope_type: '',
			scope_id: '',
			settings: { language: '', time_zone: '', server: '', topic: 'neodesk-alerts', priority: 3 },
			secrets: { token: '' },
			enabled: true
		});
		expect(await within(channels()).findByText('Phones')).toBeTruthy();
	});

	test('a missing required value is refused at its field before anything is sent', async () => {
		const server = routes();
		const user = userEvent.setup();
		render(IntegrationsTab);
		await user.click(await screen.findByRole('button', { name: 'Add channel' }));
		const sheet = await screen.findByRole('dialog', { name: 'Add notification channel' });
		await user.click(within(sheet).getByRole('radio', { name: /Gotify/ }));
		await user.type(within(sheet).getByLabelText(/^Name/), 'Gotify');
		await user.click(sheet.querySelector<HTMLButtonElement>('button[type="submit"]')!);
		expect(document.getElementById('channel-server-error')).toHaveTextContent(
			'This service needs this value.'
		);
		expect(document.getElementById('channel-token-error')).toHaveTextContent(
			'This service needs this value.'
		);
		expect(server.sent('POST', TARGETS)).toEqual([]);
	});

	test('a stored channel keeps its masked webhook URL and its service', async () => {
		const server = routes();
		const user = userEvent.setup();
		render(IntegrationsTab);
		await user.click(await screen.findByText('Ops room'));
		const sheet = await screen.findByRole('dialog', { name: 'Change channel Ops room' });
		expect(within(sheet).queryByRole('radio', { name: /Discord/ })).toBeNull();
		expect(within(sheet).getByTestId('channel-service')).toHaveTextContent('Slack');
		const url = within(sheet).getByLabelText(/Webhook URL/);
		expect(url).toHaveValue(MASK);
		expect(within(sheet).getByText(/Saved. Leave it as it is to keep it/)).toBeTruthy();
		expect(within(sheet).getByLabelText(/^Time zone/)).toHaveValue('Europe/Berlin');
		const name = within(sheet).getByLabelText(/^Name/);
		await user.clear(name);
		await user.type(name, 'Ops');
		await user.click(within(sheet).getByRole('button', { name: 'Devices going offline' }));
		await user.click(sheet.querySelector<HTMLButtonElement>('button[type="submit"]')!);
		await vi.waitFor(() => expect(server.sent('PATCH', `${TARGETS}/int_slack`)).toHaveLength(1));
		const body = server.sent('PATCH', `${TARGETS}/int_slack`)[0] as Record<string, unknown>;
		expect(body).toMatchObject({
			name: 'Ops',
			secrets: { webhook_url: MASK },
			settings: { language: 'de', time_zone: 'Europe/Berlin' },
			events: ['alert.raised', 'device.offline', 'help_request.opened', 'chat.waiting']
		});
		expect(body).not.toHaveProperty('kind');
		expect(body).not.toHaveProperty('url');
	});

	test('a refusal of the server goes on the field it names, with its message', async () => {
		routes({
			[`POST ${TARGETS}`]: new Reply(
				{ success: false, error: 'This is not a Discord webhook URL.', code: 'invalid_secrets.webhook_url' },
				400
			)
		});
		const user = userEvent.setup();
		render(IntegrationsTab);
		await user.click(await screen.findByRole('button', { name: 'Add channel' }));
		const sheet = await screen.findByRole('dialog', { name: 'Add notification channel' });
		await user.click(within(sheet).getByRole('radio', { name: /Discord/ }));
		await user.type(within(sheet).getByLabelText(/^Name/), 'Team');
		await user.type(within(sheet).getByLabelText(/Webhook URL/), 'https://example.com/x');
		await user.click(sheet.querySelector<HTMLButtonElement>('button[type="submit"]')!);
		await vi.waitFor(() =>
			expect(document.getElementById('channel-webhook-url-error')).toHaveTextContent(
				'This is not a Discord webhook URL.'
			)
		);
	});
});
