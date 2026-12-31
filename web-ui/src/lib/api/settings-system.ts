/**
 * The system settings tabs: Backup, Updates, Email, Time zones, Advanced
 * (routes/settings.routes.js, commercialization.routes.js for the clock,
 * lib/smtpSettingsHandlers.js). Every write needs server.config; the clock
 * reads need billing.view (or server.config, see BUGS.md "Found by
 * settings-b"). Shapes are the server's, unchanged.
 */

import { dayKey } from '#lib/i18n/format.ts';
import * as v from 'valibot';
import { ApiError, BoolLike, NumLike, Text, api, clientMessages, getCsrfToken, wrapped } from './client.ts';
import { RestartItem } from './restart.ts';

const Any = v.unknown();
const Num = v.pipe(
	v.optional(v.nullable(NumLike)),
	v.transform((n) => n ?? 0)
);
const NullableText = v.optional(v.nullable(v.string()), null);

// ── Backup ──

/**
 * One part of a full backup made now: included or not, and when not, why
 * (docker, environment, postgres, not_configured, no_server, empty,
 * missing). The server builds it from the plan the archive follows.
 */
export const BackupPart = v.looseObject({
	id: v.string(),
	included: BoolLike,
	reason: v.optional(v.string(), ''),
	files: Num,
	secret: BoolLike
});
export type BackupPart = v.InferOutput<typeof BackupPart>;

export const BackupStats = v.looseObject({
	users: Num,
	settings: Num,
	folders: Num,
	user_groups: Num,
	device_groups: Num,
	strategies: Num,
	backend: Text,
	db_type: Text,
	components: v.optional(v.looseObject({ uploads: Num }), {}),
	parts: v.optional(v.array(BackupPart), [])
});
export type BackupStats = v.InferOutput<typeof BackupStats>;

export function getBackupStats(signal?: AbortSignal) {
	return api(wrapped(BackupStats), '/api/settings/backup/stats', { signal });
}

export const Schedule = v.looseObject({
	enabled: BoolLike,
	interval_hours: v.optional(NumLike, 24),
	retention_count: v.optional(NumLike, 7),
	destination_type: v.pipe(
		v.optional(v.nullable(v.string())),
		v.transform((d): 'local' | 'path' => (d === 'path' ? 'path' : 'local'))
	),
	destination_path: Text,
	/** "02:00": a daily or weekly backup runs at this time in the server's zone; absent: counts from the last one */
	time_of_day: Text
});
export type Schedule = v.InferOutput<typeof Schedule>;

export const ScheduleStatus = v.looseObject({
	last_attempt_at: NullableText,
	last_success_at: NullableText,
	last_file: NullableText,
	last_error: NullableText,
	/** `missing` is what an incomplete backup could not read, and why */
	last_validation: v.optional(
		v.nullable(
			v.looseObject({
				missing: v.optional(v.array(v.looseObject({ name: v.string(), reason: v.string() })))
			})
		)
	)
});
export type ScheduleStatus = v.InferOutput<typeof ScheduleStatus>;

const ScheduleInfo = wrapped(
	v.looseObject({
		schedule: v.optional(v.nullable(Schedule)),
		status: v.optional(v.nullable(ScheduleStatus)),
		/** When the next scheduled backup runs (null while off) and the server's time zone */
		next: v.optional(v.nullable(v.looseObject({ at: NullableText, time_zone: Text })))
	})
);

export function getBackupSchedule(signal?: AbortSignal) {
	return api(ScheduleInfo, '/api/settings/backup/schedule', { signal });
}

export interface ScheduleInput {
	enabled: boolean;
	interval_hours: number;
	/** "HH:MM" for daily and weekly backups; '' counts from the last backup */
	time_of_day: string;
	retention_count: number;
	destination_type: 'local' | 'path';
	destination_path: string;
}

export function saveBackupSchedule(input: ScheduleInput) {
	return api(wrapped(v.optional(v.nullable(Schedule))), '/api/settings/backup/schedule', {
		method: 'PUT',
		body: input
	});
}

