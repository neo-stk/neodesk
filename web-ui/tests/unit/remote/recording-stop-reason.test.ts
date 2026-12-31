// @vitest-environment node
import { describe, expect, test } from 'vitest';
import { rdEndReason } from '#lib/remote/states.ts';

// The NeoDesk app ends a session that must be recorded when the server
// stops taking its recording, with the server's refusal as the close
// reason. The viewer says the recording stopped, not only that the
// session was ended on the device (#663).
describe('a session the device ended because its recording stopped', () => {
	const refusal =
		"The server can't write to the recording storage. Check the storage in Settings, Device defaults, Recording.";

	test('the RustDesk path names the recording', () => {
		const meta = { source: 'peer', peerReason: refusal };
		expect(rdEndReason(meta, { everStreamed: true, awaitingConsent: false })).toBe('recording_failed');
		expect(
			rdEndReason(
				{ source: 'peer', peerReason: 'Closed manually by the peer' },
				{ everStreamed: true, awaitingConsent: false }
			)
		).toBe('peer');
	});
});
