/**
 * What records sessions: the rule of the device (off, on request,
 * always) and the recordings of sessions that must be recorded. Importing
 * this module plugs it into the tap (tap.ts).
 *
 * requireRecording(session) asks the rule. When the session must be
 * recorded it starts the recording on the server before the session opens,
 * and refuses the session (RecordingUnavailable, with the server's reason)
 * when that fails. While the server can't read the rule, it asks again for
 * about 10 seconds, and then refuses the session too. sessionTap(session) then hands a terminal session the
 * recorder of that recording (asciicast); screen sessions record their
 * canvas in the viewer (screen.ts) and take the prepared upload with
 * takePrepared. prepare answers the rule, so the viewer knows whether to
 * show the watermark.
 */

import { ApiError } from '#lib/api/client.ts';
import { getGuestRule, getRule, type Rule } from '#lib/api/recordings.ts';
import { tf } from '#lib/i18n/i18n.svelte.ts';
import { RecordingUnavailable, setRecordingProvider, type SessionTap, type TapSession } from './tap.ts';
import { TerminalRecorder } from './terminal.ts';
import { RecordingUpload } from './upload.ts';

const RULE_TTL_MS = 30_000;
/** How long a session waits for a server that can't read the rule */
const RULE_WAIT_MS = 10_000;
const RULE_PAUSE_MS = 1_500;
/** The refusal of a server that can't read the rule now */
const RULE_UNREAD = 'recording_rule_unread';

const rules = new Map<string, { at: number; rule: Rule }>();
const prepared = new Map<string, RecordingUpload>();
const failHandlers = new Map<string, (err: Error) => void>();

function key(s: TapSession): string {
	return `${s.kind}:${s.deviceId}:${s.sessionId}`;
}

/** The rule of a device, kept half a minute */
export async function ruleOf(deviceId: string, signal?: AbortSignal): Promise<Rule> {
	const hit = rules.get(deviceId);
	if (hit && Date.now() - hit.at < RULE_TTL_MS) return hit.rule;
	const rule = await getRule(deviceId, signal);
	rules.set(deviceId, { at: Date.now(), rule });
	return rule;
}

/** Forget the kept rules (tests, and after a rule changed) */
export function forgetRules(): void {
	rules.clear();
}

/** The refusal of the server as the reason a session doesn't start */
export function unavailable(err: unknown): RecordingUnavailable {
	if (err instanceof RecordingUnavailable) return err;
	if (err instanceof ApiError) return new RecordingUnavailable(err.code || 'recording_failed', err.message);
	return new RecordingUnavailable(
		'recording_failed',
		tf('recordings.cant_start', "The session must be recorded, and the recording can't start.")
	);
}

/** The session doesn't start: whether it must be recorded is not known */
function ruleUnread(): RecordingUnavailable {
	return new RecordingUnavailable(
		RULE_UNREAD,
		tf(
			'recordings.err_rule_unread',
			"The server can't tell right now whether the session must be recorded. Try again in a moment."
		)
	);
}

/** Tell handler when the recording of the session fails while it runs */
export function onRecordingFailed(session: TapSession, handler: (err: Error) => void): void {
	failHandlers.set(key(session), handler);
}

function failed(session: TapSession) {
	return (err: Error) => {
		const handler = failHandlers.get(key(session));
		failHandlers.delete(key(session));
		handler?.(err);
	};
}

/** The server, or the way to it, failed for the moment: the rule stays unknown */
function noRuleYet(err: unknown): boolean {
	return err instanceof ApiError && [0, 502, 503, 504].includes(err.status);
}

/**
 * Asks until the server can answer, for at most RULE_WAIT_MS after since;
 * then the last failure. unread says which failures are worth another try.
 */
async function whenReadable<T>(
	ask: (signal?: AbortSignal) => Promise<T>,
	unread: (err: unknown) => boolean,
	since: number,
	wanted: () => boolean
): Promise<T> {
	let last: unknown;
	for (let signal: AbortSignal | undefined; ;) {
		try {
			return await ask(signal);
		} catch (err) {
			// A try that ran into the end of the wait: the failure before it says why
			if (signal?.aborted) throw last;
			if (!unread(err)) throw err;
			last = err;
		}
		if (!wanted() || Date.now() - since + RULE_PAUSE_MS >= RULE_WAIT_MS) throw last;
		await new Promise((done) => setTimeout(done, RULE_PAUSE_MS));
		if (!wanted()) throw last;
		signal = AbortSignal.timeout(Math.max(RULE_WAIT_MS - (Date.now() - since), 1));
	}
}

function kindOf(session: TapSession): 'screen' | 'rdp' | 'vnc' | 'mesh' | 'terminal' {
	return session.kind;
}

/**
 * Before a session opens: resolves when it may start. A session that must
 * be recorded gets its recording started here; a refusal rejects.
 */
export interface PrepareOptions {
	/** A guest link's session: the guest link's rule, and its own upload credential */
	guest?: boolean;
	/** Asked before a recorded session starts; false keeps the session from opening */
	confirm?: () => Promise<boolean>;
	/** False once the session was cancelled or closed: the wait for the rule ends */
	wanted?: () => boolean;
}

/**
 * The rule the session starts under, null for a device the server doesn't have
 */
export async function prepare(session: TapSession, opts: PrepareOptions = {}): Promise<Rule | null> {
	const since = Date.now();
	const wanted = opts.wanted ?? (() => true);
	let rule: Rule;
	try {
		rule = await whenReadable(
			(signal) => (opts.guest ? getGuestRule(session.deviceId, signal) : ruleOf(session.deviceId, signal)),
			noRuleYet,
			since,
			wanted
		);
	} catch (err) {
		// A device the server doesn't have needs no recording: no session gets
		// through to it, and the connection says that the ID doesn't exist.
		// Every other refusal leaves the rule unknown, and the session doesn't start
		if (err instanceof ApiError && err.code === 'recording_device_not_found') return null;
		if (noRuleYet(err)) throw ruleUnread();
		throw unavailable(err);
	}
	if (!rule.must_record || !wanted()) return rule;
	if (opts.confirm && !(await opts.confirm()))
		throw new RecordingUnavailable(
			'recording_declined',
			tf('recordings.declined', 'The session did not start: it would have been recorded.')
		);
	try {
		const kind = kindOf(session);
		// The server reads the rule again here; without it, it starts no recording
		const upload = await whenReadable(
			() =>
				RecordingUpload.start(
					{ device_id: session.deviceId, kind, format: kind === 'terminal' ? 'cast' : 'webm' },
					{ onFail: failed(session), guest: opts.guest }
				),
			(err) => err instanceof ApiError && err.code === RULE_UNREAD,
			Date.now(),
			wanted
		);
		const old = prepared.get(key(session));
		old?.abandon('replaced');
		prepared.set(key(session), upload);
	} catch (err) {
		throw unavailable(err);
	}
	return rule;
}

/** The recording prepare started for this session, once */
export function takePrepared(session: TapSession): RecordingUpload | null {
	const upload = prepared.get(key(session)) ?? null;
	prepared.delete(key(session));
	return upload;
}

/** The recorder of a terminal session whose recording prepare started */
export function terminalTap(
	session: TapSession,
	opts: { cols?: number; rows?: number; title?: string } = {}
): SessionTap | null {
	if (session.kind !== 'terminal') return null;
	const upload = takePrepared(session);
	return upload ? new TerminalRecorder(upload, opts) : null;
}

setRecordingProvider({
	tap: (session) => terminalTap(session),
	require: async (session) => {
		await prepare(session);
	}
});
