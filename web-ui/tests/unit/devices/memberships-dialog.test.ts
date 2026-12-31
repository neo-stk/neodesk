import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, expect, test, vi } from 'vitest';
import MembershipsDialog from '../../../src/lib/devices/dialogs/MembershipsDialog.svelte';

afterEach(cleanup);

test('choosing another manual group replaces the previous one and unticking clears it', async () => {
	const save = vi.fn(async () => {});
	const settle = vi.fn();
	render(MembershipsDialog, {
		device: { id: 'D1', hostname: 'lab-pc' },
		load: async () => ({
			manual: [
				{ guid: 'g1', name: 'Office' },
				{ guid: 'g2', name: 'Warehouse' }
			],
			dynamic: [],
			selected: ['g1']
		}),
		save,
		settle
	});

	const office = (await screen.findByLabelText('Office')) as HTMLInputElement;
	const warehouse = screen.getByLabelText('Warehouse') as HTMLInputElement;
	expect(office.checked).toBe(true);
	expect(warehouse.checked).toBe(false);

	await fireEvent.click(warehouse);
	expect(warehouse.checked).toBe(true);
	expect(office.checked).toBe(false);

	await fireEvent.click(screen.getByRole('button', { name: 'actions.save' }));
	await waitFor(() => expect(save).toHaveBeenCalledWith(['g2']));
	expect(settle).toHaveBeenCalledWith(true);
});

test('unticking the selected manual group saves an empty list', async () => {
	const save = vi.fn(async () => {});
	const settle = vi.fn();
	render(MembershipsDialog, {
		device: { id: 'D1', hostname: 'lab-pc' },
		load: async () => ({
			manual: [
				{ guid: 'g1', name: 'Office' },
				{ guid: 'g2', name: 'Warehouse' }
			],
			dynamic: [],
			selected: ['g1']
		}),
		save,
		settle
	});

	const office = (await screen.findByLabelText('Office')) as HTMLInputElement;
	await fireEvent.click(office);
	expect(office.checked).toBe(false);

	await fireEvent.click(screen.getByRole('button', { name: 'actions.save' }));
	await waitFor(() => expect(save).toHaveBeenCalledWith([]));
});
