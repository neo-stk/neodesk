/** A list that can't be read says why and can be read again; it never looks like an empty one */
import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, expect, test, vi } from 'vitest';

vi.mock('$app/paths', () => ({ resolve: (p: string) => p, asset: (p: string) => '/' + p }));

import CannedReplies from '../../src/lib/chat/CannedReplies.svelte';
import ScopeFields from '../../src/lib/integrations/ScopeFields.svelte';
import { IntegrationTargets } from '../../src/lib/integrations/targets.svelte.ts';

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

const down = () => Response.json({ success: false, error: 'The database is busy' }, { status: 503 });

test('canned replies: the reason instead of "no canned replies", and Try again', async () => {
	let up = false;
	vi.stubGlobal('fetch', async () =>
		up
			? Response.json({
					success: true,
					replies: [{ id: 1, title: 'Greeting', body: 'Hello', owner_id: 0 }],
					may_manage_shared: true
				})
			: down()
	);
	render(CannedReplies, { onclose: vi.fn() });
	expect(await screen.findByText('The database is busy')).toBeInTheDocument();
	expect(screen.queryByText('chat.no_canned_long')).toBeNull();
	up = true;
	await userEvent.click(screen.getByRole('button', { name: /try again|retry/i }));
	expect(await screen.findByText('Greeting')).toBeInTheDocument();
	expect(screen.queryByText('The database is busy')).toBeNull();
});

test('scopes of webhooks and channels: one failed list is named, the other one is there', async () => {
	vi.stubGlobal('fetch', async (input: string) =>
		new URL(input, location.origin).pathname.includes('group')
			? down()
			: Response.json({ success: true, organizations: [{ id: 'o1', name: 'Fernhill' }] })
	);
	const targets = new IntegrationTargets();
	await targets.loadScopes();
	expect(targets.orgs).toEqual([{ id: 'o1', name: 'Fernhill' }]);
	expect(targets.scopeErrors).toEqual({ organization: '', device_group: 'The database is busy' });

	const onretry = vi.fn();
	render(ScopeFields, {
		idPrefix: 'webhook',
		scopeType: 'device_group',
		scopeId: '7',
		orgs: targets.orgs,
		groups: targets.groups,
		listErrors: targets.scopeErrors,
		onretry
	});
	expect(screen.getByText('The database is busy')).toBeInTheDocument();
	await userEvent.click(screen.getByRole('button', { name: /try again|retry/i }));
	expect(onretry).toHaveBeenCalledOnce();
});
