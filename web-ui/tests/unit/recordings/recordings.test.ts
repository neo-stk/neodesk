// @vitest-environment node
/**
 * The recordings without a DOM (src/lib/recordings/words.ts) and the
 * provider behind the tap (src/lib/remote/recording/provider.ts): the
 * list's query, the recording of a session in the session
 * history, the recording an audit entry names, and the rule check before a
 * session opens.
 */
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { ApiError } from '../../../src/lib/api/client.ts';
import type { Recording } from '../../../src/lib/api/recordings.ts';

let rule: { must_record: boolean; may_record: boolean; mode: string; watermark?: boolean } = {
	must_record: false,
	may_record: true,
	mode: 'on_request'
};
let ruleError: unknown = null;
let startError: unknown = null;
const started: unknown[] = [];
const answerRule = async () => {
	if (ruleError) throw ruleError;
	return {
		device_id: '1',
		source: 'org',
		source_id: 'acme',
		policy_forbids: false,
		retention_days: 90,
		...rule
	};
};

vi.mock('../../../src/lib/api/recordings.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/recordings.ts')>()),
	getRule: vi.fn(answerRule),
	getGuestRule: vi.fn(answerRule),
	startRecording: vi.fn(async (body: unknown) => {
		if (startError) throw startError;
		started.push(body);
		return { recording: { id: '0123456789abcdef' }, mode: 'always', piece_max_bytes: 1 };
	}),
	startGuestRecording: vi.fn(async (body: unknown) => {
		if (startError) throw startError;
		started.push(body);
		return {
			recording: { id: 'fedcba9876543210' },
			mode: 'always',
			piece_max_bytes: 1,
			upload_token: 'tok'
		};
	}),
	uploadPiece: vi.fn(async (_id: string, pos: number, blob: Blob) => ({ size_bytes: pos + blob.size })),
	endRecording: vi.fn(async () => ({ success: true }))
}));

const words = await import('../../../src/lib/recordings/words.ts');
const provider = await import('../../../src/lib/remote/recording/provider.ts');
const tap = await import('../../../src/lib/remote/recording/tap.ts');
const { recordedConnect } = await import('../../../src/lib/remote/recording/connect.ts');

afterEach(() => {
	rule = { must_record: false, may_record: true, mode: 'on_request' };
	ruleError = null;
	startError = null;
	started.length = 0;
	provider.forgetRules();
});

const rec = (over: Partial<Recording>): Recording =>
	({
		id: 'a'.repeat(32),
		device_id: '123',
		session_id: null,
		started_at: 0,
		format: 'webm',
		...over
	}) as Recording;

describe('words', () => {
	test('the filters as a query: empty fields and bad dates are left out', () => {
		expect(
			words.listQuery({ device: ' pc ', person: '', from: '2026-11-01', to: 'tomorrow' }, 3, 50)
		).toEqual({
			limit: 50,
			offset: 100,
			device: 'pc',
			from: '2026-11-01'
		});
	});

	test('the session history finds a recording by its session, else by time', () => {
		const t0 = Date.parse('2026-11-29T09:00:00Z');
		const named = rec({ id: 'b'.repeat(32), session_id: 7, started_at: t0 + 5_000_000 });
		const byTime = rec({ id: 'c'.repeat(32), started_at: t0 + 30_000 });
		const other = rec({ id: 'd'.repeat(32), device_id: '999', started_at: t0 + 30_000 });
		const list = [named, byTime, other];
		expect(words.recordingOf({ id: 7, started_at: '2026-11-29T09:00:00Z' }, list)?.id).toBe(named.id);
		expect(
			words.recordingOf(
				{ id: 8, host_id: '123', started_at: '2026-11-29T09:00:00Z', ended_at: '2026-11-29T10:00:00Z' },
				list
			)?.id
		).toBe(byTime.id);
		expect(
			words.recordingOf(
				{ id: 9, host_id: '123', started_at: '2026-11-29T11:00:00Z', ended_at: '2026-11-29T12:00:00Z' },
				list
			)
		).toBeNull();
	});

	test('an audit entry about a recording names it; others name none', () => {
		const id = '0123456789abcdef0123456789abcdef';
		expect(words.recordingInAudit('recording_watched', `Recording ${id} of device 123 watched`)).toBe(id);
		expect(words.recordingInAudit('device_banned', `Recording ${id}`)).toBe('');
		expect(words.recordingInAudit('recording_rule_saved', 'Recording rule for org acme: mode always')).toBe(
			''
		);
	});
});

