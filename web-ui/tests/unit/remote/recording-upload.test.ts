// @vitest-environment node
/**
 * The upload of a recording (src/lib/remote/recording/upload.ts) and the
 * terminal recorder (terminal.ts): pieces go up in order, a piece whose
 * answer got lost is not sent twice, the upload goes on from the server's
 * size, a storage that refuses for too long fails the upload, and a
 * terminal session becomes asciicast v2 lines.
 */
import { afterEach, describe, expect, test, vi } from 'vitest';
import { ApiError } from '../../../src/lib/api/client.ts';

const calls: { pos: number; text: string; ms: number; token?: string }[] = [];
let script: ((pos: number, text: string) => unknown)[] = [];
let ended: { id: string; ms: number; reason: string; token?: string }[] = [];

vi.mock('../../../src/lib/api/recordings.ts', () => ({
	startRecording: vi.fn(async () => ({
		recording: { id: 'abcdef0123456789' },
		mode: 'always',
		piece_max_bytes: 1 << 24
	})),
	startGuestRecording: vi.fn(async () => ({
		recording: { id: 'feedface01234567' },
		mode: 'always',
		piece_max_bytes: 1 << 24,
		upload_token: 'guest-token'
	})),
	uploadPiece: vi.fn(async (_id: string, pos: number, blob: Blob, ms: number, token?: string) => {
		const text = await blob.text();
		calls.push({ pos, text, ms, ...(token ? { token } : {}) });
		const step = script.shift();
		if (step) return step(pos, text);
		return { size_bytes: pos + text.length };
	}),
	endRecording: vi.fn(
		async (id: string, ms: number, reason: string, _keepalive?: boolean, token?: string) => {
			ended.push({ id, ms, reason, ...(token ? { token } : {}) });
			return { success: true };
		}
	)
}));

const { RecordingUpload, FAIL_AFTER_MS } = await import('../../../src/lib/remote/recording/upload.ts');
const { TerminalRecorder, parseCast } = await import('../../../src/lib/remote/recording/terminal.ts');

afterEach(() => {
	calls.length = 0;
	script = [];
	ended = [];
});

const conflict = (size: number) =>
	new ApiError('order', 409, {
		code: 'recording_piece_order',
		data: { code: 'recording_piece_order', size_bytes: size }
	});