export function testBackupDestination(input: Pick<ScheduleInput, 'destination_type' | 'destination_path'>) {
	return api(
		wrapped(v.optional(v.nullable(v.looseObject({ destination: Text })))),
		'/api/settings/backup/destination/test',
		{ method: 'POST', body: input }
	);
}

export function runScheduledBackup() {
	return api(
		wrapped(v.optional(v.nullable(v.looseObject({ filename: Text })))),
		'/api/settings/backup/schedule/run',
		{ method: 'POST' }
	);
}

export const RestoreResult = v.looseObject({
	type: Text,
	restored: v.optional(v.array(v.string()), []),
	skipped: v.optional(v.array(v.string()), []),
	warnings: v.optional(v.array(v.string()), []),
	requires_restart: BoolLike,
	backed_up_at: NullableText,
	/** Every sign-in ended, this one too */
	signed_out: BoolLike,
	/** With signed_out: false when the server had nothing to compare the backup's tokens and accounts with */
	compared: v.optional(v.boolean(), true),
	/** Accounts that had been deleted here: they are back, disabled */
	accounts_back: v.optional(v.array(v.string()), []),
	/** The same when they are back enabled, as no administrator was left to enable them */
	accounts_back_enabled: v.optional(v.array(v.string()), []),
	/** The same for accounts of organizations: they are back without a password */
	org_accounts_back: v.optional(v.array(v.string()), []),
	/** The tables the backup lacks; not incomplete: they may have come with a newer version */
	missing: v.optional(v.array(v.string()), []),
	incomplete: BoolLike,
	/** The tables a repair emptied that this restore filled: rows back, and rows left out for newer ones */
	filled: v.optional(
		v.array(
			v.looseObject({
				table: v.string(),
				label: v.optional(v.string()),
				added_count: v.number(),
				kept_count: v.number()
			})
		),
		[]
	)
});
export type RestoreResult = v.InferOutput<typeof RestoreResult>;

/** What a .tar.gz archive lacks, read before a restore */
export function checkBackup(file: File) {
	const form = new FormData();
	form.append('backup', file);
	return api(
		wrapped(v.looseObject({ missing: v.optional(v.array(v.string()), []), incomplete: BoolLike })),
		'/api/settings/restore/check',
		{ method: 'POST', body: form }
	);
}

/** Upload a .tar.gz archive or an old .json settings file with the parts to restore */
export function restoreBackup(file: File, parts: Record<string, boolean>) {
	const form = new FormData();
	form.append('backup', file);
	for (const [field, on] of Object.entries(parts)) form.append(field, String(on));
	return api(wrapped(RestoreResult), '/api/settings/restore', { method: 'POST', body: form });
}

/**
 * Download a full backup. The server builds the archive in memory and
 * answers with the file, so this waits for all of it; the name comes from
 * Content-Disposition. Errors arrive as JSON.
 */
export async function downloadBackup(): Promise<{ blob: Blob; filename: string }> {
	let res: Response;
	try {
		res = await fetch('/api/settings/backup', { credentials: 'same-origin' });
	} catch {
		throw new ApiError(clientMessages.network, 0);
	}
	if (!res.ok) {
		// The usual error handling (403 sentence, 401 to the sign-in page)
		let body: unknown = null;
		try {
			body = await res.json();
		} catch {
			/* not JSON */
		}
		const message =
			res.status === 403
				? clientMessages.permission
				: body && typeof body === 'object' && typeof (body as { error?: unknown }).error === 'string'
					? (body as { error: string }).error
					: clientMessages.failed.replace('{status}', String(res.status));
		throw new ApiError(message, res.status);
	}
	const blob = await res.blob();
	const match = (res.headers.get('Content-Disposition') ?? '').match(/filename="?([^";]+)"?/i);
	const filename = match?.[1] || `neodesk-backup-${dayKey(new Date(), { zone: 'server' })}.tar.gz`;
	return { blob, filename };
}

