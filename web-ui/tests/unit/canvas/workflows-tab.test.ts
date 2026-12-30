import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, expect, test, vi } from 'vitest';
import { WorkflowEditor } from '#lib/canvas/workflow-editor.svelte.ts';
import { saveWorkflow } from '#lib/api/fleet.ts';
import WorkflowsTab from '../../../src/routes/(console)/fleet/WorkflowsTab.svelte';

vi.mock('#lib/api/fleet.ts', () => ({ listWorkflows: async () => [], saveWorkflow: vi.fn() }));
vi.mock('#lib/ui/dialogs.svelte.ts', () => ({ prompt: async () => 'First' }));
vi.mock('#lib/state/session.svelte.ts', () => ({ canWrite: () => true, can: () => true }));
afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

test('a pending save protects the canvas even after switching Fleet tabs', async () => {
	vi.stubGlobal(
		'ResizeObserver',
		class {
			observe() {}
			unobserve() {}
			disconnect() {}
		}
	);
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
