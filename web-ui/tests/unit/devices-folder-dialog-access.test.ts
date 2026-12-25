import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { beforeEach, expect, test, vi } from 'vitest';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
const updateFolder = vi.fn(async () => ({}));
vi.mock('#lib/api/devices.ts', async (orig) => ({
	...(await orig<typeof import('../../src/lib/api/devices.ts')>()),
	updateFolder
}));
vi.mock('#lib/api/users.ts', async (orig) => ({
	...(await orig<typeof import('../../src/lib/api/users.ts')>()),
	listUserGroups: vi.fn(async () => [])
}));
vi.mock('#lib/api/sites.ts', async (orig) => ({
	...(await orig<typeof import('../../src/lib/api/sites.ts')>()),
	listSites: vi.fn(async () => ({ sites: [] }))
}));
vi.mock('#lib/state/session.svelte.ts', async (orig) => ({
	...(await orig<typeof import('../../src/lib/state/session.svelte.ts')>()),
	can: () => true
}));

beforeEach(() => updateFolder.mockClear());

async function open(onsaved: () => void) {
	const FolderDialog = (await import('../../src/routes/(console)/devices/FolderDialog.svelte')).default;
	const folder = {
		id: 4,
		name: 'Lab',
		color: '#6366f1',
		icon: '',
		allowed_users: ['ann'],
		allowed_groups: ['g1']
	};
	render(FolderDialog, { folder, onclose: () => {}, onsaved });
}

test('a new colour goes out without the access lists', async () => {
	const onsaved = vi.fn();
	await open(onsaved);
	await fireEvent.click(screen.getAllByRole('radio')[1]!);
	await fireEvent.click(screen.getByRole('button', { name: 'actions.save' }));
	await waitFor(() => expect(onsaved).toHaveBeenCalled());
	expect(updateFolder).toHaveBeenCalledWith(4, { name: 'Lab', color: '#22c55e' });
});

test('a changed list of accounts goes out, the groups stay', async () => {
	const onsaved = vi.fn();
	await open(onsaved);
	await fireEvent.input(screen.getByLabelText('devices.group_allowed_users'), { target: { value: '' } });
	await fireEvent.click(screen.getByRole('button', { name: 'actions.save' }));
	await waitFor(() => expect(onsaved).toHaveBeenCalled());
	expect(updateFolder).toHaveBeenCalledWith(4, { name: 'Lab', color: '#6366f1', allowed_users: '' });
});