// ── Updates ──

export const Channel = v.looseObject({
	channel: v.optional(v.string(), 'stable'),
	branch: Text,
	owner: Text,
	repo: Text
});
export type Channel = v.InferOutput<typeof Channel>;

export function getUpdateChannel(signal?: AbortSignal) {
	return api(wrapped(Channel), '/api/settings/updates/channel', { signal });
}

export function setUpdateChannel(channel: 'stable' | 'development') {
	return api(
		wrapped(v.optional(v.nullable(v.looseObject({ branch: Text, previous_branch: Text })))),
		'/api/settings/updates/channel',
		{ method: 'POST', body: { channel } }
	);
}

const FileError = v.looseObject({ file: Text, error: Text });
const ServiceError = v.looseObject({ service: Text, error: Text });

export const LastResult = v.looseObject({
	sha: Text,
	saved_at: NullableText,
	failed: v.optional(v.array(FileError), []),
	services_failed: v.optional(v.array(ServiceError), []),
	console_restart_blocked: NullableText
});
export type LastResult = v.InferOutput<typeof LastResult>;

export function getLastUpdateResult(signal?: AbortSignal) {
	return api(wrapped(v.optional(v.nullable(LastResult), null)), '/api/settings/updates/last-result', {
		signal
	});
}

export const BinaryStatus = v.looseObject({
	stale: BoolLike,
	docker_mode: BoolLike,
	detail: Text,
	/** On a Linux host install: the command line's copy is older than the server */
	cli_outdated: BoolLike
});

export function getServerBinaryStatus(signal?: AbortSignal) {
	return api(wrapped(BinaryStatus), '/api/settings/updates/server-binary/status', { signal });
}

export function rebuildServerBinary() {
	return api(wrapped(Any), '/api/settings/updates/server-binary/rebuild', { method: 'POST' });
}

export const UpdateCheck = v.looseObject({
	local_version: Text,
	latest_version: Text,
	remote_sha: NullableText,
	update_available: BoolLike,
	baseline_established: BoolLike,
	commits_behind: Num,
	latest_message: Text,
	latest_committed_at: NullableText,
	docker_sha_unknown: BoolLike,
	deployment_mode: Text,
	docker_image_mode: BoolLike,
	docker_helper: BoolLike,
	docker_update: v.optional(
		v.nullable(
			v.looseObject({
				commands: v.optional(v.array(v.string())),
				images: v.optional(v.array(v.string()))
			})
		)
	)
});
export type UpdateCheck = v.InferOutput<typeof UpdateCheck>;

export function checkForUpdates() {
	return api(wrapped(UpdateCheck), '/api/settings/updates/check');
}

export const Commit = v.looseObject({ sha: Text, message: Text, author: Text, date: NullableText });
export type Commit = v.InferOutput<typeof Commit>;

export const Changes = v.looseObject({
	commits: v.optional(v.array(Commit), []),
	grouped: v.optional(v.record(v.string(), v.optional(v.nullable(v.array(v.unknown())))), {}),
	total_files: Num
});
export type Changes = v.InferOutput<typeof Changes>;

export function getUpdateChanges(sha: string) {
	return api(wrapped(Changes), '/api/settings/updates/changes', { query: { sha } });
}

const CapabilityCheck = v.looseObject({ id: Text, ready: v.optional(v.boolean()), error: Text });
export const Preflight = v.looseObject({
	ready: v.optional(v.nullable(v.boolean()), true),
	docker_helper: BoolLike,
	issues: v.optional(v.array(v.string()), []),
	warnings: v.optional(v.array(v.string()), []),
	/** The free space with the backup counted too: too little is no issue */
	backup_disk: v.optional(
		v.nullable(
			v.looseObject({
				available_bytes: v.optional(v.nullable(v.number()), null),
				minimum_free_bytes: v.optional(v.number(), 0),
				sufficient: v.optional(v.nullable(v.boolean()), null)
			})
		)
	),
	capabilities: v.optional(
		v.nullable(
			v.looseObject({
				groups: v.optional(
					v.record(
						v.string(),
						v.looseObject({
							ready: v.optional(v.boolean()),
							checks: v.optional(v.array(CapabilityCheck), [])
						})
					),
					{}
				)
			})
		)
	)
});
export type Preflight = v.InferOutput<typeof Preflight>;

