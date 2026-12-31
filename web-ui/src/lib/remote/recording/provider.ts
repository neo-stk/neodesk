/**
 * What records sessions: the rule of the device (off, on request,
 * always) and the recordings of sessions that must be recorded. Importing
 * this module plugs it into the tap (tap.ts).
 *
 * requireRecording(session) asks the rule. When the session must be
 * recorded it starts the recording on the server before the session opens,
 * and refuses the session (RecordingUnavailable, with the server's reason)
 * when that fails. sessionTap(session) then hands a terminal session the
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

const rules = new Map<string, { at: number; rule: Rule }>();
const prepared = new Map<string, RecordingUpload>();
const failHandlers = new Map<string, (err: Error) => void>();

function key(s: TapSession): string {
	return `${s.kind}:${s.deviceId}:${s.sessionId}`;
}

/** The rule of a device, kept half a minute */
export async function ruleOf(deviceId: string): Promise<Rule> {
	const hit = rules.get(deviceId);
	if (hit && Date.now() - hit.at < RULE_TTL_MS) return hit.rule;
	const rule = await getRule(deviceId);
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
}

/**
 * The rule the session starts under, null when the server has none for it
 * (a server from before recordings)
 */
export async function prepare(session: TapSession, opts: PrepareOptions = {}): Promise<Rule | null> {
	let rule: Rule;
	try {
		rule = opts.guest ? await getGuestRule(session.deviceId) : await ruleOf(session.deviceId);
	} catch (err) {
		// A server from before recordings, or one that doesn't know the device,
		// answers 404: nothing requires a recording, and the session starts.
		// Every other refusal leaves the rule unknown, and the session doesn't
		if (err instanceof ApiError && err.status === 404) return null;
		throw unavailable(err);
	}
	if (!rule.must_record) return rule;
	if (opts.confirm && !(await opts.confirm()))
		throw new RecordingUnavailable(
			'recording_declined',
			tf('recordings.declined', 'The session did not start: it would have been recorded.')
		);
	try {
		const kind = kindOf(session);
		const upload = await RecordingUpload.start(
			{ device_id: session.deviceId, kind, format: kind === 'terminal' ? 'cast' : 'webm' },
			{ onFail: failed(session), guest: opts.guest }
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
