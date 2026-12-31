/**
 * The "Send alert" and "Send message" steps: their fields, the severity
 * that shows warning while unset, and the channels picked into the step's
 * config as ids joined with commas (a channel that is gone shows as
 * deleted and can be unticked). Without channels, an account that can't
 * open the integrations is told who can.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import WorkflowsTab from '../../../src/routes/(console)/fleet/WorkflowsTab.svelte';
import { WorkflowEditor } from '../../../src/lib/canvas/workflow-editor.svelte.ts';
import { session } from '../../../src/lib/state/session.svelte.ts';

let channelList: unknown[] = [];

beforeEach(() => {
	channelList = [
		{ id: 't1', name: 'Ops', kind: 'slack', enabled: true },
		{ id: 't2', name: 'Phone', kind: 'ntfy', enabled: true }
	];
	session.permissions = ['org.manage_devices', 'server.config'];
	vi.stubGlobal(
		'ResizeObserver',
		class {
			observe() {}
			unobserve() {}
			disconnect() {}
		}
	);
	vi.stubGlobal('fetch', async (input: string) => {
		const path = new URL(input, location.origin).pathname;
		const body =
			path === '/api/integrations/channels'
				? { success: true, data: { channels: channelList } }
				: { success: true };
		return new Response(JSON.stringify(body), {
			status: 200,
			headers: { 'Content-Type': 'application/json' }
		});
	});
});

afterEach(() => {
	cleanup();
	session.permissions = [];
	vi.unstubAllGlobals();
});

function open(type: string, config: Record<string, string>): WorkflowEditor {
	const editor = new WorkflowEditor();
	editor.load(
		{
			nodes: [
				{
					id: 'n1',
					type,
					category: type.startsWith('result') ? 'result' : 'action',
					label: 'Step',
					x: 0,
					y: 0,
					config
				}
			],
			connections: []
		},
		'w1'
	);
	editor.selectedNode = 'n1';
	render(WorkflowsTab, { ready: false, unavailable: false, noticeId: 'notice', editor });
	return editor;
}

describe('step form', () => {
	test('the severity shows warning while unset and is stored when chosen', async () => {
		const user = userEvent.setup();
		const editor = open('result_alert', {});
		const severity = screen.getByLabelText('Severity');
		expect(severity).toHaveValue('warning');
		expect([...(severity as HTMLSelectElement).options].map((o) => o.value)).toEqual([
			'info',
			'warning',
			'critical'
		]);
		await user.selectOptions(severity, 'critical');
		expect(editor.doc.nodes[0]?.config.severity).toBe('critical');
	});

	test('ticked channels go into the config as ids joined with commas; a gone one can be unticked', async () => {
		const user = userEvent.setup();
		const editor = open('result_alert', { channels: 't1,gone', channel: 'email' });
		expect(await screen.findByRole('checkbox', { name: 'Ops' })).toBeChecked();
		const gone = screen.getByRole('checkbox', { name: 'channels.pick.deleted' });
		expect(gone).toBeChecked();
		expect(screen.getByText('channels.flow.alert_hint')).toBeTruthy();
		await user.click(screen.getByRole('checkbox', { name: 'Phone' }));
		expect(editor.doc.nodes[0]?.config.channels).toBe('t1,gone,t2');
		await user.click(screen.getByRole('checkbox', { name: 'channels.pick.deleted' }));
		expect(editor.doc.nodes[0]?.config.channels).toBe('t1,t2');
		await user.click(screen.getByRole('checkbox', { name: 'Ops' }));
		await user.click(screen.getByRole('checkbox', { name: 'Phone' }));
		expect(editor.doc.nodes[0]?.config.channels).toBe('');
		// The old field stays in the config, the server ignores it
		expect(editor.doc.nodes[0]?.config.channel).toBe('email');
	});

	test('without channels, an account without server settings is told who can set one up', async () => {
		channelList = [];
		session.permissions = ['org.manage_devices'];
		open('action_message', {});
		expect(await screen.findByText(/channels\.pick\.set_up_admin/)).toBeTruthy();
		expect(screen.queryByRole('link', { name: 'channels.pick.set_up' })).toBeNull();
	});
});
