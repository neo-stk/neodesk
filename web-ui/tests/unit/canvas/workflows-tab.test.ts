import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { WorkflowEditor } from '#lib/canvas/workflow-editor.svelte.ts';
import { executeWorkflow, saveWorkflow } from '#lib/api/fleet.ts';
import WorkflowsTab from '../../../src/routes/(console)/fleet/WorkflowsTab.svelte';

vi.mock('#lib/api/fleet.ts', () => ({
	listWorkflows: async () => [],
	saveWorkflow: vi.fn(),
	executeWorkflow: vi.fn()
}));
vi.mock('#lib/ui/dialogs.svelte.ts', () => ({ prompt: async () => 'First', confirm: async () => true }));
vi.mock('#lib/state/session.svelte.ts', () => ({ canWrite: () => true, can: () => true }));
afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

beforeEach(() => {
	vi.stubGlobal(
		'ResizeObserver',
		class {
			observe() {}
			unobserve() {}
			disconnect() {}
		}
	);
});

test('a workflow that started only partly says what went wrong, and shows what started', async () => {
	vi.mocked(executeWorkflow).mockResolvedValueOnce({
		output: 'Task #7 queued on 3 devices',
		problems: ['Could not make the task "B"']
	});
	const editor = new WorkflowEditor();
	editor.reset('Start');
	const say = vi.spyOn(editor, 'say');
	render(WorkflowsTab, { editor, ready: true, unavailable: false, noticeId: 'notice' });
	await fireEvent.click(screen.getByRole('button', { name: 'fleet.execute' }));
	await screen.findByText(/Task #7 queued on 3 devices/);
	expect(say).toHaveBeenLastCalledWith(expect.stringContaining('fleet.run_failed'), 'error');
});

test('a pending save protects the canvas even after switching Fleet tabs', async () => {
	let resolveSave!: (id: string) => void;
	const saved = new Promise<string>((r) => {
		resolveSave = r;
	});
	vi.mocked(saveWorkflow).mockReturnValueOnce(saved);
	const editor = new WorkflowEditor();
	const props = { editor, ready: true, unavailable: false, noticeId: 'notice' };
	const first = render(WorkflowsTab, props);
	await fireEvent.click(screen.getByRole('button', { name: 'fleet.save' }));
	await waitFor(() => expect(saveWorkflow).toHaveBeenCalledOnce());
	first.unmount();
	render(WorkflowsTab, props);
	expect(screen.getByRole('button', { name: 'fleet.new_workflow' })).toBeDisabled();
	expect(screen.getByRole('combobox', { name: 'fleet.workflow_label' })).toBeDisabled();
	expect(screen.getByRole('button', { name: 'fleet.save' })).toBeDisabled();
	resolveSave('a');
	await waitFor(() => expect(screen.getByRole('button', { name: 'fleet.new_workflow' })).toBeEnabled());
	expect(editor.id).toBe('a');
});