export function getUpdatePreflight(serverUpdate: { sha: string } | null) {
	return api(wrapped(Preflight), '/api/settings/updates/preflight', {
		query: serverUpdate ? { sha: serverUpdate.sha } : undefined
	});
}

const BuildStep = v.optional(
	v.nullable(
		v.looseObject({ success: v.optional(v.boolean()), error: Text, duration_ms: Num, version: Text })
	)
);

export const InstallResult = v.looseObject({
	applied: v.optional(v.array(v.unknown()), []),
	failed: v.optional(v.array(FileError), []),
	removed: v.optional(v.array(v.unknown()), []),
	services_failed: v.optional(v.array(ServiceError), []),
	needs_console_restart: BoolLike,
	console_restart_blocked: NullableText,
	server_build: BuildStep,
	server_deploy: BuildStep,
	host_updater_requested: BoolLike
});
export type InstallResult = v.InferOutput<typeof InstallResult>;

/** skipRoomCheck tries the backup also when it may not fit */
export function installUpdate(sha: string, backup: boolean, skipRoomCheck = false) {
	return api(wrapped(InstallResult), '/api/settings/updates/install', {
		method: 'POST',
		body: { remote_sha: sha, create_backup: backup, ...(skipRoomCheck ? { skip_room_check: true } : {}) }
	});
}

export const InstallStatus = v.looseObject({
	in_progress: BoolLike,
	local_sha: NullableText,
	last_result: v.optional(
		v.nullable(
			v.looseObject({
				applied: v.optional(v.unknown()),
				failed: v.optional(v.array(FileError), []),
				services_failed: v.optional(v.array(ServiceError), []),
				services_restarted: v.optional(v.array(v.unknown()), []),
				console_restart_blocked: NullableText,
				server_build: BuildStep,
				server_deploy: BuildStep
			})
		)
	)
});
export type InstallStatus = v.InferOutput<typeof InstallStatus>;

export function getInstallStatus() {
	return api(wrapped(InstallStatus), '/api/settings/updates/install-status');
}

const ConsoleStatus = wrapped(v.looseObject({ status: Text, cache_version: Text }));

/** Public liveness probe: answers again once the console process is back */
export function getConsoleStatus() {
	return api(ConsoleStatus, '/api/settings/restart-status', { query: { _: Date.now() } });
}

export const UpdateBackup = v.looseObject({
	/** Has the last rows of a damaged or an emptied table, so it stays */
	holds_lost_rows: BoolLike,
	name: v.string(),
	timestamp: NullableText,
	sha: Text,
	file_count: Num,
	files_backed_up: Num,
	size_bytes: Num
});
export type UpdateBackup = v.InferOutput<typeof UpdateBackup>;

export function listUpdateBackups(signal?: AbortSignal) {
	return api(wrapped(v.array(UpdateBackup)), '/api/settings/updates/backups', { signal });
}

export function restoreUpdateBackup(name: string) {
	return api(wrapped(Any), '/api/settings/updates/restore', {
		method: 'POST',
		body: { backup_name: name }
	});
}

export function deleteUpdateBackup(name: string) {
	return api(wrapped(Any), `/api/settings/updates/backups/${encodeURIComponent(name)}`, {
		method: 'DELETE'
	});
}

export function pruneUpdateBackups(keep: number) {
	return api(
		wrapped(v.looseObject({ deleted: v.optional(v.array(v.unknown()), []) })),
		'/api/settings/updates/backups/prune',
		{ method: 'POST', body: { keep } }
	);
}

