/**
 * Recordings kept on the server (console/routes/recordings): the rule for
 * a device, starting a recording and uploading it in pieces while the
 * session runs, the list with its filters, playing, downloading and
 * deleting, the rules (off, on request, always, and the watermark) and
 * the storage settings.
 * Listing and playing need recording.view, downloading recording.download,
 * deleting recording.delete, legal holds recording.hold, the rules
 * recording.manage, the storage server.config. Answers are
 * `{ success, data }`.
 */

import * as v from 'valibot';
import { api, Ok, TimeMs, TimeMsOr0, wrapped } from './client.ts';
import { Bool, Str } from './lists.ts';

const Num = v.optional(
	v.pipe(
		v.nullable(v.union([v.number(), v.string()])),
		v.transform((n) => {
			const x = Number(n ?? 0);
			return Number.isFinite(x) ? x : 0;
		})
	),
	0
);
const MaybeNum = v.optional(
	v.pipe(
		v.nullable(v.number()),
		v.transform((n) => n ?? null)
	),
	null
);
const listOf = <S extends v.GenericSchema>(item: S) =>
	v.optional(
		v.pipe(
			v.nullable(v.array(item)),
			v.transform((x) => (x ?? []) as v.InferOutput<S>[])
		),
		[]
	);

export type RecordingMode = 'off' | 'on_request' | 'always';
export type WatermarkSetting = 'on' | 'off' | '';
export type RecordingKind = 'screen' | 'rdp' | 'vnc' | 'mesh' | 'terminal' | 'client';

export const Recording = v.looseObject({
	id: Str,
	org_id: Str,
	device_id: Str,
	device_name: Str,
	session_id: MaybeNum,
	kind: Str,
	source: Str,
	format: Str,
	mime: Str,
	user_id: MaybeNum,
	username: Str,
	mode: Str,
	state: Str,
	started_at: TimeMsOr0,
	ended_at: TimeMs,
	last_data_at: TimeMsOr0,
	duration_ms: Num,
	size_bytes: Num,
	stored_bytes: Num,
	encrypted: Bool,
	storage: Str,
	end_reason: Str,
	/** Under a legal hold: kept past its retention, and nobody can delete it */
	held: Bool,
	held_at: TimeMs,
	hold_reason: Str,
	hold_by: Str
});
export type Recording = v.InferOutput<typeof Recording>;

export const Rule = v.looseObject({
	device_id: Str,
	mode: Str,
	source: Str,
	source_id: Str,
	may_record: Bool,
	must_record: Bool,
	policy_forbids: Bool,
	retention_days: Num,
	/** The viewer shows the watermark over the picture and records it */
	watermark: Bool,
	/** A guest link's viewer: the name the watermark shows (the link's label) */
	guest_name: Str
});
export type Rule = v.InferOutput<typeof Rule>;

export const RuleRow = v.looseObject({
	scope: Str,
	scope_id: Str,
	mode: Str,
	/** on, off, or '' for the wider rule's */
	watermark: Str,
	retention_days: MaybeNum,
	updated_at: TimeMsOr0,
	updated_by: Str
});
export type RuleRow = v.InferOutput<typeof RuleRow>;

export const Rules = v.looseObject({
	rules: listOf(RuleRow),
	default_mode: Str,
	default_retention_days: Num
});
export type Rules = v.InferOutput<typeof Rules>;

export const S3Config = v.looseObject({
	endpoint: Str,
	region: Str,
	bucket: Str,
	prefix: Str,
	path_style: Bool,
	access_key: Str
});
export type S3Config = v.InferOutput<typeof S3Config>;

export const StorageSettings = v.looseObject({
	storage: Str,
	folder: Str,
	default_folder: Str,
	s3: v.optional(S3Config, {}),
	s3_secret_set: Bool,
	encrypt: Bool,
	cap_bytes: Num,
	warn_percent: Num,
	key_file: Str,
	key_id: Str
});
export type StorageSettings = v.InferOutput<typeof StorageSettings>;

