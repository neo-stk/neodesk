/** The relay server sheet: saving keeps the bandwidth as stored and refuses a limit that is none. */
import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, expect, test, vi } from 'vitest';
import type { Relay } from '../../../src/lib/api/scaling.ts';

const saveRelay = vi.hoisted(() => vi.fn(async () => ({})));
vi.mock('#lib/api/scaling.ts', async (orig) => ({
	...(await orig<typeof import('#lib/api/scaling.ts')>()),
	saveRelay
}));

import RelaySheet from '../../../src/routes/(console)/scaling/RelaySheet.svelte';

afterEach(cleanup);

test('a bandwidth with decimals is saved as it is, an empty one is refused', async () => {
	const relay = {
		id: 'r1',
		name: 'Edge',
		address: 'relay.example.com:21117',
		location: '',
		max_sessions: 50,
		max_bandwidth_bps: 2_500_000
	} as Relay;
	const user = userEvent.setup();
	render(RelaySheet, { relay, onclose: () => {}, onsaved: () => {} });
	const save = screen.getByRole('button', { name: 'scaling.save' });
	await user.click(save);
	await vi.waitFor(() =>
		expect(saveRelay).toHaveBeenCalledWith('r1', expect.objectContaining({ max_bandwidth_bps: 2_500_000 }))
	);

	saveRelay.mockClear();
	await user.clear(screen.getByRole('spinbutton', { name: 'scaling.relay_max_bandwidth' }));
	await user.click(save);
	await screen.findByText('scaling.relay_bandwidth_invalid');
	expect(saveRelay).not.toHaveBeenCalled();
});
