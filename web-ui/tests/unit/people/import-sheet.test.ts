/**
 * Import users: Import only sends a file that was read. A file that is
 * refused takes the one chosen before it away.
 */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, expect, test, vi } from 'vitest';
import { LIMITS } from '../../../src/lib/limits.ts';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
vi.mock('#lib/api/users.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/users.ts')>()),
	previewImport: vi.fn(async () => ({
		rows: [{ line: 2, username: 'ann', email: '', role: 'viewer', problems: [] }],
		ready: 1,
		ignored_columns: [],
		mail_ready: false
	}))
}));

afterEach(cleanup);

test('a file that is too large takes the file before it away', async () => {
	const Sheet = (await import('../../../src/routes/(console)/users/ImportSheet.svelte')).default;
	render(Sheet, { mailReady: false, onclose: () => {}, ondone: () => {} });
	const picker = document.querySelector<HTMLInputElement>('.import-file input')!;
	const run = () => document.querySelector<HTMLButtonElement>('.import-run')!;
	const choose = (file: File) => {
		Object.defineProperty(picker, 'files', { value: [file], writable: true, configurable: true });
		return fireEvent.change(picker);
	};
	await choose(new File(['username\nann'], 'good.csv', { type: 'text/csv' }));
	await waitFor(() => expect(run()).toBeEnabled());
	await choose(new File(['x'.repeat(LIMITS.usersImportBytes + 1)], 'large.csv', { type: 'text/csv' }));
	expect(await screen.findByText('users.import_too_large')).toBeVisible();
	expect(run()).toBeDisabled();
	expect(screen.queryByText('ann')).toBeNull();
}, 30_000);