describe('the rule before a session opens', () => {
	const session = { kind: 'terminal' as const, deviceId: '1', sessionId: '' };

	test('on request: the session opens and nothing records it', async () => {
		await expect(tap.requireRecording(session)).resolves.toBeUndefined();
		expect(started).toEqual([]);
		expect(tap.sessionTap(session)).toBeNull();
	});

	test('always: the recording starts first and the tap records into it', async () => {
		rule = { must_record: true, may_record: true, mode: 'always' };
		await tap.requireRecording(session);
		expect(started).toEqual([{ device_id: '1', kind: 'terminal', format: 'cast' }]);
		const t = tap.sessionTap(session);
		expect(t).not.toBeNull();
		t!.end('closed');
		// Taken once: a second tap of the same session records nothing more
		expect(tap.sessionTap(session)).toBeNull();
	});

	test('always with a recording that cannot start: the session does not open', async () => {
		rule = { must_record: true, may_record: true, mode: 'always' };
		startError = new ApiError('The recording storage is full.', 507, { code: 'recording_storage_full' });
		const err = await tap.requireRecording(session).catch((e: unknown) => e);
		expect(err).toBeInstanceOf(tap.RecordingUnavailable);
		expect((err as InstanceType<typeof tap.RecordingUnavailable>).reason).toBe('recording_storage_full');
		expect((err as Error).message).toBe('The recording storage is full.');
	});

	test('the rule the session starts under comes back, with the watermark the viewer shows', async () => {
		rule = { must_record: false, may_record: true, mode: 'on_request', watermark: true };
		const got = await provider.prepare({ kind: 'screen', deviceId: '1', sessionId: '' });
		expect(got?.watermark).toBe(true);
		provider.forgetRules();
		ruleError = new ApiError('not found', 404, { code: 'recording_device_not_found' });
		expect(await provider.prepare({ kind: 'screen', deviceId: '1', sessionId: '' })).toBeNull();
	});

	describe('while the server cannot read the rule', () => {
		const unread = () => new ApiError('not now', 503, { code: 'recording_rule_unread' });
		const always = { must_record: true, may_record: true, mode: 'always' };
		beforeEach(() => void vi.useFakeTimers());
		afterEach(() => void vi.useRealTimers());

		test.each([{}, { guest: true }])(
			'it is asked again and the session starts under the rule: %o',
			async (o) => {
				ruleError = unread();
				const got = provider.prepare({ kind: 'screen', deviceId: '1', sessionId: '' }, o);
				await vi.advanceTimersByTimeAsync(4_000);
				expect(started).toEqual([]);
				ruleError = null;
				rule = always;
				await vi.advanceTimersByTimeAsync(2_000);
				expect((await got)?.mode).toBe('always');
				expect(started).toHaveLength(1);
			}
		);

		test.each([{}, { guest: true }])('for 10 seconds, then the session is refused: %o', async (o) => {
			ruleError = unread();
			const refused = vi.fn();
			void provider.prepare({ kind: 'screen', deviceId: '1', sessionId: '' }, o).catch(refused);
			await vi.advanceTimersByTimeAsync(7_000);
			expect(refused).not.toHaveBeenCalled();
			await vi.advanceTimersByTimeAsync(3_000);
			expect(refused).toHaveBeenCalledExactlyOnceWith(
				expect.objectContaining({ name: 'RecordingUnavailable', reason: 'recording_rule_unread' })
			);
			expect(started).toEqual([]);
		});

		test('a new recording is asked for again, one the storage refuses is not', async () => {
			rule = always;
			startError = unread();
			const got = tap.requireRecording(session);
			await vi.advanceTimersByTimeAsync(2_000);
			startError = null;
			await vi.advanceTimersByTimeAsync(2_000);
			await got;
			expect(started).toHaveLength(1);
			startError = new ApiError('no storage', 503, { code: 'recording_storage_unreachable' });
			await expect(tap.requireRecording(session)).rejects.toMatchObject({
				reason: 'recording_storage_unreachable'
			});
		});

		test('a cancelled session stops asking and starts no recording', async () => {
			ruleError = unread();
			let wanted = true;
			const refused = vi.fn();
			void provider
				.prepare({ kind: 'screen', deviceId: '1', sessionId: '' }, { wanted: () => wanted })
				.catch(refused);
			await vi.advanceTimersByTimeAsync(1_000);
			wanted = false;
			ruleError = null;
			rule = always;
			await vi.advanceTimersByTimeAsync(1_000);
			expect(refused).toHaveBeenCalledOnce();
			expect(started).toEqual([]);
		});
	});

	test('only the answer that the device does not exist lets a session start without a rule', async () => {
		ruleError = new ApiError('not found', 404, { code: 'recording_device_not_found' });
		await expect(tap.requireRecording(session)).resolves.toBeUndefined();
		// Any other 404 (a proxy, another address) says nothing about the rule
		provider.forgetRules();
		ruleError = new ApiError('Not Found', 404);
		await expect(tap.requireRecording(session)).rejects.toBeInstanceOf(tap.RecordingUnavailable);
	});

	test('a terminal whose rule the account may not read never connects', async () => {
		ruleError = new ApiError('You are not allowed to do this.', 403);
		const inner = vi.fn();
		const status = vi.fn();
		const connect = recordedConnect(inner, () => session);
		await connect({ status } as unknown as Parameters<typeof connect>[0]);
		expect(inner).not.toHaveBeenCalled();
		expect(status).toHaveBeenCalledExactlyOnceWith('error', 'You are not allowed to do this.');
	});

	test('a rule the account may not read refuses the session and says why', async () => {
		ruleError = new ApiError('You are not allowed to do this.', 403);
		for (const opts of [{}, { guest: true }]) {
			const err = await provider
				.prepare({ kind: 'screen', deviceId: '1', sessionId: '' }, opts)
				.catch((e: unknown) => e);
			expect(err).toBeInstanceOf(tap.RecordingUnavailable);
			expect((err as Error).message).toBe('You are not allowed to do this.');
		}
		await expect(tap.requireRecording(session)).rejects.toBeInstanceOf(tap.RecordingUnavailable);
		expect(started).toEqual([]);
	});
});
