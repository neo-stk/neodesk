/**
 * Server › Recordings, the storage: a limit that is not right is marked at
 * its field and not sent, and the unsaved changes have the settings' names.
 */
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { serve } from './serve.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(), beforeNavigate: vi.fn(), replaceState: vi.fn() }));

import RecordingsTab from '../../../src/lib/settings/tabs/RecordingsTab.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';

const STORAGE = '/api/recordings/storage';

beforeEach(() => {
	session.permissions = ['server.config'];
});
afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.permissions = [];
});

test('a limit that is not right is marked, and the changes have names', async () => {
	const server = serve({
		[`GET ${STORAGE}`]: {
			settings: { storage: 's3', s3: { path_style: true }, encrypt: true, cap_bytes: 0, warn_percent: 90 },
			usage: {}
		}
	});
	const user = userEvent.setup();
	render(RecordingsTab);
	const warn = await screen.findByRole('spinbutton', { name: 'Warn at' });
	await fireEvent.input(warn, { target: { value: '100' } });
	await user.click(screen.getByRole('checkbox', { name: 'Bucket in the path' }));
	expect(document.body).not.toHaveTextContent('pathStyle');
	await user.click(screen.getByRole('button', { name: /^Save/ }));
	expect(await screen.findByText('Enter a whole number from 1 to 99.')).toBeVisible();
	expect(warn).toHaveAttribute('aria-invalid', 'true');
	expect(warn).toHaveFocus();
	expect(server.calls.filter((c) => c.method !== 'GET')).toEqual([]);
});
