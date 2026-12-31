import { cleanup, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { Reply, serve } from '../settings/serve.ts';
import TicketSyncSection from '../../../src/lib/integrations/ticketsync/TicketSyncSection.svelte';
import { safeExternalUrl } from '../../../src/lib/integrations/ticketsync/model.ts';
import { i18n } from '#lib/i18n/i18n.svelte.ts';
import { toasts } from '#lib/ui/toasts.svelte.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));

const MASK = '********';
const BASE = '/api/integrations/ticket-sync';

const scopes = {
	orgs: [],
	groups: [],
	scopeErrors: { organization: '', device_group: '' },
	onscopesretry: vi.fn()
};

const baseConn = {
	id: 'tsy_1',
	kind: 'zammad',
	name: 'Fernhill Zammad',
	url: 'https://zammad.fernhill-it.example',
	scope_type: '',
	scope_id: '',
	settings: {
		group: 'Support',
		default_customer: '',
		link_field: '',
		sync_attachments: true,
		import_new: false,
		poll_interval_seconds: 300,
		tls_verify: true
	},
	mapping: {
		status_to_remote: { open: 'open', in_progress: 'open', resolved: 'closed', closed: 'closed' },
		status_from_remote: { open: 'open', closed: 'closed' },
		priority_to_remote: { low: '1 low', medium: '2 normal', high: '3 high', critical: '3 high' },
		priority_from_remote: { '1 low': 'low', '2 normal': 'medium', '3 high': 'high' },
		assignee_map: {},
		match_assignee_by_email: true,
		internal_notes: 'internal'
	},
	secrets: { api_token: MASK },
	webhook_url: 'https://nd.fernhill-it.example/api/integrations/ticket-sync/webhook/tsy_1',
	enabled: true,
	disabled_reason: '',
	notice: '',
	failures: 0,
	last_sync_at: null,
	last_ok_at: null,
	last_error: '',
	last_poll_at: null
};

beforeEach(() => {
	i18n.strings = {
		ticketsync: {
			title: 'Ticket sync',
			description: 'Sync tickets two-way with Zammad.',
			add: 'Add connection',
			edit_title: 'Change connection {name}',
			none: 'No ticket sync connections yet.',
			col_system: 'System',
			col_last_sync: 'Last sync',
			col_source: 'Source',
			col_action: 'Action',
			col_ticket: 'Ticket',
			col_detail: 'Detail',
			state_on: 'Active',
			state_off: 'Off',
			state_error: 'Error',
			state_gone: 'Switched off: address gone',
			state_failures: 'Switched off: repeated failures',
			off_title: 'The server switched off a ticket sync connection',
			off_gone: '{name}: the remote system answered 410 Gone.',
			off_failures: '{name}: deliveries kept failing.',
			actions_for: 'Actions for {name}',
			action_test: 'Test connection',
			action_run: 'Sync now',
			action_log: 'Sync log',
			action_rotate: 'New webhook secret',
			secret_title: 'Copy the webhook signing secret',
			secret_fresh: 'Shown once.',
			section_connection: 'Connection',
			section_zammad: 'Zammad settings',
			section_mapping: 'Field mapping',
			section_webhook: 'Incoming webhook',
			url: 'Zammad URL',
			url_hint: 'Base address',
			url_http_hint: 'Unencrypted without https.',
			api_token: 'API token',
			api_token_hint: 'Personal access token',
			api_token_masked: 'Saved.',
			tls_verify: 'Verify TLS certificate',
			enabled: 'Connection enabled',
			group: 'Zammad group',
			group_hint: 'Group name',
			discover: 'Load from Zammad',
			discover_done: 'Loaded from Zammad.',
			default_customer: 'Default customer email',
			default_customer_hint: 'Fallback email',
			link_field: 'Custom link field',
			link_field_hint: 'Optional field',
			sync_attachments: 'Sync attachments',
			import_new: 'Import new tickets',
			poll_interval: 'Poll interval (seconds)',
			poll_interval_hint: '0 or 60-86400',
			poll_off_hint: 'Webhooks only, lost ones stay lost',
			internal_notes: 'Internal notes',
			internal_internal: 'Keep internal',
			internal_public: 'Share publicly',
			internal_off: 'Do not sync',
			status_to_remote: 'Status out',
			status_from_remote: 'Status in',
			priority_to_remote: 'Priority out',
			priority_from_remote: 'Priority in',
			match_by_email: 'Match by email',
			assignee_map: 'Assignee map',
			assignee_user: 'NeoDesk user',
			assignee_remote: 'Zammad user',
			assignee_add: 'Add mapping',
			webhook_url: 'Webhook URL',
			webhook_steps: 'Create webhook in Zammad.',
			added: 'Connection added.',
			saved: 'Connection saved.',
			deleted: 'Connection deleted.',
			test_ok: 'Connected as {user}.',
			test_failed: 'Connection test failed.',
			run_done: 'Synced {imported}/{updated}/{comments}/{files}.',
			run_failed: 'Sync failed.',
			log_title: 'Sync log for {name}',
			log_tab_activity: 'Activity',
			log_tab_deliveries: 'Outgoing deliveries',
			log_empty: 'No sync activity yet.',
			outcome_ok: 'OK',
			outcome_skipped: 'Skipped',
			outcome_failed: 'Failed',
			source_event: 'NeoDesk event',
			source_webhook: 'Webhook',
			source_poll: 'Poll',
			source_manual: 'Manual',
			save_first: 'Save first.'
		}
	};
	toasts.items = [];
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	i18n.strings = {};
});

describe('safeExternalUrl', () => {
	test('accepts http and https and rejects unsafe schemes', () => {
		expect(safeExternalUrl('https://zammad.example/#ticket/zoom/1')).toBe(
			'https://zammad.example/#ticket/zoom/1'
		);
		expect(safeExternalUrl('http://10.0.0.5:8080/ticket/2')).toBe('http://10.0.0.5:8080/ticket/2');
		expect(safeExternalUrl('javascript:alert(1)')).toBeNull();
		expect(safeExternalUrl('data:text/html,hi')).toBeNull();
		expect(safeExternalUrl('')).toBeNull();
	});
});

describe('TicketSyncSection', () => {
	test('lists connections and shows switched-off notice for 410 Gone', async () => {
		serve({
			[`GET ${BASE}/connections`]: {
				connections: [{ ...baseConn, enabled: false, disabled_reason: 'gone', notice: 'gone' }]
			}
		});
		render(TicketSyncSection, scopes);
		expect(await screen.findByText('Fernhill Zammad')).toBeTruthy();
		expect(screen.getByText('Switched off: address gone')).toBeTruthy();
		expect(screen.getByText(/410 Gone/)).toBeTruthy();
	});

	test('creates a connection and shows the webhook secret once', async () => {
		const server = serve({
			[`GET ${BASE}/connections`]: { connections: [] },
			[`POST ${BASE}/connections`]: (body: unknown) => ({
				...baseConn,
				...(body as object),
				id: 'tsy_new',
				webhook_secret: 'whsec_once_shown_secret'
			})
		});
		const user = userEvent.setup();
		render(TicketSyncSection, scopes);
		await user.click(await screen.findByRole('button', { name: 'Add connection' }));
		const sheet = await screen.findByRole('dialog', { name: 'Add connection' });
		await user.type(within(sheet).getByLabelText(/Name/), 'Ops Zammad');
		await user.type(within(sheet).getByLabelText(/Zammad URL/), 'https://zammad.ops.example');
		await user.type(within(sheet).getByLabelText(/API token/), 'zmd-token-123');
		await user.click(sheet.querySelector<HTMLButtonElement>('button[type="submit"]')!);

		await vi.waitFor(() => expect(server.sent('POST', `${BASE}/connections`)).toHaveLength(1));
		expect(server.sent('POST', `${BASE}/connections`)[0]).toMatchObject({
			kind: 'zammad',
			name: 'Ops Zammad',
			url: 'https://zammad.ops.example',
			secrets: { api_token: 'zmd-token-123' }
		});
		const secretDialog = await screen.findByRole('dialog', { name: 'Copy the webhook signing secret' });
		expect(secretDialog).toHaveTextContent('whsec_once_shown_secret');
	});

	test('shows why a connection fails, and what an interval of 0 means', async () => {
		const settings = { ...baseConn.settings, poll_interval_seconds: 0 };
		serve({
			[`GET ${BASE}/connections`]: {
				connections: [{ ...baseConn, settings, last_error: 'Poll: Zammad answered HTTP 502' }]
			}
		});
		render(TicketSyncSection, scopes);
		expect(await screen.findByText('Poll: Zammad answered HTTP 502')).toBeTruthy();
		await userEvent.setup().click(screen.getByText('Fernhill Zammad'));
		expect(await screen.findByText('Webhooks only, lost ones stay lost')).toBeTruthy();
	});

	test('says that an http address is not encrypted', async () => {
		serve({ [`GET ${BASE}/connections`]: { connections: [] } });
		const user = userEvent.setup();
		render(TicketSyncSection, scopes);
		await user.click(await screen.findByRole('button', { name: 'Add connection' }));
		const sheet = await screen.findByRole('dialog', { name: 'Add connection' });
		const url = within(sheet).getByLabelText(/Zammad URL/);
		await user.type(url, 'https://10.0.0.5');
		expect(within(sheet).getByText('Base address')).toBeTruthy();
		await user.clear(url);
		await user.type(url, 'http://10.0.0.5');
		expect(within(sheet).getByText('Unencrypted without https.')).toBeTruthy();
	});

	test('refuses masked token when origin changes and supports discover, test, run and log', async () => {
		serve({
			[`GET ${BASE}/connections`]: { connections: [baseConn] },
			[`POST ${BASE}/connections/tsy_1/discover`]: {
				groups: [{ id: '1', name: 'IT Support' }],
				states: [{ id: '2', name: 'open' }],
				priorities: [{ id: '2', name: '2 normal' }],
				agents: [{ id: '5', name: 'Alice Tech', email: 'alice@fernhill-it.example' }]
			},
			[`POST ${BASE}/connections/tsy_1/test`]: {
				ok: true,
				user: 'NeoDesk Bot',
				groups: ['Support'],
				group_found: true,
				duration_ms: 42
			},
			[`POST ${BASE}/connections/tsy_1/run`]: {
				ok: true,
				result: { checked: 1, imported: 0, updated: 1, comments: 2, files: 0, skipped: 0, failed: 0 }
			},
			[`GET ${BASE}/connections/tsy_1/log`]: {
				entries: [
					{
						id: 'tsl_1',
						connection_id: 'tsy_1',
						direction: 'in',
						source: 'webhook',
						action: 'update_ticket',
						ticket_id: 42,
						remote_id: '101',
						outcome: 'ok',
						detail: 'updated from remote',
						at: '2026-12-28T10:00:00Z'
					}
				]
			},
			[`GET ${BASE}/connections/tsy_1/deliveries`]: { deliveries: [] },
			[`PATCH ${BASE}/connections/tsy_1`]: new Reply(
				{ success: false, error: 'enter again', code: 'invalid_secrets.api_token' },
				400
			)
		});
		const user = userEvent.setup();
		render(TicketSyncSection, scopes);
		await user.click(await screen.findByText('Fernhill Zammad'));
		const sheet = await screen.findByRole('dialog', { name: 'Change connection Fernhill Zammad' });

		await user.click(within(sheet).getByRole('button', { name: 'Load from Zammad' }));
		expect(await within(sheet).findByText('Loaded from Zammad.')).toBeTruthy();

		await user.click(within(sheet).getByRole('button', { name: 'Test connection' }));
		expect(await within(sheet).findByText('Connected as NeoDesk Bot.')).toBeTruthy();

		await user.click(within(sheet).getByRole('button', { name: 'Sync now' }));
		expect(await within(sheet).findByText('Synced 0/1/2/0.')).toBeTruthy();

		// Changing URL while keeping masked token fails client-side validation.
		const urlInput = within(sheet).getByLabelText(/Zammad URL/);
		await user.clear(urlInput);
		await user.type(urlInput, 'https://other.example');
		await user.click(sheet.querySelector<HTMLButtonElement>('button[type="submit"]')!);
		expect(await within(sheet).findByText('Personal access token')).toBeTruthy();

		// Open sync log sheet.
		await user.click(within(sheet).getByRole('button', { name: 'Sync log' }));
		const logSheet = await screen.findByRole('dialog', { name: 'Sync log for Fernhill Zammad' });
		expect(await within(logSheet).findByText('update_ticket')).toBeTruthy();
		expect(within(logSheet).getByText('#42 → #101')).toBeTruthy();
	});
});