export const Usage = v.looseObject({
	bytes: Num,
	count: Num,
	recording: Num,
	cap_bytes: Num,
	warn_percent: Num,
	percent: Num,
	warning: Bool,
	full: Bool,
	storage: Str,
	encrypt: Bool,
	key_readable: Bool,
	storage_ok: v.optional(v.nullable(v.boolean()), null),
	storage_error: Str,
	/** The computers that can't begin another upload while others still can */
	full_for: v.optional(
		v.array(v.looseObject({ device_id: Str, device_name: Str, count: Num, bytes: Num })),
		[]
	)
});
export type Usage = v.InferOutput<typeof Usage>;

const enc = encodeURIComponent;

/** Whether sessions to a device are recorded */
export function getRule(deviceId: string, signal?: AbortSignal): Promise<Rule> {
	return api(wrapped(Rule), '/api/recordings/rule', { query: { device_id: deviceId }, signal });
}

export interface StartInput {
	device_id: string;
	kind: Exclude<RecordingKind, 'client'>;
	format?: 'webm' | 'cast';
	mime?: string;
}

export async function startRecording(
	body: StartInput
): Promise<{ recording: Recording; mode: string; piece_max_bytes: number }> {
	return api(
		wrapped(v.looseObject({ recording: Recording, mode: Str, piece_max_bytes: Num })),
		'/api/recordings',
		{
			method: 'POST',
			body
		}
	);
}

/** Uploads the piece of the file that starts at pos; mediaMs is the length up to its end */
/**
 * A guest link's session: whether it is recorded (the guest link's token
 * in the cookie decides which devices it may ask about)
 */
export function getGuestRule(deviceId: string, signal?: AbortSignal): Promise<Rule> {
	return api(wrapped(Rule), '/api/recordings/guest/rule', {
		query: { device_id: deviceId },
		signal,
		allowAnonymous: true
	});
}

/**
 * Starts the recording of a guest link's session. The answer's
 * upload_token lets this one recording take its pieces and its end, and
 * nothing else.
 */
export async function startGuestRecording(
	body: StartInput
): Promise<{ recording: Recording; mode: string; piece_max_bytes: number; upload_token: string }> {
	return api(
		wrapped(v.looseObject({ recording: Recording, mode: Str, piece_max_bytes: Num, upload_token: Str })),
		'/api/recordings/guest',
		{ method: 'POST', body, allowAnonymous: true }
	);
}

function tokenHeader(token?: string): Record<string, string> {
	return token ? { 'X-Recording-Token': token } : {};
}

export async function uploadPiece(
	id: string,
	pos: number,
	piece: Blob,
	mediaMs: number,
	token?: string
): Promise<{ size_bytes: number }> {
	return api(
		wrapped(v.looseObject({ size_bytes: Num, duration_ms: Num })),
		`/api/recordings/${enc(id)}/upload/${pos}`,
		{
			method: 'PUT',
			body: new Blob([piece], { type: 'application/octet-stream' }),
			headers: { 'X-Recording-Ms': String(Math.max(0, Math.round(mediaMs))), ...tokenHeader(token) },
			allowAnonymous: !!token
		}
	);
}

export function endRecording(
	id: string,
	durationMs: number,
	reason: string,
	keepalive = false,
	token?: string
) {
	return api(Ok, `/api/recordings/${enc(id)}/end`, {
		method: 'POST',
		body: { duration_ms: Math.max(0, Math.round(durationMs)), reason },
		keepalive,
		headers: tokenHeader(token),
		allowAnonymous: !!token
	});
}

export interface ListQuery {
	device?: string;
	person?: string;
	from?: string;
	to?: string;
	device_id?: string;
	session_id?: number;
	/** 'true': only held recordings, 'false': only those without a hold */
	held?: 'true' | 'false';
	limit?: number;
	offset?: number;
}

export function listRecordings(
	q: ListQuery = {},
	signal?: AbortSignal
): Promise<{ recordings: Recording[]; total: number }> {
	return api(wrapped(v.looseObject({ recordings: listOf(Recording), total: Num })), '/api/recordings', {
		query: { ...q },
		signal
	});
}

export async function getRecording(id: string, signal?: AbortSignal): Promise<Recording> {
	const out = await api(wrapped(v.looseObject({ recording: Recording })), `/api/recordings/${enc(id)}`, {
		signal
	});
	return out.recording;
}

