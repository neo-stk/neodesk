/**
 * Your account, API tokens: the list matches the Everyone's tokens box,
 * whichever answer comes in last.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, expect, test, vi } from 'vitest';
import { session, type User } from '../../../src/lib/state/session.svelte.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
const api = vi.hoisted(() => ({ answers: [] as ((names: string[]) => void)[] }));
vi.mock('#lib/api/apiTokens.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/apiTokens.ts')>()),
	listApiTokens: vi.fn(
		() =>
			new Promise((resolve) =>
				api.answers.push((names) =>
					resolve(
						names.map((name) => ({
							id: name,
							name,
							hint: '',
							username: 'ann',
							permissions: [],
							allow_list: [],
							scope: '',
							state: 'active',
							ends_with_it: {},
							let_in: [],
							accounts: []
						}))
					)
				)
			)
	)
}));

afterEach(() => {
	cleanup();
	session.user = null;
	session.isSuperAdmin = false;
});

test('a late answer for everyone does not replace the own tokens', async () => {
	session.user = { id: 1, username: 'ann', role: 'super_admin' } as User;
	session.isSuperAdmin = true;
	const Tokens = (await import('../../../src/lib/account/ApiTokens.svelte')).default;
	const user = userEvent.setup();
	render(Tokens);
	await vi.waitFor(() => expect(api.answers).toHaveLength(1));
	api.answers[0]!(['mine']);
	const box = await screen.findByRole('checkbox');
	await user.click(box);
	await user.click(box);
	await vi.waitFor(() => expect(api.answers).toHaveLength(3));
	api.answers[2]!(['mine']);
	api.answers[1]!(['somebody-else']);
	await new Promise((resolve) => setTimeout(resolve, 0));
	expect((await screen.findAllByText('mine')).length).toBeGreaterThan(0);
	expect(screen.queryByText('somebody-else')).toBeNull();
}, 30_000);
