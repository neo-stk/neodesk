// @vitest-environment node
/**
 * The recording tap (src/lib/remote/recording/tap.ts): nothing records
 * without a provider, a provider's tap gets every call, and a failing tap
 * never throws into the session.
 */
import { afterEach, describe, expect, test, vi } from 'vitest';
import {
	requireRecording,
	sessionTap,
	setRecordingProvider,
	type SessionTap,
	type TapSession
} from '../../../src/lib/remote/recording/tap.ts';

const SESSION: TapSession = { kind: 'terminal', deviceId: '123456789', sessionId: '42' };

afterEach(() => setRecordingProvider(null));

describe('without a provider', () => {
	test('nothing records and every session may start', async () => {
		expect(sessionTap(SESSION)).toBeNull();
		await expect(requireRecording(SESSION)).resolves.toBeUndefined();
	});
});

describe('with a provider', () => {
	test('the tap gets the bytes, the size and the end', () => {
		const calls: string[] = [];
		const tap: SessionTap = {
			output: (b) => calls.push('out ' + new TextDecoder().decode(b)),
			input: (b) => calls.push('in ' + new TextDecoder().decode(b)),
			resize: (c, r) => calls.push(`size ${c}x${r}`),
			end: (reason) => calls.push('end ' + reason)
		};
		const seen: TapSession[] = [];
		setRecordingProvider({
			tap: (s) => (seen.push(s), tap),
			require: async () => {}
		});
		const t = sessionTap(SESSION);
		expect(t).not.toBeNull();
		t!.resize(80, 24);
		t!.output(new TextEncoder().encode('$ '));
		t!.input(new TextEncoder().encode('ls\r'));
		t!.end('closed');
		t!.output(new TextEncoder().encode('late'));
		expect(seen).toEqual([SESSION]);
		expect(calls).toEqual(['size 80x24', 'out $ ', 'in ls\r', 'end closed']);
	});

	test('a failing tap never throws into the session', () => {
		const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
		setRecordingProvider({
			tap: () => ({
				output: () => {
					throw new Error('disk');
				},
				input: () => {},
				resize: () => {},
				end: () => {}
			}),
			require: async () => {}
		});
		const t = sessionTap(SESSION)!;
		expect(() => t.output(new Uint8Array([1]))).not.toThrow();
		expect(warn).toHaveBeenCalled();
		warn.mockRestore();
	});

	test('a provider that throws gives no tap', () => {
		const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
		setRecordingProvider({
			tap: () => {
				throw new Error('boom');
			},
			require: async () => {}
		});
		expect(sessionTap(SESSION)).toBeNull();
		warn.mockRestore();
	});
});
