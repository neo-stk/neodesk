import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { beforeEach, expect, test, vi } from 'vitest';

const fence = {
	auto_isolate: false,
	per_hour_count: 5,
	per_source_hour_count: 2,
	actions_per_hour_count: 50,
	actions_per_source_hour_count: 10,
	ban_failed_signins: true,
	ban_file_mode: true,
	ban_minutes: 30
};
const setResponseFence = vi.fn();
vi.mock('#lib/api/automation.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/automation.ts')>()),
	getAutoResponses: vi.fn(async () => ({ fence, entries: [] })),
	setResponseFence
}));
vi.mock('#lib/state/session.svelte.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/state/session.svelte.ts')>()),
	can: () => true
}));
vi.mock('#lib/ui/dialogs.svelte.ts', async (orig) => ({
	...(await orig<typeof import('#lib/ui/dialogs.svelte.ts')>()),
	confirm: vi.fn(async () => true)
}));

beforeEach(() => setResponseFence.mockReset());

test.each([
	['auto_response.auto_isolate', false],
	['auto_response.ban_on', true]
])('%s shows the stored state again when it was not saved', async (label, stored) => {
	const ResponsesTab = (await import('../../../src/routes/(console)/automation/ResponsesTab.svelte')).default;
	render(ResponsesTab, { canEdit: true });
	const box = await screen.findByLabelText<HTMLInputElement>(label);
	expect(box.checked).toBe(stored);
	setResponseFence.mockRejectedValue(new Error('offline'));
	await fireEvent.click(box);
	await waitFor(() => expect(setResponseFence).toHaveBeenCalledOnce());
	await waitFor(() => expect(box.checked).toBe(stored));

	// Saved the next time, it stays
	setResponseFence.mockResolvedValue({ ...fence, auto_isolate: true, ban_failed_signins: false });
	await waitFor(() => expect(box.disabled).toBe(false));
	await fireEvent.click(box);
	await waitFor(() => expect(setResponseFence).toHaveBeenCalledTimes(2));
	await waitFor(() => expect(box.disabled).toBe(false));
	expect(box.checked).toBe(!stored);
});
