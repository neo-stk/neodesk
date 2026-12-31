import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, expect, test, vi } from 'vitest';
import type { Connection } from '#lib/api/wazuh.ts';

const api = vi.hoisted(() => ({
	createConnection: vi.fn(),
	getAgentCoverage: vi.fn(async () => ({ has_agent_data: true })),
	getConnection: vi.fn(),
	setupConnection: vi.fn(),
	updateConnection: vi.fn()
}));
vi.mock('#lib/api/wazuh.ts', () => api);

const { default: ConnectionFormSheet } =
	await import('../../../src/lib/integrations/wazuh/ConnectionFormSheet.svelte');
const { dialogRequests } = await import('#lib/ui/dialogs.svelte.ts');

afterEach(() => cleanup());

const connection = {
	id: 'one',
	name: 'Main',
	scope: 'server',
	org_id: null,
	api_url: 'https://wazuh.example:55000',
	api_user: 'neodesk',
	indexer_url: '',
	indexer_user: '',
	dashboard_url: '',
	ca_certs: '',
	whole_manager: false,
	request_budget_count: 30,
	// NeoDesk made the login: a new address needs no new password
	setup_objects: { api: { user: { name: 'neodesk' } } }
} as unknown as Connection;

test('closing the question about a changed address saves nothing and is no error', async () => {
	const onopen = vi.fn();
	const onchange = vi.fn();
	render(ConnectionFormSheet, {
		original: connection,
		organizations: [],
		serverWide: true,
		onclose: vi.fn(),
		onopen,
		onchange
	});
	const user = userEvent.setup();
	const address = screen.getByDisplayValue('https://wazuh.example:55000');
	await user.clear(address);
	await user.type(address, 'https://other.example:55000');
	const save = document.querySelector<HTMLButtonElement>('button[type="submit"]')!;
	await user.click(save);
	await vi.waitFor(() => expect(dialogRequests.items.at(-1)?.kind).toBe('confirm'));
	const ask = dialogRequests.items.at(-1);
	if (ask?.kind === 'confirm') ask.settle(false);
	await vi.waitFor(() => expect(save).not.toHaveAttribute('aria-busy', 'true'));
	expect(api.updateConnection).not.toHaveBeenCalled();
	expect(onopen).not.toHaveBeenCalled();
	expect(onchange).not.toHaveBeenCalled();
	expect(document.body).not.toHaveTextContent(/ui_form\.|Could not save|cancelled/);
	expect(address).toHaveValue('https://other.example:55000');
});
