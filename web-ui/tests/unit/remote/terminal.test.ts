// @vitest-environment node
/**
 * The viewer's terminal session (A282): the widget's connect function over
 * a terminal connection. It opens a terminal of the widget's size once the
 * device let it in, writes the output, sends typing and resizes, and
 * words the device's refusals. viewerTerminal records it through part 4's
 * recordedConnect: every byte goes to the tap, and it doesn't start when
 * recording must and can't.
 */
import { describe, expect, test, vi } from 'vitest';
import { rustdeskTerminal, refusalOf, viewerTerminal } from '../../../src/lib/remote/terminal/connect.ts';
import {
	RecordingUnavailable,
	setRecordingProvider,
	type SessionTap
} from '../../../src/lib/remote/recording/tap.ts';
import type { TerminalSession } from '#lib/remote/terminal/terminal.ts';

type Listener = (...args: unknown[]) => void;

function fakeConnection(fail = '') {
	const listeners: Record<string, Listener[]> = {};
	const sent: unknown[] = [];
	const conn = {
		on(event: string, fn: Listener) {
			(listeners[event] ??= []).push(fn);
			return conn;
		},
		emit(event: string, ...args: unknown[]) {
			for (const fn of listeners[event] ?? []) fn(...args);
		},
		connect: vi.fn(async () => {
			if (fail) throw new Error(fail);
		}),
		disconnect: vi.fn(),
		open: (rows: number, cols: number) => sent.push(['open', rows, cols]),
		input: (data: Uint8Array) => sent.push(['input', new TextDecoder().decode(data)]),
		resize: (rows: number, cols: number) => sent.push(['resize', rows, cols]),
		closeTerminal: () => sent.push(['close']),
		sent
	};
	return conn;
}

function fakeSession() {
	const out: (string | Uint8Array)[] = [];
	const states: string[] = [];
	const s: TerminalSession = {
		write: (d) => out.push(d),
		writeln: (t) => out.push(t),
		clear: () => out.push('<clear>'),
		focus: () => {},
		cols: 80,
		rows: 24,
		status: (st) => states.push(st)
	};
	return { s, out, states };
}

describe('the terminal session of the viewer', () => {
	test('opens, writes, types, resizes and closes through the tap', async () => {
		const taps: string[] = [];
		const tap: SessionTap = {
			output: (b) => taps.push('out:' + new TextDecoder().decode(b)),
			input: (b) => taps.push('in:' + new TextDecoder().decode(b)),
			resize: (c, r) => taps.push(`size:${c}x${r}`),
			end: (why) => taps.push('end:' + why)
		};
		setRecordingProvider({ tap: () => tap, require: async () => {} });
		const conn = fakeConnection();
		const { s, out, states } = fakeSession();
		const c = await viewerTerminal({ deviceId: '700100001', makeConnection: () => conn as never })(s);
		expect(conn.connect).toHaveBeenCalledWith('');
		expect(conn.sent[0]).toEqual(['open', 24, 80]);
		conn.emit('terminal_response', { opened: { terminalId: 1, success: true } });
		expect(states).toContain('open');
		conn.emit('terminal_response', {
			data: { terminalId: 1, data: new TextEncoder().encode('$ '), compressed: false }
		});
		await new Promise((r) => setTimeout(r, 0));
		expect(out).toContainEqual(new TextEncoder().encode('$ '));
		c.input('ls\r');
		c.resize(100, 30);
		c.close();
		expect(conn.sent).toEqual([['open', 24, 80], ['input', 'ls\r'], ['resize', 30, 100], ['close']]);
		// The tap gets the size, what the terminal showed (the connecting line, then the prompt), the typing and the end
		expect(taps[0]).toBe('size:80x24');
		expect(taps[1]).toContain('Connecting to device');
		expect(taps.slice(2)).toEqual(['out:$ ', 'in:ls\r', 'size:100x30', 'end:closed']);
		expect(conn.disconnect).toHaveBeenCalled();
		setRecordingProvider(null);
	});

	test('does not start when the session must be recorded and cannot', async () => {
		setRecordingProvider({
			tap: () => null,
			require: async () => {
				throw new RecordingUnavailable('policy_always', 'Recording is required');
			}
		});
		const conn = fakeConnection();
		const { s, states } = fakeSession();
		const c = await viewerTerminal({ deviceId: 'x', makeConnection: () => conn as never })(s);
		expect(states).toEqual(['error']);
		expect(conn.connect).not.toHaveBeenCalled();
		// Nothing goes to the device from a terminal that did not open
		c.input('ls\r');
		expect(conn.sent).toEqual([]);
		setRecordingProvider(null);
	});

	test('a device that refuses the sign-in ends the recording at once', async () => {
		const end = vi.fn();
		setRecordingProvider({
			tap: () => ({ output: () => {}, input: () => {}, resize: () => {}, end }),
			require: async () => {}
		});
		const conn = fakeConnection('Wrong Password');
		await expect(
			viewerTerminal({ deviceId: 'x', makeConnection: () => conn as never })(fakeSession().s)
		).rejects.toThrow();
		expect(end).toHaveBeenCalledExactlyOnceWith('error');
		setRecordingProvider(null);
	});

	test('a device that asks for its password is told apart from a refusal', async () => {
		const asked: unknown[] = [];
		const conn = fakeConnection('Empty Password');
		await expect(
			rustdeskTerminal({
				deviceId: 'x',
				makeConnection: () => conn as never,
				onRefused: (w) => asked.push(w)
			})(fakeSession().s)
		).rejects.toThrow();
		expect(asked).toEqual([{ kind: 'password', wrong: false }]);
		expect(refusalOf('Wrong Password')).toEqual({ kind: 'password', wrong: true });
		const words = 'Can not open a shell here: this account may not do that on this computer.';
		expect(refusalOf(words)).toEqual({ kind: 'refused', message: words });
	});

	test('the shell ending says so with its exit code', async () => {
		const conn = fakeConnection();
		const { s, states, out } = fakeSession();
		await rustdeskTerminal({ deviceId: 'x', makeConnection: () => conn as never })(s);
		conn.emit('terminal_response', { closed: { terminalId: 1, exitCode: 3 } });
		expect(states).toContain('closed');
		expect(out.some((l) => typeof l === 'string' && l.includes('3'))).toBe(true);
		expect(conn.disconnect).toHaveBeenCalled();
	});
});
