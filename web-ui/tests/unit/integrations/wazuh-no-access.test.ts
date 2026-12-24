/** An account that may not open the Wazuh pages gets the page every other page shows (#1321) */
import { cleanup, render, screen } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import Agents from '../../../src/routes/(console)/settings/wazuh/+page.svelte';
import Alerts from '../../../src/routes/(console)/settings/wazuh/alerts/+page.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p, base: '' }));

beforeEach(() => {
	vi.stubGlobal('fetch', async () => new Response('{}', { status: 403 }));
	session.permissions = [];
	session.user = { id: 5, username: 'op', role: 'operator', preferred_language: null, avatar_version: null };
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.user = null;
});

test.each([
	['agents', Agents],
	['alerts', Alerts]
])('the %s page refuses with a heading', (_, Page) => {
	render(Page);
	expect(screen.getByRole('heading', { name: 'errors.forbidden_title' })).toBeTruthy();
});