export function getBackupRetention(signal?: AbortSignal) {
	return api(wrapped(v.looseObject({ count: Num, source: Text })), '/api/settings/backup/retention', {
		signal
	});
}

export function setBackupRetention(count: number) {
	return api(wrapped(Any), '/api/settings/backup/retention', { method: 'PUT', body: { count } });
}

// ── Email ──

export const SmtpConfig = v.looseObject({
	configured: BoolLike,
	host: Text,
	port: v.optional(v.nullable(NumLike)),
	secure: BoolLike,
	user: Text,
	/** The server's mask (********) when a password is saved, else empty */
	pass: Text,
	from: Text,
	alert_email: Text,
	/** Whether the server's certificate is checked; missing where the console's default applies */
	tls_verify: v.optional(v.boolean())
});
export type SmtpConfig = v.InferOutput<typeof SmtpConfig>;

/** No { success, data } envelope here */
export function getSmtp(signal?: AbortSignal) {
	return api(SmtpConfig, '/api/settings/email/smtp', { signal });
}

export interface SmtpInput {
	host: string;
	port: number;
	secure: boolean;
	user: string;
	/** The mask the server sent keeps the saved password; an empty text removes it */
	pass: string;
	from: string;
	alert_email: string;
	/** Sent back as it was read: the page has no switch for it */
	tls_verify?: boolean;
}

export function saveSmtp(input: SmtpInput) {
	return api(Any, '/api/settings/email/smtp', { method: 'PUT', body: input });
}

/** Connects to the saved mail server; answers 200 with success false when it fails */
export function testSmtp() {
	return api(
		v.looseObject({ success: v.optional(v.boolean(), false), error: Text }),
		'/api/settings/email/smtp/test',
		{ method: 'POST', body: {} }
	);
}

// ── Mails: sender, footer, previews ──

export const MailIdentity = v.looseObject({
	from_name: Text,
	organisation: Text,
	support_email: Text,
	support_url: Text
});
export type MailIdentity = v.InferOutput<typeof MailIdentity>;

const IdentityAnswer = v.looseObject({ identity: MailIdentity, default_from_name: Text });

/** Who the mails say they are from and who runs the server */
export function getMailIdentity(signal?: AbortSignal) {
	return api(IdentityAnswer, '/api/settings/email/identity', { signal });
}

/** A refusal names its field ({error, field}) */
export function saveMailIdentity(input: MailIdentity) {
	return api(IdentityAnswer, '/api/settings/email/identity', { method: 'PUT', body: input });
}

const MailKinds = v.looseObject({
	kinds: v.array(v.looseObject({ kind: v.string(), title: Text })),
	languages: v.optional(v.nullable(v.array(v.looseObject({ code: v.string(), name: Text }))), []),
	default_language: Text
});

/** The mails the console sends, and the languages they come in */
export function getMailKinds(signal?: AbortSignal) {
	return api(MailKinds, '/api/settings/email/previews', { signal });
}

export const MailPreview = v.looseObject({
	kind: Text,
	lang: Text,
	from: Text,
	subject: Text,
	preheader: Text,
	html: Text,
	text: Text
});
export type MailPreview = v.InferOutput<typeof MailPreview>;

/** One mail with the branding of now, its HTML in the light or dark palette */
export function getMailPreview(kind: string, lang: string, scheme: 'light' | 'dark', signal?: AbortSignal) {
	const q = new URLSearchParams({ lang, scheme });
	return api(MailPreview, `/api/settings/email/previews/${encodeURIComponent(kind)}?${q}`, { signal });
}

/** Sends the mail to the signed-in admin's own address */
export function sendMailPreview(kind: string, lang: string) {
	return api(v.looseObject({ to: Text }), `/api/settings/email/previews/${encodeURIComponent(kind)}/send`, {
		method: 'POST',
		body: { lang }
	});
}

const Unsubscribed = v.looseObject({ unsubscribed: v.record(v.string(), v.array(v.string())) });

