import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import type { DeviceField } from '#lib/api/deviceFields.ts';
import type { PanelData } from '#lib/devices/panel-data.svelte.ts';
import type { PanelDevice } from '#lib/devices/panel-logic.ts';

const setDeviceFields = vi.hoisted(() => vi.fn());

vi.mock('#lib/api/deviceFields.ts', async (orig) => ({
	...(await orig<typeof import('../../src/lib/api/deviceFields.ts')>()),
	setDeviceFields
}));

import { deviceChanges } from '../../src/lib/devices/actions.svelte.ts';
import FieldsTab from '../../src/lib/devices/panel/FieldsTab.svelte';

beforeEach(() => setDeviceFields.mockReset());
afterEach(cleanup);

test('saving device fields notifies the device list so visible values refresh', async () => {
	const initialField: DeviceField = {
		id: 1,
		org_id: '',
		key: 'asset_tag',
		label: 'Asset tag',
		help: '',
		type: 'text',
		choices: [],
		default: null,
		required: false,
		restricted: false,
		personal: false,
		multiple: false,
		position: 0,
		kept_by: '',
		can_manage: false,
		value: 'OLD-1',
		stored: true,
		updated_at: 0,
		can_edit: true
	};
	const updatedField: DeviceField = { ...initialField, value: 'NEW-2' };
	setDeviceFields.mockResolvedValueOnce([updatedField]);

	let currentFields: DeviceField[] = [initialField];
	const data = {
		get fields() {
			return { state: 'ready' as const, value: currentFields, error: '' };
		},
		loadFields: vi.fn(),
		setFields: vi.fn((next: DeviceField[]) => {
			currentFields = next;
		})
	} as unknown as PanelData;
	const device = { id: 'D-42', soft_deleted: false } as unknown as PanelDevice;

	const revBefore = deviceChanges.revision;
	render(FieldsTab, { device, data });

	await fireEvent.click(screen.getByRole('button', { name: 'Change values' }));
	const input = screen.getByLabelText('Asset tag');
	await fireEvent.input(input, { target: { value: 'NEW-2' } });
	await fireEvent.click(screen.getByRole('button', { name: 'actions.save' }));

	await waitFor(() => expect(setDeviceFields).toHaveBeenCalledWith('D-42', { asset_tag: 'NEW-2' }));
	expect(deviceChanges.revision).toBeGreaterThan(revBefore);
});
