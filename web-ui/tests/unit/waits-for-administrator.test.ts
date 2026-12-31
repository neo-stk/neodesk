/**
 * A Companion that waits for an administrator of its computer: the device page
 * says that in place of who may connect without asking, and so does the sheet
 * where the rule is set.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import { afterEach, expect, test, vi } from 'vitest';

const answer = vi.hoisted(() => ({ waits: false }));

const policy = () => ({
	org_id: 'o1',
	org_mode: 'unattended',
	org_operators: [],
	waits_for_administrator: answer.waits
});

vi.mock('../../src/lib/api/devices.ts', async (original) => ({
	...(await original<object>()),
	getAccessPolicy: async () => policy()
}));

import AccessPolicySheet from '../../src/lib/devices/dialogs/AccessPolicySheet.svelte';
import UnattendedAccess from '../../src/lib/devices/panel/UnattendedAccess.svelte';

afterEach(cleanup);

const device = { id: '900100020', device_type: 'neodesk-support' } as never;
const WAITS = 'devices.waits_for_administrator';
const ALWAYS = 'devices.unattended_line_always';

test('the device page says it in place of who connects without asking', async () => {
	answer.waits = true;
	render(UnattendedAccess, { device });
	expect(await screen.findByText(WAITS)).toBeTruthy();
	expect(screen.queryByText(ALWAYS)).toBeNull();
	cleanup();
	answer.waits = false;
	render(UnattendedAccess, { device });
	expect(await screen.findByText(ALWAYS)).toBeTruthy();
	expect(screen.queryByText(WAITS)).toBeNull();
});

test('the access policy sheet says it above the rule', async () => {
	answer.waits = true;
	render(AccessPolicySheet, {
		device,
		load: async () => policy() as never,
		save: async () => {},
		settle: () => {}
	});
	expect(await screen.findByText(WAITS)).toBeTruthy();
});