/** The addresses that turned a notification off, by kind (chat, alert, help) */
export function getUnsubscribed(signal?: AbortSignal) {
	return api(Unsubscribed, '/api/settings/email/unsubscribed', { signal });
}

export function resubscribe(kind: string, address: string) {
	return api(Unsubscribed, '/api/settings/email/unsubscribed/resubscribe', {
		method: 'POST',
		body: { kind, address }
	});
}

// ── Time zones and clock ──

export const ClockSettings = v.looseObject({
	ntp_servers: Text,
	max_skew_ms: v.optional(v.nullable(NumLike)),
	require_synced_clock: v.optional(v.nullable(v.boolean())),
	trust_os_ntp: v.optional(v.nullable(v.boolean())),
	server_timezone: Text
});
export type ClockSettings = v.InferOutput<typeof ClockSettings>;

export function getClockSettings(signal?: AbortSignal) {
	return api(
		v.looseObject({ settings: v.optional(v.nullable(ClockSettings)), docker_mode: BoolLike }),
		'/api/panel/billing/clock/settings',
		{ signal }
	);
}

export function detectTimezone(signal?: AbortSignal) {
	return api(
		v.looseObject({ timezone: Text, common: v.optional(v.array(v.string()), []) }),
		'/api/panel/billing/clock/detect-timezone',
		{ signal }
	);
}

export interface ClockInput {
	ntp_servers: string;
	max_skew_ms: number;
	require_synced_clock: boolean;
	trust_os_ntp: boolean;
	server_timezone: string;
}

export function saveClockSettings(input: ClockInput) {
	return api(
		v.looseObject({
			settings: v.optional(v.nullable(ClockSettings)),
			restart_required: v.optional(v.nullable(RestartItem)),
			docker_mode: BoolLike
		}),
		'/api/panel/billing/clock/settings',
		{ method: 'PUT', body: input }
	);
}

export const TimeSync = v.looseObject({
	synced: BoolLike,
	offset_ms: v.optional(v.nullable(NumLike)),
	ntp_server: Text,
	os_clock_synced: v.optional(v.nullable(v.boolean())),
	last_error: Text
});
export type TimeSync = v.InferOutput<typeof TimeSync>;

export function getTimeSync(signal?: AbortSignal) {
	return api(TimeSync, '/api/panel/billing/timesync/status', { signal });
}

export function checkTimeSync() {
	return api(Any, '/api/panel/billing/timesync/check', { method: 'POST' });
}

// ── Advanced: configuration files ──

export const ConfigFile = v.looseObject({
	id: v.string(),
	path: Text,
	requires_restart: v.optional(v.string(), 'none'),
	can_create: BoolLike,
	exists: BoolLike,
	writable: BoolLike,
	size_bytes: Num,
	mtime: NullableText
});
export type ConfigFile = v.InferOutput<typeof ConfigFile>;

export function listConfigFiles(signal?: AbortSignal) {
	return api(wrapped(v.array(ConfigFile)), '/api/settings/advanced/files', { signal });
}

export const ConfigFileContent = v.looseObject({
	content: Text,
	path: Text,
	size_bytes: Num,
	mtime: NullableText,
	requires_restart: v.optional(v.string(), 'none')
});
export type ConfigFileContent = v.InferOutput<typeof ConfigFileContent>;

export function readConfigFile(id: string) {
	return api(wrapped(ConfigFileContent), `/api/settings/advanced/files/${encodeURIComponent(id)}`);
}

export function saveConfigFile(id: string, content: string) {
	return api(
		v.looseObject({
			data: v.optional(v.looseObject({ backup_path: NullableText })),
			restart_required: v.optional(v.nullable(RestartItem))
		}),
		`/api/settings/advanced/files/${encodeURIComponent(id)}`,
		{ method: 'PUT', body: { content } }
	);
}

// ── Damaged tables of the database ──

