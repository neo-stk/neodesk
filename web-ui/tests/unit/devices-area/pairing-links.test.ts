/**
 * Links to the pairing codes on Add computers itself: from another tab they open
 * Pairing codes, with ?pair=1 also Pair with code, as opening the address does.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import { afterEach, expect, test, vi } from 'vitest';

vi.mock('$app/paths', () => ({ resolve: (p: string) => p, asset: (p: string) => '/' + p }));
vi.mock('$app/state', () => import('./page-address.svelte.ts'));
vi.mock('$app/navigation', async () => {
	const { page } = await import('./page-address.svelte.ts');
	return { goto: vi.fn(), pushState: vi.fn(), replaceState: (url: URL) => (page.url = url) };
});

import Page from '../../../src/routes/(console)/devices/add/+page.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';
import { page } from './page-address.svelte.ts';

const at = (search: string) => (page.url = new URL('http://localhost/devices/add' + search));

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

test.each([
	['?tab=pairing&pair=1', true],
	['?tab=tokens&pair=1', true],
	['?tab=pairing', false]
])('%s from another tab opens the pairing codes', async (link, dialog) => {
	vi.stubGlobal('fetch', async () => Response.json({ success: true, data: [] }));
	session.isSuperAdmin = false;
	session.permissions = ['enrollment.manage', 'enrollment.approve'];
	session.user = { id: 1, username: 'demo', role: 'admin', preferred_language: null, avatar_version: null };
	at('?tab=companion');
	const { container } = render(Page);
	const shown = () => container.querySelector('.devices-add-page')?.getAttribute('data-tab');
	expect(shown()).toBe('companion');

	at(link);
	await vi.waitFor(() => expect(shown()).toBe('tokens'));
	expect(screen.getByRole('button', { name: 'devices_add.tab_pairing' })).toHaveAttribute(
		'aria-pressed',
		'true'
	);
	if (dialog) expect(await screen.findByRole('dialog')).toBeInTheDocument();
	else expect(screen.queryByRole('dialog')).toBeNull();
	expect(page.url.search).toBe('?tab=tokens');
});
