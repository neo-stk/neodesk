import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { expect, test, vi } from 'vitest';

const stored = { console_user: 'ops', reported_user: 'root', signed_out: null };
const getShell = vi.fn();
const setShellUser = vi.fn(async () => stored);
vi.mock('#lib/api/shell.ts', () => ({ getShell, setShellUser }));

test('the shell user can be saved only once the stored one is there', async () => {
	getShell.mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce(stored);
	const ShellUserDialog = (await import('../../src/lib/devices/dialogs/ShellUserDialog.svelte')).default;
	const settle = vi.fn();
	render(ShellUserDialog, { device: { id: 'D1' }, settle });
	const save = screen.getByRole<HTMLButtonElement>('button', { name: 'Save' });
	const field = screen.getByRole<HTMLInputElement>('textbox');
	expect(save.disabled).toBe(true);
	// Focus starts in the field, so it can't be off while the name loads
	expect(field.readOnly).toBe(true);
	expect(document.activeElement).toBe(field);
	await fireEvent.submit(document.querySelector('form')!);

	// The read failed: it can be tried again, and nothing is saved before
	const again = await waitFor(() =>
		screen.getAllByRole('button').find((b) => b.closest('[role="alert"], form'))
	);
	expect(save.disabled).toBe(true);
	await fireEvent.click(again!);
	await waitFor(() => expect(field.value).toBe('ops'));
	expect(field.readOnly).toBe(false);
	expect(setShellUser).not.toHaveBeenCalled();

	await fireEvent.click(save);
	await waitFor(() => expect(settle).toHaveBeenCalledWith(true));
	expect(setShellUser).toHaveBeenCalledWith('D1', 'ops');
});