const RepairTable = v.looseObject({
	name: v.string(),
	label: v.optional(v.string()),
	loss: v.optional(v.string())
});
export const DatabaseRepair = v.looseObject({
	/** Tables that can't be read; loss says what a core table's loss means */
	damaged: v.array(RepairTable),
	/** Tables with a damaged index only: a repair loses nothing of them */
	index: v.optional(v.array(RepairTable), []),
	/** Why the repair isn't possible here, "" when it is */
	refused: v.optional(v.string(), ''),
	/** Tables the last repair emptied that no restore has filled yet */
	emptied: v.array(RepairTable),
	/** Backups that stay for the rows of the damaged and emptied tables */
	holding_backups: v.optional(v.array(v.object({ file: v.string(), tables: v.array(RepairTable) })), []),
	at: NullableText,
	/** Why the last repair changed nothing, "" when it worked */
	error: v.optional(v.string(), ''),
	/** The server comes back by itself after it stops for the repair */
	restarts: v.optional(v.boolean(), true),
	step_up: v.optional(v.nullable(v.lazy(() => StepUpNeeds)), null),
	kept_file: v.optional(v.nullable(v.object({ path: v.string(), size_bytes: v.number() })), null)
});
export type DatabaseRepair = v.InferOutput<typeof DatabaseRepair>;

export function getDatabaseRepair(signal?: AbortSignal) {
	return api(wrapped(DatabaseRepair), '/api/settings/database/repair', { signal });
}

export function repairDatabase(tables: string[], proof: StepUpProof) {
	return api(wrapped(DatabaseRepair), '/api/settings/database/repair', {
		method: 'POST',
		body: { tables, ...proof }
	});
}

export function deleteDamagedFile() {
	return api(wrapped(DatabaseRepair), '/api/settings/database/repair/file', { method: 'DELETE' });
}

// ── VM Appliance & Docker host updater ──

export const StepUpNeeds = v.looseObject({
	password: BoolLike,
	code: BoolLike,
	passkey: BoolLike,
	app: BoolLike
});
export type StepUpNeeds = v.InferOutput<typeof StepUpNeeds>;

export const ApplianceProgress = v.looseObject({
	action: Text,
	version: Text,
	step: Text,
	started_at: NullableText,
	at: NullableText
});
export type ApplianceProgress = v.InferOutput<typeof ApplianceProgress>;

export const ApplianceResult = v.looseObject({
	from: Text,
	to: Text,
	outcome: Text,
	at: NullableText,
	error: Text,
	/** What the backup before the update could not read; the update stopped for it */
	missing: v.optional(
		v.nullable(v.array(v.looseObject({ name: v.string(), label: Text, reason: Text }))),
		null
	)
});
export type ApplianceResult = v.InferOutput<typeof ApplianceResult>;

export const ApplianceDisk = v.looseObject({
	free_bytes: Num,
	total_bytes: Num,
	status: Text
});

export const ApplianceSSHKey = v.looseObject({
	type: Text,
	fingerprint: Text,
	comment: Text
});

export const ApplianceSSH = v.looseObject({
	available: BoolLike,
	enabled: BoolLike,
	user: Text,
	keys: v.optional(v.array(ApplianceSSHKey), []),
	// Keys that wait for a yes on the VM's screen
	confirm: v.optional(v.array(ApplianceSSHKey), []),
	waiting: BoolLike,
	changed_at: NullableText,
	changed_by: Text,
	error: Text
});
export type ApplianceSSH = v.InferOutput<typeof ApplianceSSH>;

export const ApplianceOSSettings = v.looseObject({
	window_start_hours: Num,
	window_hours: v.optional(NumLike, 3),
	restart: BoolLike
});

export const ApplianceOSStatus = v.looseObject({
	at: NullableText,
	updates: Num,
	security_updates: Num,
	security_since: NullableText,
	last_run: NullableText,
	restart_needed: BoolLike,
	restart_packages: v.optional(v.array(v.string()), []),
	restart_since: NullableText,
	clock_synced: BoolLike,
	read_error: Text
});

