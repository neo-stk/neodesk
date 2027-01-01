// @vitest-environment node
/**
 * A device without a desktop (NeoDesk Headless, A282) shows without a
 * screen: Terminal and Files stand where Connect is, in the panel's
 * actions, its footer and the row menu, for accounts with Open a shell on
 * devices; nobody gets Connect, the desktop apps or guest links for it.
 */
import { describe, expect, test, vi } from 'vitest';

const perms = vi.hoisted(() => ({ list: [] as string[] }));
vi.mock('#lib/state/session.svelte.ts', async (orig) => ({
	...(await orig<object>()),
	can: (p: string) => perms.list.includes(p)
}));

import { footerSlots, panelActions, type PanelDevice } from '../../src/lib/devices/panel-logic.ts';
import { deviceMenu } from '../../src/lib/devices/actions.svelte.ts';
import { isHeadless, typeLabel } from '../../src/lib/devices/model.ts';

const server = (over: Partial<PanelDevice> = {}): PanelDevice => ({
	id: '700100001',
	hostname: 'db-01',
	online: true,
	device_type: 'neodesk-headless',
	...over
});
const desktop = (): PanelDevice => server({ device_type: 'neodesk' });
const canOf = (list: string[]) => (p: string) => list.includes(p);

describe('a device without a desktop', () => {
	test('is told apart by its device type', () => {
		expect(isHeadless(server())).toBe(true);
		expect(isHeadless(desktop())).toBe(false);
		expect(typeLabel('neodesk-headless', (k) => k)).toBe('NeoDesk Headless');
	});

	test('Terminal and Files instead of Connect, with the shell permission only', () => {
		const admin = canOf(['device.view', 'device.connect', 'device.shell', 'device.edit', 'guest.create']);
		const a = panelActions(server(), admin);
		expect(a.connect).toEqual(['shell-terminal', 'shell-files']);
		expect(a.manage).toContain('shell-user');
		expect(panelActions(desktop(), admin).connect).toContain('connect-web');

		const operator = canOf(['device.view', 'device.connect', 'device.edit', 'guest.create']);
		expect(panelActions(server(), operator).connect).toEqual([]);
		expect(panelActions(server(), operator).manage).not.toContain('shell-user');
	});

	test('a managed Mac offers both beside Connect once its service says it opens them', () => {
		const admin = canOf(['device.view', 'device.connect', 'device.shell', 'device.edit']);
		const mac = (signed_out_shell: boolean, nobody_signed_in = false) =>
			({
				...desktop(),
				service_key: { approved: { fingerprint: 'AA', signed_out_shell, nobody_signed_in }, request: null }
			}) as PanelDevice;
		expect(panelActions(mac(true), admin).connect).toEqual(
			expect.arrayContaining(['connect-web', 'shell-terminal', 'shell-files'])
		);
		expect(panelActions(mac(true), admin).manage).toContain('shell-user');
		expect(panelActions(mac(false), admin).connect).not.toContain('shell-terminal');
		const operator = canOf(['device.view', 'device.connect', 'device.edit']);
		expect(panelActions(mac(true), operator).connect).not.toContain('shell-terminal');
		expect(panelActions(mac(true), operator).manage).not.toContain('shell-user');
		// Open a shell alone opens files without a desktop, and on a Mac while nobody is signed in
		const shellOnly = canOf(['device.view', 'device.shell']);
		expect(panelActions(mac(true), shellOnly).connect).toEqual(['shell-terminal']);
		expect(panelActions(mac(true, true), shellOnly).connect).toEqual(['shell-terminal', 'shell-files']);
		expect(panelActions(server(), shellOnly).connect).toEqual(['shell-terminal', 'shell-files']);
	});

	test('the footer opens a terminal for accounts with the shell permission', () => {
		expect(footerSlots(server(), canOf(['device.shell']))).toMatchObject({ connect: true, terminal: true });
		expect(footerSlots(server(), canOf(['device.connect']))).toMatchObject({ connect: false });
		expect(footerSlots(desktop(), canOf(['device.connect']))).toMatchObject({ connect: true });
		expect(footerSlots(desktop(), canOf(['device.connect'])).terminal).toBeFalsy();
	});

	test('the row menu offers Terminal and Files and no screen', () => {
		perms.list = ['device.view', 'device.connect', 'device.shell', 'guest.create'];
		const ids = deviceMenu(server())
			.flat()
			.map((e) => e.id);
		expect(ids).toEqual(expect.arrayContaining(['shell-terminal', 'shell-files']));
		for (const screen of ['web-remote', 'guest-access', 'connect-desktop', 'cdap-viewer'])
			expect(ids).not.toContain(screen);
		perms.list = ['device.view', 'device.connect'];
		const without = deviceMenu(server())
			.flat()
			.map((e) => e.id);
		expect(without).not.toContain('shell-terminal');
		expect(
			deviceMenu(desktop())
				.flat()
				.map((e) => e.id)
		).toContain('web-remote');
	});
});
