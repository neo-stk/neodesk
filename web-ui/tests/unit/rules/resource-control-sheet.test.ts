import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import type { RulesRead } from '#lib/api/resourceControl.ts';

const getDeviceRules = vi.fn();
const saveDeviceRules = vi.fn();

vi.mock('#lib/api/resourceControl.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/resourceControl.ts')>()),
	getDeviceRules,
	saveDeviceRules
}));
vi.mock('#lib/state/session.svelte.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/state/session.svelte.ts')>()),
	canWrite: () => true
}));

beforeEach(() => {
	getDeviceRules.mockReset();
	saveDeviceRules.mockReset();
});
afterEach(cleanup);

const device = {
	id: 'D1',
	hostname: 'lab-pc',
	platform: 'Windows',
	online: false,
	status: 'offline',
	device_type: 'desktop',
	resources: null,
	has_override: true,
	reports: {}
};

test('saving a device rule reloads reports and clears the old compliance report', async () => {
	const initial: RulesRead = {
		rules: { monitors: { brightness_percent: 80 } },
		sources: { monitors: 'device' },
		reports: {
			monitors: {
				state: 'compliant',
				detail: 'brightness 80'
			}
		}
	};
	const refreshed: RulesRead = {
		rules: { monitors: { brightness_percent: 60 } },
		sources: { monitors: 'device' },
		reports: {}
	};
	getDeviceRules.mockResolvedValueOnce(initial).mockResolvedValueOnce(refreshed);
	saveDeviceRules.mockResolvedValueOnce({});

	const RulesSheet = (await import('../../../src/routes/(console)/resource-control/RulesSheet.svelte'))
		.default;
	render(RulesSheet, { device, onclose: () => {} });

	expect(await screen.findByText(/brightness 80/)).toBeTruthy();
	const brightness = screen.getByLabelText('resource_control.monitors_brightness_label');
	await fireEvent.input(brightness, { target: { value: '60' } });
	await fireEvent.click(screen.getByRole('button', { name: 'Save rules' }));

	await waitFor(() => expect(getDeviceRules).toHaveBeenCalledTimes(2));
	expect(screen.queryByText(/brightness 80/)).toBeNull();
});

test('partial save keeps unsaved edits for the failed category while reloading saved ones', async () => {
	const initial: RulesRead = {
		rules: null,
		sources: {},
		reports: {}
	};
	const refreshed: RulesRead = {
		rules: { monitors: { brightness_percent: 70 } },
		sources: { monitors: 'device' },
		reports: {}
	};
	getDeviceRules.mockResolvedValueOnce(initial).mockResolvedValueOnce(refreshed);
	saveDeviceRules.mockImplementation(async (_id: string, cat: string) => {
		if (cat === 'disks') throw new Error('disk full');
		return {};
	});

	const RulesSheet = (await import('../../../src/routes/(console)/resource-control/RulesSheet.svelte'))
		.default;
	render(RulesSheet, { device: { ...device, has_override: false }, onclose: () => {} });

	expect(await screen.findByText('resource_control.editor_none')).toBeTruthy();
	await fireEvent.input(screen.getByLabelText('resource_control.monitors_brightness_label'), {
		target: { value: '70' }
	});
	await fireEvent.click(screen.getByLabelText('resource_control.disks_readonly_label'));
	await fireEvent.click(screen.getByRole('button', { name: 'Save rules' }));

	await waitFor(() => expect(getDeviceRules).toHaveBeenCalledTimes(2));
	expect(screen.queryByText('resource_control.editor_none')).toBeNull();
	expect(screen.getByLabelText('resource_control.monitors_brightness_label')).toHaveValue('70');
	expect(screen.getByLabelText('resource_control.disks_readonly_label')).toBeChecked();
});
