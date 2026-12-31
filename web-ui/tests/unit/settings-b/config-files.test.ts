/**
 * Server › Configuration files in the one settings template (PATTERN.md
 * rules 7, 8 and 10): the page keeps the whole width, its group does not
 * repeat the page title, what Save file does is said once for the group,
 * and the restart is a separate action whose button has the name the
 * hint under the editor uses.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';

const pageState = vi.hoisted(() => ({ url: new URL('http://localhost/server/config-files'), state: {} }));
vi.mock('$app/state', () => ({ page: pageState }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({
	goto: vi.fn(),
	beforeNavigate: vi.fn(),
	pushState: vi.fn(),
	replaceState: vi.fn()
}));
vi.mock('#lib/api/settings-system.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/settings-system.ts')>()),
	listConfigFiles: vi.fn(async () => [
		{
			id: 'console-env-local',
			path: '/opt/neodesk/.env.local',
			exists: true,
			writable: true,
			can_create: true,
			requires_restart: 'console',
			size_bytes: 12,
			mtime: '2026-11-20T10:00:00Z'
		}
	]),
	readConfigFile: vi.fn(async () => ({
		path: '/opt/neodesk/.env.local',
		content: 'A=1\n',
		size_bytes: 4,
		mtime: '2026-11-20T10:00:00Z',
		requires_restart: 'console'
	}))
}));
vi.mock('#lib/api/restart.ts', () => ({ getPendingRestart: vi.fn(async () => null) }));

import Page from '../../../src/routes/(console)/server/config-files/+page.svelte';
import { listConfigFiles, readConfigFile } from '#lib/api/settings-system.ts';
import { session } from '../../../src/lib/state/session.svelte.ts';

beforeEach(() => {
	session.isSuperAdmin = true;
});

afterEach(() => {
	cleanup();
	session.isSuperAdmin = false;
});

test('the restart is a separate action named as the hint under the editor names it', async () => {
	const user = userEvent.setup();
	render(Page);
	await user.click(await screen.findByText('console-env-local'));
	const restart = await screen.findByRole('button', { name: 'Restart services…' });
	expect(restart.closest('#advanced-restart-zone')).not.toBeNull();
	expect(
		screen.getByRole('button', { name: 'settings.advanced_save' }).closest('#advanced-restart-zone')
	).toBeNull();
});

test('the file clicked last is shown, also when an earlier click answers later', async () => {
	const file = (id: string) => ({
		id,
		path: `/opt/neodesk/${id}`,
		exists: true,
		writable: true,
		can_create: false,
		requires_restart: 'console' as const,
		size_bytes: 4,
		mtime: '2026-11-20T10:00:00Z'
	});
	vi.mocked(listConfigFiles).mockResolvedValueOnce([file('slow'), file('quick')]);
	const answer: Record<string, () => void> = {};
	const read = (id: string) =>
		new Promise<Awaited<ReturnType<typeof readConfigFile>>>((resolve) => {
			answer[id] = () => resolve({ ...file(id), content: `${id}\n` });
		});
	vi.mocked(readConfigFile).mockImplementationOnce(read).mockImplementationOnce(read);
	const user = userEvent.setup();
	render(Page);
	await user.click(await screen.findByText('slow'));
	await user.click(screen.getByText('quick'));
	answer.quick!();
	const editor = await screen.findByLabelText('settings.advanced_tab.editor_label', { selector: 'textarea' });
	answer.slow!();
	await new Promise((resolve) => setTimeout(resolve));
	expect(editor).toHaveValue('quick\n');
});
