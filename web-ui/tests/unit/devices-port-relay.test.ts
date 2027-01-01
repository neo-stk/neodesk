/**
 * The port relay sheet (src/lib/devices/dialogs/PortRelaySheet.svelte): a
 * try that was still waiting for its address when the sheet closed or a
 * newer try started opens no connection.
 */
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';

const relay = vi.hoisted(() => ({ answers: [] as ((relay: { url: string; asks: boolean }) => void)[] }));
vi.mock('../../src/lib/api/mesh.ts', async (orig) => ({
	...(await orig<typeof import('../../src/lib/api/mesh.ts')>()),
	meshRelay: () => new Promise((done) => relay.answers.push(done))
}));

const PortRelaySheet = (await import('../../src/lib/devices/dialogs/PortRelaySheet.svelte')).default;

let opened: string[] = [];
beforeEach(() => {
	opened = [];
	relay.answers = [];
	vi.stubGlobal(
		'WebSocket',
		class {
			constructor(url: string) {
				opened.push(url);
			}
			close() {}
		}
	);
});
afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

const show = () => render(PortRelaySheet, { device: { id: 'PC1' } as never, udp: false, settle: () => {} });
const connect = () => userEvent.click(screen.getByRole('button', { name: 'mesh.port_connect' }));
const settled = () => new Promise((r) => setTimeout(r, 0));

test('Connect pressed twice opens one connection, the newer one', async () => {
	show();
	await connect();
	await connect();
	relay.answers[1]!({ url: 'ws://second', asks: false });
	relay.answers[0]!({ url: 'ws://first', asks: false });
	await settled();
	expect(opened).toEqual(['ws://second']);
});

test('a sheet closed before the address came opens none', async () => {
	const { unmount } = show();
	await connect();
	unmount();
	relay.answers[0]!({ url: 'ws://late', asks: false });
	await settled();
	expect(opened).toEqual([]);
});