describe('RecordingUpload', () => {
	test('pieces go up in order and the end names the length', async () => {
		const up = await RecordingUpload.start({ device_id: '1', kind: 'terminal', format: 'cast' });
		up.push(new TextEncoder().encode('hello '), 100);
		up.push(new TextEncoder().encode('world'), 200);
		await up.finish('closed');
		expect(calls.map((c) => c.pos)).toEqual(calls.length === 1 ? [0] : [0, 6]);
		expect(calls.map((c) => c.text).join('')).toBe('hello world');
		expect(up.uploaded).toBe(11);
		expect(ended).toEqual([{ id: 'abcdef0123456789', ms: 200, reason: 'closed' }]);
	});

	test("a guest link's recording starts with the guest link and sends its own token", async () => {
		const up = await RecordingUpload.start({ device_id: '1', kind: 'screen' }, { guest: true });
		expect(up.id).toBe('feedface01234567');
		up.push(new TextEncoder().encode('abc'), 50);
		await up.finish('closed');
		expect(calls).toEqual([{ pos: 0, text: 'abc', ms: 50, token: 'guest-token' }]);
		expect(ended).toEqual([{ id: 'feedface01234567', ms: 50, reason: 'closed', token: 'guest-token' }]);
	});

	test("an account's recording sends no token", async () => {
		const up = await RecordingUpload.start({ device_id: '1', kind: 'screen' });
		up.push(new TextEncoder().encode('abc'), 50);
		await up.finish('closed');
		expect(calls).toHaveLength(1);
		expect(ended).toHaveLength(1);
		expect(calls[0]?.token).toBeUndefined();
		expect(ended[0]?.token).toBeUndefined();
	});

	test('a piece the server took although its answer got lost is not sent again', async () => {
		const wait = vi.fn(async () => {});
		const up = await RecordingUpload.start({ device_id: '1', kind: 'terminal' }, { wait });
		script = [
			() => {
				throw new ApiError('Network', 0);
			},
			() => {
				throw conflict(5);
			}
		];
		up.push(new TextEncoder().encode('abcde'), 1);
		await up.flush();
		up.push(new TextEncoder().encode('fgh'), 2);
		await up.finish('closed');
		// The first try failed on the way back, the retry found it there, then the next piece
		expect(calls.map((c) => [c.pos, c.text])).toEqual([
			[0, 'abcde'],
			[0, 'abcde'],
			[5, 'fgh']
		]);
		expect(up.uploaded).toBe(8);
		expect(up.broken).toBeNull();
	});

	test('the upload goes on from the size the server has', async () => {
		const up = await RecordingUpload.start({ device_id: '1', kind: 'terminal' }, { wait: async () => {} });
		script = [
			() => {
				throw conflict(2);
			}
		];
		up.push(new TextEncoder().encode('abcdef'), 1);
		await up.flush();
		expect(calls.map((c) => [c.pos, c.text])).toEqual([
			[0, 'abcdef'],
			[2, 'cdef']
		]);
		expect(up.uploaded).toBe(6);
	});

	test('a size the upload cannot go on from fails it', async () => {
		const onFail = vi.fn();
		const up = await RecordingUpload.start({ device_id: '1', kind: 'terminal' }, { onFail });
		script = [
			() => {
				throw conflict(99);
			}
		];
		up.push(new TextEncoder().encode('abc'), 1);
		await up.flush();
		expect(onFail).toHaveBeenCalledTimes(1);
	});

	test('a full storage fails at once and tells the session', async () => {
		const onFail = vi.fn();
		const up = await RecordingUpload.start({ device_id: '1', kind: 'screen' }, { onFail });
		script = [
			() => {
				throw new ApiError('full', 507, { code: 'recording_storage_full' });
			}
		];
		up.push(new TextEncoder().encode('frame'), 1);
		await up.flush();
		expect(onFail).toHaveBeenCalledTimes(1);
		expect(up.broken?.message).toBe('full');
		up.push(new TextEncoder().encode('more'), 2);
		await up.flush();
		expect(calls).toHaveLength(1);
	});

	test('a storage that keeps failing fails the upload after FAIL_AFTER_MS', async () => {
		let now = 0;
		const onFail = vi.fn();
		const up = await RecordingUpload.start(
			{ device_id: '1', kind: 'screen' },
			{ onFail, now: () => now, wait: async (ms) => void (now += ms) }
		);
		script = Array.from({ length: 50 }, () => () => {
			throw new ApiError('down', 503, { code: 'recording_storage_unreachable' });
		});
		up.push(new TextEncoder().encode('frame'), 1);
		await up.flush();
		expect(onFail).toHaveBeenCalledTimes(1);
		expect(now).toBeGreaterThanOrEqual(FAIL_AFTER_MS);
	});
});

describe('TerminalRecorder', () => {
	test('a session becomes asciicast v2: header, output, input, resize', async () => {
		let clock = 1_700_000_000_000;
		const pushed: string[] = [];
		const done: unknown[] = [];
		const upload = {
			push: (b: Blob | Uint8Array) => void pushed.push(new TextDecoder().decode(b as Uint8Array)),
			finish: async (reason: string, ms?: number) => void done.push([reason, ms])
		};
		const scheduled: (() => void)[] = [];
		const rec = new TerminalRecorder(upload, {
			now: () => clock,
			schedule: (fn) => scheduled.push(fn),
			cancel: () => {},
			title: 'shell on 123'
		});
		rec.resize(100, 30);
		clock += 500;
		// "é" split across two chunks stays one character
		const e = new TextEncoder().encode('café\r\n');
		rec.output(e.slice(0, 4));
		rec.output(e.slice(4));
		clock += 250;
		rec.input(new TextEncoder().encode('ls\r'));
		clock += 250;
		rec.resize(120, 40);
		rec.end('closed');
		const cast = parseCast(pushed.join(''));
		expect(cast.width).toBe(100);
		expect(cast.height).toBe(30);
		expect(cast.timestamp).toBe(1_700_000_000);
		expect(cast.events).toEqual([
			{ t: 0.5, code: 'o', data: 'caf' },
			{ t: 0.5, code: 'o', data: 'é\r\n' },
			{ t: 0.75, code: 'i', data: 'ls\r' },
			{ t: 1, code: 'r', data: '120x40' }
		]);
		expect(JSON.parse(pushed.join('').split('\n')[0]!).title).toBe('shell on 123');
		expect(done).toEqual([['closed', 1000]]);
	});
});