export function deleteRecording(id: string) {
	return api(Ok, `/api/recordings/${enc(id)}`, { method: 'DELETE' });
}

/** Puts a recording on legal hold, or gives a held one a new reason */
export async function holdRecording(id: string, reason: string): Promise<Recording> {
	const out = await api(wrapped(v.looseObject({ recording: Recording })), `/api/recordings/${enc(id)}/hold`, {
		method: 'PUT',
		body: { reason }
	});
	return out.recording;
}

/** Lifts the legal hold of a recording */
export async function releaseRecording(id: string): Promise<Recording> {
	const out = await api(wrapped(v.looseObject({ recording: Recording })), `/api/recordings/${enc(id)}/hold`, {
		method: 'DELETE'
	});
	return out.recording;
}

/** The address the player reads (byte ranges, so it can seek) */
export function mediaUrl(id: string): string {
	return `/api/recordings/${enc(id)}/media`;
}

/** The reason in a refusal of the server ({error}), '' when it has none */
export async function refusalText(res: Response): Promise<string> {
	try {
		const body: unknown = await res.json();
		if (body && typeof body === 'object' && 'error' in body && typeof body.error === 'string')
			return body.error;
	} catch {
		// not JSON
	}
	return '';
}

/**
 * Why the player can't play a recording: the server's refusal of its
 * media address (pieces gone, another server's key), '' when the file
 * answers or the refusal gives no reason
 */
export async function mediaProblem(id: string): Promise<string> {
	const res = await fetch(mediaUrl(id), { credentials: 'same-origin', headers: { Range: 'bytes=0-0' } });
	if (res.ok) {
		void res.body?.cancel();
		return '';
	}
	return refusalText(res);
}

/** The address of the file as a download */
export function downloadUrl(id: string): string {
	return `/api/recordings/${enc(id)}/download`;
}

export function listRules(signal?: AbortSignal): Promise<Rules> {
	return api(wrapped(Rules), '/api/recordings/rules', { signal });
}

export interface RuleInput {
	scope: 'server' | 'org' | 'group' | 'device';
	scope_id?: string;
	mode?: RecordingMode | '';
	/** on, off, or '' (left out) for the wider rule's */
	watermark?: WatermarkSetting;
	retention_days?: number | null;
}

export function saveRule(body: RuleInput): Promise<Rules> {
	const payload: Record<string, unknown> = {
		scope: body.scope,
		scope_id: body.scope_id ?? '',
		mode: body.mode ?? '',
		watermark: body.watermark ?? ''
	};
	if (body.retention_days !== undefined && body.retention_days !== null)
		payload.retention_days = body.retention_days;
	return api(wrapped(Rules), '/api/recordings/rules', { method: 'PUT', body: payload });
}

export function deleteRule(scope: RuleInput['scope'], scopeId: string): Promise<Rules> {
	return api(wrapped(Rules), `/api/recordings/rules/${enc(scope)}`, {
		method: 'DELETE',
		query: { scope_id: scopeId }
	});
}

export function getStorage(signal?: AbortSignal): Promise<{ settings: StorageSettings; usage: Usage }> {
	return api(wrapped(v.looseObject({ settings: StorageSettings, usage: Usage })), '/api/recordings/storage', {
		signal
	});
}

export interface StorageChange {
	storage?: 'folder' | 's3';
	folder?: string;
	s3?: Partial<S3Config>;
	s3_secret?: string;
	encrypt?: boolean;
	cap_bytes?: number;
	warn_percent?: number;
}

export function saveStorage(body: StorageChange): Promise<{ settings: StorageSettings; usage: Usage }> {
	return api(wrapped(v.looseObject({ settings: StorageSettings, usage: Usage })), '/api/recordings/storage', {
		method: 'PUT',
		body
	});
}

export function checkStorage(): Promise<{ ok: boolean; error: string }> {
	return api(wrapped(v.looseObject({ ok: Bool, error: Str })), '/api/recordings/storage/check', {
		method: 'POST',
		body: {}
	});
}

export function getUsage(signal?: AbortSignal): Promise<Usage> {
	return api(wrapped(Usage), '/api/recordings/usage', { signal });
}