export const ApplianceOS = v.looseObject({
	available: BoolLike,
	settings: v.optional(ApplianceOSSettings, { window_start_hours: 3, window_hours: 3, restart: true }),
	status: v.optional(v.nullable(ApplianceOSStatus), null),
	waiting: BoolLike,
	restart_waiting: BoolLike
});
export type ApplianceOS = v.InferOutput<typeof ApplianceOS>;

export const ApplianceView = v.looseObject({
	appliance: BoolLike,
	docker_helper: BoolLike,
	version: Text,
	can_upload: BoolLike,
	request_waiting: BoolLike,
	previous_version: Text,
	progress: v.optional(v.nullable(ApplianceProgress), null),
	last_result: v.optional(v.nullable(ApplianceResult), null),
	disk: v.optional(v.nullable(ApplianceDisk), null),
	ssh: v.optional(ApplianceSSH),
	os: v.optional(ApplianceOS),
	step_up: v.optional(v.nullable(StepUpNeeds), null)
});
export type ApplianceView = v.InferOutput<typeof ApplianceView>;

export interface StepUpProof {
	password?: string;
	code?: string;
}

export function getApplianceState(signal?: AbortSignal) {
	return api(wrapped(ApplianceView), '/api/settings/updates/appliance', { signal });
}

/** acceptMissing: the names of last_result.missing this one update may lack in its backup */
export function installApplianceUpdate(version: string, proof: StepUpProof, acceptMissing: string[] = []) {
	return api(wrapped(ApplianceView), '/api/settings/updates/appliance/install', {
		method: 'POST',
		body: { version, ...proof, ...(acceptMissing.length && { accept_missing: acceptMissing }) }
	});
}

export function goBackAppliance(proof: StepUpProof) {
	return api(wrapped(ApplianceView), '/api/settings/updates/appliance/go-back', {
		method: 'POST',
		body: proof
	});
}

export function saveApplianceSSH(enabled: boolean, keys: string, proof: StepUpProof) {
	return api(wrapped(ApplianceView), '/api/settings/updates/appliance/ssh', {
		method: 'PUT',
		body: { enabled, keys, ...proof }
	});
}

export function saveApplianceOS(settings: {
	window_start_hours: number;
	window_hours: number;
	restart: boolean;
}) {
	return api(wrapped(ApplianceView), '/api/settings/updates/appliance/os', {
		method: 'PUT',
		body: settings
	});
}

export function restartApplianceOS(proof: StepUpProof) {
	return api(wrapped(ApplianceView), '/api/settings/updates/appliance/os/restart', {
		method: 'POST',
		body: proof
	});
}

export async function uploadApplianceBundle(
	file: File,
	proof: StepUpProof,
	acceptMissing: string[] = []
): Promise<ApplianceView> {
	const headers: Record<string, string> = {
		'Content-Type': 'application/x-tar',
		'X-CSRF-Token': getCsrfToken()
	};
	if (proof.password) headers['X-Confirm-Password'] = proof.password;
	if (proof.code) headers['X-Confirm-Code'] = proof.code;
	if (acceptMissing.length) headers['X-Accept-Missing'] = acceptMissing.join(',');
	let res: Response;
	try {
		res = await fetch('/api/settings/updates/appliance/upload', {
			method: 'POST',
			credentials: 'same-origin',
			headers,
			body: file
		});
	} catch {
		throw new ApiError(clientMessages.network, 0);
	}
	const body = await res.json().catch(() => null);
	if (!res.ok) {
		const msg =
			body && typeof body === 'object' && typeof (body as { error?: unknown }).error === 'string'
				? (body as { error: string }).error
				: clientMessages.failed.replace('{status}', String(res.status));
		const code =
			body && typeof body === 'object' && typeof (body as { code?: unknown }).code === 'string'
				? (body as { code: string }).code
				: undefined;
		throw new ApiError(msg, res.status, code ? { code } : undefined);
	}
	return v.parse(wrapped(ApplianceView), body);
}
