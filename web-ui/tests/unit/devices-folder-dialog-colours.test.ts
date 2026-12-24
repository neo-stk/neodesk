import { render, screen, within } from '@testing-library/svelte';
import { expect, test, vi } from 'vitest';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
vi.mock('#lib/api/users.ts', async (orig) => ({
	...(await orig<typeof import('../../src/lib/api/users.ts')>()),
	listUserGroups: vi.fn(async () => [])
}));

test("the folder dialog's colours have names for screen readers, not hex codes", async () => {
	const FolderDialog = (await import('../../src/routes/(console)/devices/FolderDialog.svelte')).default;
	render(FolderDialog, { folder: null, onclose: () => {}, onsaved: () => {} });
	const names = within((await screen.findAllByRole('radiogroup'))[0]!)
		.getAllByRole('radio')
		.map((r) => r.getAttribute('aria-label'));
	expect(new Set(names).size).toBe(8);
	for (const name of names) expect(name).toMatch(/^\w+\.\w+$/);
});
