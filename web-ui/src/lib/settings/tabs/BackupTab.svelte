<!--
  Server › Backups (/server/backups, server.config; /settings?tab=backup
  leads here). One settings page (PATTERN.md):

    Make a backup     actions: download one, make one now; the warning
                      that a backup holds secrets, once
    Scheduled backups settings: on, how often, time of day, how many to
                      keep, where; the last run and a failure on the group
    Before updates    setting: how many update backups to keep; the list
    Restore           three steps: a file, what to restore, confirm
    What a backup holds now  the server's parts (in, left out and why)
                      and the counts, side by side (settings-pass-2 rule I:
                      no side column, so the rows get the width)
    Danger zone       Delete older update backups now, once there are some

  The settings of both groups are one SettingsDraft saved by the one
  ChangesBar. Downloading, scheduling and restoring full backups is for
  super admins (a backup holds every secret of the server).
-->
<script lang="ts">
	import {
		checkBackup,
		downloadBackup,
		getBackupRetention,
		getBackupSchedule,
		getBackupStats,
		getDatabaseRepair,
		pruneUpdateBackups,
		restoreBackup,
		runScheduledBackup,
		saveBackupSchedule,
		setBackupRetention,
		testBackupDestination,
		type BackupStats,
		type DatabaseRepair,
		type RestoreResult,
		type Schedule,
		type ScheduleStatus,
		type UpdateBackup
	} from '#lib/api/settings-system.ts';
	import { errorText } from '#lib/util/error-text.ts';
	import { formatDateTime, formatWords, formatNumber } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import {
		INTERVALS,
		JSON_RESTORE_ITEMS,
		RESTORE_PARTS,
		DATABASE_PARTS,
		backupErrors,
		backupValues,
		besideEmptied,
		canRestore,
		fileKind,
		lastBackupProblem,
		nextBackup,
		partRows,
		pruneCount,
		restoreFields,
		restoreGaps,
		restoreHint,
		restoreNeedsRestart,
		restoreOutcome,
		restoreSignsOut,
		restoreStep,
		restoredPartLabel,
		savePlan,
		scheduleBody,
		securityWarning,
		tableNames,
		takesTimeOfDay,
		timeOfDayOptions,
		updateKeepFromStored,
		updateKeepToStored,
		withInterval,
		type BackupValues,
		type KeepValue,
		type RestorePart
	} from '#lib/settings-b/backup.ts';
	import DamagedTables from '#lib/settings-b/DamagedTables.svelte';
	import IdFacts, { type IdFact } from '#lib/settings-b/IdFacts.svelte';
	import UpdateBackups from '#lib/settings-b/UpdateBackups.svelte';
	import { onRefresh } from '#lib/shell/page.svelte.ts';
	import { goLogin, holdSignIn } from '#lib/shell/session-guard.svelte.ts';
	import { can, session } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import DangerZone from '#lib/ui/DangerZone.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import FilePicker from '#lib/ui/FilePicker.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Time from '#lib/ui/Time.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import ChangesBar from '#lib/ui/settings/ChangesBar.svelte';
	import KeepCount from '#lib/ui/settings/KeepCount.svelte';
	import SettingRow, { type ValueSource } from '#lib/ui/settings/SettingRow.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import SettingsPage from '#lib/settings/SettingsPage.svelte';
	import { SettingsDraft, saveAndConfirm } from '#lib/ui/settings/draft.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { numberFrom } from '#lib/util/numbers.ts';
	import { saveFile } from '#lib/util/save-file.ts';

	const allowed = can('server.config');
	/** Full backups hold every secret of the server: only super admins download, schedule or restore them */
	const fullBackups = $derived(session.isSuperAdmin);

	type Line = { message: string; tone: 'neutral' | 'ok' | 'error' };
	const NONE: Line = { message: '', tone: 'neutral' };
	const ok = (message: string): Line => ({ message, tone: 'ok' });
	const fail = (err: unknown): Line => ({ message: errorText(err, t('errors.server_error')), tone: 'error' });

	// ── The settings: one draft for the schedule and "Keep update backups" ──

	function intervalLabel(hours: number): string {
		if (hours === 24) return tf('backups_page.every_day', 'Every day');
		if (hours === 168) return tf('backups_page.every_week', 'Every week');
		const known = INTERVALS.find((i) => i.value === hours);
		return known
			? t(known.label)
			: tf('backups_page.every_n_hours', 'Every {count} hours', { count: formatNumber(hours) });
	}
	const destinationLabel = (v: unknown) =>
		v === 'path'
			? tf('backups_page.dest_folder', 'A folder on the server')
			: tf('backups_page.dest_local', 'The NeoDesk data folder');
	const keepLabel = (v: unknown) => {
		const k = v as KeepValue;
		return k.all ? tf('backups_page.keep_all_short', 'all') : String(k.count);
	};

	const draft = new SettingsDraft<BackupValues>(backupValues(null, 0), {
		enabled: { label: tf('backups_page.enabled', 'Make backups on a schedule') },
		interval_hours: {
			label: tf('backups_page.how_often', 'How often'),
			format: (v) => intervalLabel(Number(v))
		},
		time_of_day: {
			label: tf('backups_page.time_of_day', 'Time of day'),
			format: (v) => (v ? String(v) : tf('backups_page.no_set_time', 'No set time'))
		},
		retention_count: { label: t('backup.schedule_retention') },
		destination_type: { label: tf('backups_page.where', 'Where to save'), format: destinationLabel },
		destination_path: { label: tf('backups_page.folder', 'Folder on the server') },
		updateKeep: { label: t('settings.updates_tab.retention_label'), format: keepLabel }
	});
	$effect(() => draft.track());

	const v = $derived(draft.values);
	const errors = $derived(backupErrors(v, tf));
	const scheduleChanged = $derived(savePlan(draft.changes.map((c) => c.field)).schedule);

	let loaded = $state(false);
	let loadError = $state('');
	let savedSchedule = $state.raw<Schedule | null>(null);
	let scheduleStatus = $state.raw<ScheduleStatus | null>(null);
	let serverNext = $state<string | null>(null);
	let timeZone = $state('');
	let keepSource = $state('');
	let savedKeep = $state.raw<KeepValue>(updateKeepFromStored(0));

	/** keepTyped: what is changed and not saved stays as a change */
	async function load(keepTyped = false) {
		try {
			const [info, keep] = await Promise.all([
				fullBackups ? getBackupSchedule() : Promise.resolve(null),
				getBackupRetention()
			]);
			applySchedule(info);
			keepSource = keep.source ?? '';
			savedKeep = updateKeepFromStored(keep.count);
			const typed = keepTyped ? draft.changes : [];
			draft.load(backupValues(info?.schedule, keep.count));
			for (const c of typed) draft.set(c.field as keyof BackupValues & string, c.toValue as never);
			loadError = '';
			loaded = true;
		} catch (err) {
			loadError = errorText(err, t('errors.server_error'));
		}
	}

	/** The settings and counts a restore put back; values from before it are never left to save */
	async function loadRestored() {
		reloadList++;
		void loadStats();
		await load(true);
		if (loadError) loaded = false;
	}

	function applySchedule(info: Awaited<ReturnType<typeof getBackupSchedule>> | null) {
		if (!info) return;
		savedSchedule = info.schedule ?? savedSchedule;
		scheduleStatus = info.status ?? scheduleStatus;
		serverNext = info.next?.at ?? null;
		timeZone = info.next?.time_zone ?? timeZone;
	}

	/** The summary follows the server; the draft keeps what is typed */
	async function refreshSchedule() {
		if (!fullBackups) return;
		try {
			applySchedule(await getBackupSchedule());
		} catch {
			/* the summary keeps the last known state */
		}
	}

	async function save() {
		const refused = Object.values(errors).find(Boolean);
		if (refused) {
			draft.error = refused;
			return;
		}
		const values = $state.snapshot(draft.values) as BackupValues;
		await saveAndConfirm(
			draft,
			async (changes) => {
				const plan = savePlan(changes.map((c) => c.field));
				if (plan.schedule) await saveBackupSchedule(scheduleBody(values));
				if (plan.updateKeep) {
					await setBackupRetention(updateKeepToStored(values.updateKeep));
					savedKeep = values.updateKeep;
					keepSource = 'database';
				}
			},
			{ reload: refreshSchedule }
		);
	}

	const intervalOptions = $derived.by(() => {
		const hours: number[] = INTERVALS.map((i) => i.value);
		if (!hours.includes(v.interval_hours)) hours.push(v.interval_hours);
		return hours.sort((a, b) => a - b).map((h) => ({ value: h, label: intervalLabel(h) }));
	});
	const timeOptions = $derived([
		{ value: '', label: tf('backups_page.no_set_time_long', 'No set time: count from the last backup') },
		...timeOfDayOptions(v.time_of_day).map((h) => ({ value: h, label: h }))
	]);
	const destinationOptions = $derived([
		{ value: 'local' as const, label: destinationLabel('local') },
		{ value: 'path' as const, label: destinationLabel('path') }
	]);
	// The server's time zone: the backup schedule's answer, else the console's
	const zone = $derived(timeZone || session.serverTimeZone);

	const keepSourceLine = $derived.by((): ValueSource | null => {
		if (draft.isChanged('updateKeep')) return null;
		if (keepSource === 'environment')
			return {
				kind: 'environment',
				text: tf(
					'backups_page.keep_from_env',
					'Set in the environment file (BACKUP_RETENTION_COUNT). Saving here overrides it.'
				)
			};
		if (keepSource === 'unset')
			return { kind: 'default', text: tf('backups_page.keep_default', 'Built-in default: keep all.') };
		return null;
	});

	// ── When the next scheduled backup runs ──
	const next = $derived(nextBackup(savedSchedule, serverNext));
	const nextWords = $derived(
		next.kind === 'at'
			? // In the server's zone, with its name: "15 Mar 2026, 02:00 Pacific/Auckland"
				formatDateTime(next.at, { timeZone: zone })
			: next.kind === 'soon'
				? t('settings.side.backup_soon')
				: ''
	);
	const scheduleConsequence = $derived(
		scheduleChanged
			? tf('backups_page.after_save', 'When you save, the next backup runs on the new schedule.')
			: nextWords
				? tf('backups_page.next_is', 'The next backup runs on this schedule: {when}.', { when: nextWords })
				: undefined
	);

	// ── Actions: download, make one now, test the folder ──
	let downloading = $state(false);
	let downloadLine = $state<Line>(NONE);
	let running = $state(false);
	let runLine = $state<Line>(NONE);
	let testing = $state(false);
	let testLine = $state<Line>(NONE);

	async function download() {
		downloading = true;
		downloadLine = NONE;
		try {
			const { blob, filename } = await downloadBackup();
			saveFile(blob, filename);
			downloadLine = ok(t('settings.backup_tab.downloaded', { name: filename }));
		} catch (err) {
			downloadLine = fail(err);
		} finally {
			downloading = false;
		}
	}

	async function runNow() {
		running = true;
		runLine = NONE;
		try {
			const r = await runScheduledBackup();
			runLine = ok(`${t('backup.schedule_run_success')}: ${r?.filename ?? ''}`);
		} catch (err) {
			runLine = fail(err);
		} finally {
			running = false;
			void refreshSchedule();
		}
	}

	async function testDestination() {
		testing = true;
		testLine = NONE;
		try {
			const r = await testBackupDestination({
				destination_type: v.destination_type,
				destination_path: v.destination_path
			});
			testLine = ok(
				tf('backups_page.folder_ok', 'The server can write to {folder}.', { folder: r?.destination ?? '' })
			);
		} catch (err) {
			testLine = fail(err);
		} finally {
			testing = false;
		}
	}

	const savedTo = $derived(
		savedSchedule?.destination_type === 'path' && savedSchedule.destination_path
			? savedSchedule.destination_path
			: destinationLabel('local')
	);

	// ── Update backups: the list, and Delete older update backups now ──
	let updateBackups = $state.raw<UpdateBackup[] | null>(null);
	let reloadList = $state(0);
	let pruning = $state(false);
	const toDelete = $derived(pruneCount(updateBackups ?? [], savedKeep));

	const pruneConsequence = $derived(
		draft.isChanged('updateKeep')
			? tf('backups_page.prune_save_first', 'Save the new number to keep first.')
			: savedKeep.all
				? tf('backups_page.prune_all', '"Keep all update backups" is on, so there is nothing to delete.')
				: toDelete === 0
					? tf(
							'backups_page.prune_none',
							'There are no more than {keep} update backups. Nothing to delete.',
							{
								keep: savedKeep.count
							}
						)
					: tf(
							'backups_page.prune_some',
							'Deletes the {count} oldest update backups and keeps the newest {keep}.',
							{
								count: toDelete,
								keep: savedKeep.count
							}
						)
	);

	async function prune() {
		const keep = savedKeep.count;
		const count = toDelete;
		const yes = await confirm({
			title: tf('backups_page.prune_title', 'Delete older update backups now'),
			message: tf(
				'backups_page.prune_confirm',
				'{count} update backups will be deleted for good: all but the newest {keep}. You cannot put their files back afterwards.',
				{ count: formatNumber(count), keep: formatNumber(keep) }
			),
			confirmLabel: tf('backups_page.prune_button', 'Delete {count} update backups', {
				count: formatNumber(count)
			}),
			danger: true
		});
		if (!yes) return;
		pruning = true;
		try {
			const r = await pruneUpdateBackups(keep);
			toast.success(t('updates.prune_done', { n: formatNumber(r.deleted?.length ?? 0) }));
			reloadList++;
		} catch (err) {
			toast.error(errorText(err, t('errors.server_error')));
		} finally {
			pruning = false;
		}
	}

	// ── Restore: 1 a file, 2 what to restore, 3 confirm ──
	let files = $state<FileList | null>(null);
	let picked = $state.raw<ReadonlySet<RestorePart['field']>>(new Set());
	let restoring = $state(false);
	let restoreLine = $state<Line>(NONE);
	let result = $state.raw<RestoreResult | null>(null);
	let confirming = $state(false);
	/** What the chosen backup lacks, read before the question */
	let gaps = $state.raw<Awaited<ReturnType<typeof checkBackup>> | null>(null);
	let checking = $state(false);
	let withoutAccounts = $state(false);

	const file = $derived(files?.[0] ?? null);
	const kind = $derived(fileKind(file?.name));
	const step = $derived(restoreStep(kind, confirming));
	// ── Damaged tables, and what a repair emptied ──
	let repair = $state.raw<DatabaseRepair | null>(null);
	let onlyEmptied = $state(true);
	const emptied = $derived(repair?.emptied ?? []);
	/** Of the database only the tables a repair emptied: the parts with all of it don't count */
	const filling = $derived(kind === 'archive' && onlyEmptied && emptied.length > 0);
	const chosen = $derived(filling ? besideEmptied(picked) : picked);
	const choices = $derived(chosen.size + (filling ? 1 : 0));
	async function loadRepair() {
		if (!fullBackups) return;
		repair = await getDatabaseRepair().catch(() => null);
	}

	const hint = $derived(restoreHint(kind, choices));
	const startable = $derived(canRestore(kind, choices));
	const confirmItems = $derived(
		kind === 'json'
			? JSON_RESTORE_ITEMS.map((k) => t(k))
			: RESTORE_PARTS.filter((p) => chosen.has(p.field)).map((p) => t(p.label))
	);
	/** The database is chosen and the backup has no accounts: the restore needs a yes of its own */
	const noAccounts = $derived(
		chosen.has('restore_database') && kind === 'archive' && !!gaps?.missing.includes('users')
	);
	const fileError = $derived(kind === 'invalid' ? t('backup.invalid_format') : '');

	/** A new file starts without the last result */
	function fileChosen() {
		result = null;
		restoreLine = NONE;
	}

	function togglePart(field: RestorePart['field'], on: boolean) {
		// A new set each time: picked is replaced, never changed in place
		// eslint-disable-next-line svelte/prefer-svelte-reactivity
		const nextSet = new Set(picked);
		if (on) nextSet.add(field);
		else nextSet.delete(field);
		picked = nextSet;
	}

	/** Ask before the restore, with what the backup lacks when tables are chosen */
	async function review() {
		if (!file) return;
		gaps = null;
		withoutAccounts = false;
		restoreLine = NONE;
		if (kind === 'archive' && (chosen.has('restore_database') || chosen.has('restore_go_db'))) {
			checking = true;
			try {
				gaps = await checkBackup(file);
			} catch (err) {
				restoreLine = fail(err);
				return;
			} finally {
				checking = false;
			}
		}
		confirming = true;
	}

	async function restore() {
		confirming = false;
		if (!file || !startable) return;
		restoring = true;
		restoreLine = NONE;
		// The restore ends this session too: its result shows before the sign-in page
		const letGo = holdSignIn();
		try {
			result = await restoreBackup(file, {
				...restoreFields(kind === 'archive' ? chosen : new Set()),
				...(filling && { restore_emptied: true }),
				...(noAccounts && withoutAccounts ? { allow_missing_accounts: true } : {})
			});
			const outcome = restoreOutcome(result, kind === 'archive' ? chosen : new Set());
			if (filling && !result.signed_out) void loadRepair();
			if (result.signed_out) signInAgain = letGo;
			else void loadRestored();
			restoreLine =
				outcome === 'ok'
					? ok(t(result.signed_out ? 'backup.restored' : 'backup.restore_success'))
					: {
							message:
								outcome === 'none'
									? t('settings.backup_tab.restore_nothing')
									: t('settings.backup_tab.restore_partial'),
							tone: 'error'
						};
		} catch (err) {
			restoreLine = fail(err);
		} finally {
			restoring = false;
			if (!signInAgain) letGo();
		}
	}

	/** Set once a restore signed everyone out: its result waits for "Sign in" */
	let signInAgain = $state.raw<(() => void) | null>(null);

	// ── Summary: what a backup holds now ──
	let stats = $state.raw<BackupStats | null>(null);
	let statsError = $state('');

	async function loadStats() {
		try {
			stats = await getBackupStats();
			statsError = '';
		} catch (err) {
			statsError = errorText(err, t('errors.server_error'));
		}
	}

	const parts = $derived(partRows(stats, t));
	const partsIn = $derived(parts.filter((p) => p.included));
	const partsOut = $derived(parts.filter((p) => !p.included));
	const num = (n: number | undefined) => (stats ? formatNumber(n ?? 0) : undefined);
	const countFacts = $derived<IdFact[]>([
		{ id: 'backup-stat-users', label: t('backup.stat_users'), value: num(stats?.users) },
		{ id: 'backup-stat-settings', label: t('backup.stat_settings'), value: num(stats?.settings) },
		{ id: 'backup-stat-folders', label: t('backup.stat_folders'), value: num(stats?.folders) },
		{
			id: 'backup-stat-groups',
			label: t('backup.stat_groups'),
			value: stats ? formatNumber((stats.user_groups ?? 0) + (stats.device_groups ?? 0)) : undefined
		},
		{
			id: 'backup-stat-strategies',
			label: t('settings.backup_tab.stat_strategies'),
			value: num(stats?.strategies)
		},
		{
			id: 'backup-stat-uploads',
			label: t('settings.backup_tab.stat_uploads'),
			value: num(stats?.components.uploads)
		},
		{
			id: 'backup-stat-backend',
			label: t('settings.backup_tab.stat_backend'),
			value: stats
				? stats.backend === 'neodesk'
					? t('settings.backup_tab.backend_neodesk')
					: 'RustDesk'
				: undefined
		},
		{
			id: 'backup-stat-database',
			label: t('backup.stat_database'),
			value: stats ? (stats.db_type === 'postgres' ? 'PostgreSQL' : 'SQLite') : undefined
		}
	]);
	const lastProblem = $derived(lastBackupProblem(scheduleStatus, t, (at) => formatDateTime(at)));
	/** The group's state, beside its heading: when the last scheduled backup ran */
	const lastRunWords = $derived(
		scheduleStatus?.last_success_at
			? tf('backups_page.last_run', 'Last scheduled backup: {when}', {
					when: formatDateTime(scheduleStatus.last_success_at)
				})
			: v.enabled || savedSchedule?.enabled
				? tf('backups_page.last_run_none', 'No scheduled backup yet')
				: undefined
	);

	$effect(() => {
		if (!allowed) return;
		void loadStats();
		void loadRepair();
		void load();
		return onRefresh(() => {
			void loadStats();
			void loadRepair();
			void refreshSchedule();
		});
	});

	const sections = $derived([
		{ id: 'backup-create', label: tf('backups_page.make_title', 'Make a backup') },
		...(fullBackups
			? [{ id: 'scheduled-backup-panel', label: tf('backups_page.schedule_title', 'Scheduled backups') }]
			: []),
		{ id: 'update-backups-panel', label: tf('backups_page.updates_title', 'Before updates') },
		...(fullBackups ? [{ id: 'backup-restore', label: t('settings.backup_tab.restore_title') }] : []),
		{ id: 'backup-contents', label: tf('backups_page.holds_title', 'What a backup holds now') }
	]);
</script>

<SettingsPage
	id="server-backups"
	title={t('nav.server_backups')}
	description={tf(
		'backups_page.purpose',
		'Copies of everything this server needs: made on a schedule, before each update, or by hand. Restore one here.'
	)}
	need="server.config"
	{sections}
>
	{#if repair}
		<DamagedTables {repair} onchange={(next) => (repair = next)} />
	{/if}

	<SettingsGroup
		id="backup-create"
		title={tf('backups_page.make_title', 'Make a backup')}
		description={tf(
			'backups_page.make_note_short',
			'One .tar.gz file. You can restore it on this server or on a new one.'
		)}
	>
		{#snippet note()}
			{#if fullBackups && stats}
				<Notice id="backup-secrets-warning" tone="warning" message={securityWarning(stats, t)} />
			{/if}
		{/snippet}
		{#if !fullBackups}
			<div class="group-pad">
				<Notice id="backup-super-admin-only" message={t('settings.backup_tab.super_admin_only')} />
			</div>
		{:else}
			<div class="action-row">
				<div class="action-text">
					<p class="action-name">{tf('backups_page.download_title', 'Download a backup')}</p>
					<p class="action-help" id="backup-download-help">
						{tf('backups_page.download_help', 'Makes a backup and saves it on this computer.')}
					</p>
				</div>
				<div class="action-end">
					<Button
						id="backup-download-btn"
						variant={draft.dirty ? 'secondary' : 'primary'}
						icon="download"
						busy={downloading}
						aria-describedby="backup-download-help"
						onclick={download}>{downloading ? t('backup.creating') : t('backup.download')}</Button
					>
					<FormStatus message={downloadLine.message} tone={downloadLine.tone} />
				</div>
			</div>
			<div class="action-row">
				<div class="action-text">
					<p class="action-name">{t('settings.backup_tab.run_now')}</p>
					<p class="action-help" id="backup-run-help">
						{tf(
							'backups_page.run_help',
							'Saves one on the server, in the place for scheduled backups: {folder}. The oldest beyond the number to keep are deleted.',
							{ folder: savedTo }
						)}
					</p>
				</div>
				<div class="action-end">
					<Button
						id="scheduled-backup-run-btn"
						busy={running}
						aria-describedby="backup-run-help"
						onclick={runNow}>{running ? t('backup.creating') : t('settings.backup_tab.run_now')}</Button
					>
					<FormStatus message={runLine.message} tone={runLine.tone} />
				</div>
			</div>
		{/if}
	</SettingsGroup>

	{#if !loaded}
		{#if loadError}
			<States kind="error" message={loadError} onretry={() => void load()} />
		{:else}
			<States kind="loading" />
		{/if}
	{:else}
		{#if fullBackups}
			<SettingsGroup
				id="scheduled-backup-panel"
				title={tf('backups_page.schedule_title', 'Scheduled backups')}
				description={tf(
					'backups_page.schedule_note',
					'The server makes a full backup on its own and checks that it can be read back.'
				)}
				consequence={scheduleConsequence}
				status={lastRunWords}
			>
				{#snippet note()}
					{#if lastProblem}
						<p class="state-error" id="scheduled-backup-error">{lastProblem}</p>
					{/if}
				{/snippet}
				<SettingRow
					id="scheduled-backup-enabled"
					label={tf('backups_page.enabled', 'Make backups on a schedule')}
					checked={v.enabled}
					onchange={(on) => draft.set('enabled', on)}
					changed={draft.isChanged('enabled')}
				/>
				<div id="scheduled-backup-details" hidden={!v.enabled}>
					<SettingRow
						id="scheduled-backup-interval"
						label={tf('backups_page.how_often', 'How often')}
						help={tf(
							'backups_page.how_often_help',
							'Daily and weekly backups can run at a time of day. Every other choice counts from the last backup.'
						)}
						changed={draft.isChanged('interval_hours')}
					>
						{#snippet control(f)}
							<Select
								id={f.id}
								describedby={f.describedby}
								options={intervalOptions}
								value={v.interval_hours}
								onchange={(e) => {
									const n = withInterval(v.time_of_day, Number(e.currentTarget.value));
									draft.set('interval_hours', n.interval_hours);
									if (n.time_of_day !== v.time_of_day) draft.set('time_of_day', n.time_of_day);
								}}
							/>
						{/snippet}
					</SettingRow>
					<div class="shown-when" hidden={!takesTimeOfDay(v.interval_hours)}>
						<SettingRow
							id="scheduled-backup-time"
							label={tf('backups_page.time_of_day', 'Time of day')}
							help={tf(
								'backups_page.time_help',
								"In the server's time zone ({zone}). With no set time, the next backup counts from the last one.",
								{ zone }
							)}
							changed={draft.isChanged('time_of_day')}
						>
							{#snippet control(f)}
								<Select
									id={f.id}
									describedby={f.describedby}
									options={timeOptions}
									value={v.time_of_day}
									onchange={(e) => draft.set('time_of_day', e.currentTarget.value)}
								/>
							{/snippet}
						</SettingRow>
					</div>
					<SettingRow
						id="scheduled-backup-retention"
						label={t('backup.schedule_retention')}
						help={tf(
							'backups_page.keep_help',
							'From 1 to 365. After each backup, the oldest beyond this number are deleted.'
						)}
						changed={draft.isChanged('retention_count')}
						error={errors.retention_count}
					>
						{#snippet control(f)}
							<Input
								id={f.id}
								describedby={f.describedby}
								invalid={f.invalid}
								type="number"
								width="short"
								min="1"
								max="365"
								step="1"
								value={v.retention_count ?? ''}
								oninput={(e) => draft.set('retention_count', numberFrom(e))}
							/>
						{/snippet}
					</SettingRow>
					<SettingRow
						id="scheduled-backup-destination-type"
						label={tf('backups_page.where', 'Where to save')}
						help={tf(
							'backups_page.where_help',
							'The NeoDesk data folder, or a folder of your own. A network share must be mounted by the operating system first.'
						)}
						changed={draft.isChanged('destination_type')}
					>
						{#snippet control(f)}
							<div class="inline-controls">
								<Select
									id={f.id}
									describedby={f.describedby}
									options={destinationOptions}
									value={v.destination_type}
									onchange={(e) =>
										draft.set('destination_type', e.currentTarget.value === 'path' ? 'path' : 'local')}
								/>
								<Button id="scheduled-backup-test-btn" busy={testing} onclick={testDestination}
									>{tf('backups_page.test_folder', 'Test the folder')}</Button
								>
							</div>
							<FormStatus message={testLine.message} tone={testLine.tone} />
						{/snippet}
					</SettingRow>
					<div class="shown-when" hidden={v.destination_type !== 'path'}>
						<SettingRow
							id="scheduled-backup-path"
							label={tf('backups_page.folder', 'Folder on the server')}
							help={tf(
								'backups_page.folder_help',
								'The full path, for example /mnt/backups. The NeoDesk program folder cannot be used.'
							)}
							changed={draft.isChanged('destination_path')}
							error={errors.destination_path}
						>
							{#snippet control(f)}
								<Input
									id={f.id}
									describedby={f.describedby}
									invalid={f.invalid}
									class="mono"
									spellcheck="false"
									value={v.destination_path}
									oninput={(e) => draft.set('destination_path', e.currentTarget.value)}
								/>
							{/snippet}
						</SettingRow>
					</div>
				</div>
			</SettingsGroup>
		{/if}

		<SettingsGroup
			id="update-backups-panel"
			title={tf('backups_page.updates_title', 'Before updates')}
			description={t('settings.updates_tab.backups_note')}
			consequence={tf('backups_page.updates_consequence', 'A new number applies after the next update.')}
		>
			<SettingRow
				id="backup-retention-input"
				label={t('settings.updates_tab.retention_label')}
				help={tf(
					'backups_page.update_keep_help',
					'These are separate from full backups. After each update the oldest beyond this number are deleted.'
				)}
				group
				changed={draft.isChanged('updateKeep')}
				source={keepSourceLine}
			>
				{#snippet control(f)}
					<KeepCount
						id="backup-retention"
						labelledby={f.labelledby}
						describedby={f.describedby}
						all={v.updateKeep.all}
						count={v.updateKeep.count}
						onchange={(k) => draft.set('updateKeep', k)}
						allLabel={tf('backups_page.keep_all_updates', 'Keep all update backups')}
						countLabel={tf('backups_page.keep_this_many', 'Keep this many')}
						error={errors.updateKeep}
					/>
				{/snippet}
			</SettingRow>
			<UpdateBackups reload={reloadList} onlist={(list) => (updateBackups = list)} />
		</SettingsGroup>
	{/if}

	{#if fullBackups}
		<SettingsGroup
			id="backup-restore"
			title={t('settings.backup_tab.restore_title')}
			description={tf(
				'backups_page.restore_note',
				'Put data from a backup file back on this server. You choose what, and nothing changes before you confirm.'
			)}
		>
			<ol class="restore-steps">
				<li class="restore-step" aria-current={step === 'file' ? 'step' : undefined}>
					<h3 class="step-title">
						<span class="step-n" aria-hidden="true">1</span>{tf(
							'backups_page.step_file',
							'Choose a backup file'
						)}
					</h3>
					<div class="step-body">
						<label class="step-label" for="restore-file-input">{t('settings.backup_tab.restore_file')}</label>
						<FilePicker
							id="restore-file-input"
							describedby="restore-file-hint"
							accept=".gz,.tar.gz,.json"
							aria-controls="restore-options"
							invalid={!!fileError}
							bind:files
							onchange={fileChosen}
						/>
						<p class="step-help" id="restore-file-hint">{t('settings.backup_tab.restore_file_hint')}</p>
						{#if fileError}<p class="step-error" role="alert">{fileError}</p>{/if}
					</div>
				</li>
				<li class="restore-step" aria-current={step === 'parts' ? 'step' : undefined}>
					<h3 class="step-title">
						<span class="step-n" aria-hidden="true">2</span>{tf(
							'backups_page.step_parts',
							'Choose what to restore'
						)}
					</h3>
					<div class="step-body">
						<fieldset id="restore-options" class="restore-options" hidden={kind !== 'archive'}>
							<legend class="sr-only">{t('settings.backup_tab.restore_what')}</legend>
							{#if emptied.length}
								<Checkbox
									id="restore-only-emptied"
									label={t('backups_page.only_emptied')}
									hint={t('backups_page.only_emptied_hint', {
										tables: tableNames(emptied)
									})}
									bind:checked={onlyEmptied}
								/>
							{/if}
							{#each RESTORE_PARTS as part (part.field)}
								<Checkbox
									id={part.id}
									label={t(part.label)}
									hint={t(part.desc)}
									checked={chosen.has(part.field)}
									disabled={filling && DATABASE_PARTS.has(part.field)}
									onchange={(e) => togglePart(part.field, e.currentTarget.checked)}
								/>
							{/each}
						</fieldset>
						{#if kind === 'json'}
							<Notice message={t('settings.backup_tab.restore_json_note')} />
						{/if}
						{#if hint}
							<p class="step-help" role="status">{t(hint)}</p>
						{/if}
						{#if kind === 'archive' || kind === 'json'}
							<div class="inline-controls">
								<Button
									id="restore-start-btn"
									disabled={!startable}
									busy={restoring || checking}
									onclick={() => void review()}
									>{restoring
										? t('settings.backup_tab.restoring')
										: tf('backups_page.review', 'Review and restore…')}</Button
								>
								<FormStatus message={restoreLine.message} tone={restoreLine.tone} />
							</div>
						{/if}
					</div>
				</li>
				<li class="restore-step" aria-current={step === 'confirm' ? 'step' : undefined}>
					<h3 class="step-title">
						<span class="step-n" aria-hidden="true">3</span>{tf('backups_page.step_confirm', 'Confirm')}
					</h3>
					<div class="step-body">
						<p class="step-help">
							{tf(
								'backups_page.step_confirm_help',
								'The console names what will be replaced and what is lost. Nothing changes before you confirm.'
							)}
						</p>
					</div>
				</li>
			</ol>
			{#if result && !signInAgain}
				<div class="group-pad">{@render restoreFacts(result)}</div>
			{/if}
		</SettingsGroup>
	{/if}

	<SettingsGroup
		id="backup-contents"
		title={tf('backups_page.holds_title', 'What a backup holds now')}
		description={tf('backups_page.holds_note', 'As this server would write it now, on this kind of install.')}
	>
		{#if statsError}
			<div class="group-pad"><Status tone="danger" label={statsError} /></div>
		{:else if !stats}
			<div class="group-pad"><States kind="loading" /></div>
		{:else}
			<div class="contents">
				{#if partsIn.length}
					<div class="contents-part">
						<h3 class="parts-title">{tf('backups_page.parts_in', 'In a backup')}</h3>
						<ul class="parts">
							{#each partsIn as p (p.id)}
								<li id={`backup-part-${p.id}`} class="part is-in">
									<span class="part-mark" aria-hidden="true">✓</span>
									<span>{p.label}</span>
								</li>
							{/each}
						</ul>
					</div>
				{/if}
				{#if partsOut.length}
					<div class="contents-part">
						<h3 class="parts-title">{tf('backups_page.parts_out', 'Left out')}</h3>
						<ul class="parts">
							{#each partsOut as p (p.id)}
								<li id={`backup-part-${p.id}`} class="part is-out">
									<span>{p.label}</span>
									<span class="part-reason">{p.reason}</span>
								</li>
							{/each}
						</ul>
					</div>
				{/if}
				<div class="contents-part">
					<h3 class="parts-title">{tf('backups_page.counts', 'Counts')}</h3>
					<IdFacts items={countFacts} label={tf('backups_page.counts', 'Counts')} />
				</div>
			</div>
		{/if}
	</SettingsGroup>

	{#if loaded && updateBackups?.length}
		<div id="backup-danger">
			<DangerZone
				title={tf('backups_page.danger_title', 'Danger zone')}
				rows={[
					{
						title: tf('backups_page.prune_title', 'Delete older update backups now'),
						consequence: pruneConsequence,
						action: tf('backups_page.prune_action', 'Delete older update backups…'),
						disabled: toDelete === 0 || draft.isChanged('updateKeep'),
						busy: pruning,
						onclick: () => void prune()
					}
				]}
			/>
		</div>
	{/if}

	{#snippet bar()}<ChangesBar {draft} onsave={save} />{/snippet}
</SettingsPage>

{#snippet restoreFacts(result: RestoreResult)}
	{@const restored = result.restored.filter((p) => !result.filled.some((x) => x.table === p))}
	<div class="restore-result" id="restore-result">
		{#each result.filled as x (x.table)}
			<p>
				{t(x.kept_count ? 'backups_page.filled_rows_kept' : 'backups_page.filled_rows', {
					table: x.label || x.table,
					added: formatNumber(x.added_count),
					kept: formatNumber(x.kept_count)
				})}
			</p>
		{/each}
		{#if restored.length || result.skipped.length || result.backed_up_at}
			<dl class="facts">
				{#if restored.length}
					<dt>{t('backup.restored')}</dt>
					<dd>{restored.map((p) => restoredPartLabel(p, t)).join(', ')}</dd>
				{/if}
				{#if result.skipped.length}
					<dt>{t('backup.skipped')}</dt>
					<dd>{result.skipped.map((p) => restoredPartLabel(p, t)).join(', ')}</dd>
				{/if}
				{#if result.backed_up_at}
					<dt>{t('backup.backup_date')}</dt>
					<dd><Time value={result.backed_up_at} relative={false} /></dd>
				{/if}
			</dl>
		{/if}
		{#if restoreGaps(result, t)}
			<Notice tone="warning" message={restoreGaps(result, t)} />
		{/if}
		{#if result.warnings.length}
			<Notice tone="warning">
				{#each result.warnings as w, i (i)}<p>{w}</p>{/each}
			</Notice>
		{/if}
		{#if result.requires_restart}
			<Notice tone="warning" message={t('backup.restart_required')} />
		{/if}
	</div>
{/snippet}

{#if result && signInAgain}
	<Dialog title={t('settings.backup_tab.restore_title')} blocking>
		{#if restoreLine.tone === 'error'}<p>{restoreLine.message}</p>{/if}
		{@render restoreFacts(result)}
		{#if result.accounts_back.length}
			<Notice
				tone="warning"
				message={tf(
					'backups_page.restored_accounts',
					'These accounts had been deleted on this server. They are back, but disabled, and you can enable them: {names}',
					{ names: formatWords(result.accounts_back) }
				)}
			/>
		{/if}
		{#if result.accounts_back_enabled.length}
			<Notice
				tone="warning"
				message={tf(
					'backups_page.restored_accounts_enabled',
					'These accounts had been deleted on this server. They are back and can sign in: {names}',
					{ names: formatWords(result.accounts_back_enabled) }
				)}
			/>
		{/if}
		{#if result.org_accounts_back.length}
			<Notice
				tone="warning"
				message={tf(
					'backups_page.restored_org_accounts',
					'These accounts of organizations had been deleted on this server. They are back without a password. To let one sign in, set a new one with neodesk organizations user-set ORG-ID USER-ID -f password=...: {names}',
					{ names: formatWords(result.org_accounts_back) }
				)}
			/>
		{/if}
		{#if !result.compared}
			<Notice
				tone="warning"
				message={tf(
					'backups_page.restored_unknown',
					'This server does not know what was revoked or disabled after the backup was made. Check the API tokens, accounts, invites and device tokens.'
				)}
			/>
		{/if}
		<p>{tf('backups_page.restored_signed_out', 'Everyone is signed out. Sign in again to go on.')}</p>
		{#if !result.compared}
			<p>
				{tf(
					'backups_page.restored_no_way_in',
					'If no account from the backup can sign in, set a new password on the server itself: neodesk-server reset-password'
				)}
			</p>
		{/if}
		{#snippet footer()}
			<Button
				variant="primary"
				onclick={() => {
					signInAgain?.();
					goLogin(null);
				}}>{t('auth.login')}</Button
			>
		{/snippet}
	</Dialog>
{/if}

{#if confirming && file}
	<Dialog title={t('settings.backup_tab.confirm_title')} onclose={() => (confirming = false)}>
		{#if filling}
			<p>{t('backups_page.confirm_emptied', { file: file.name, tables: tableNames(emptied) })}</p>
		{/if}
		{#if confirmItems.length}
			<p>{t('settings.backup_tab.confirm_intro', { file: file.name })}</p>
			<ul class="confirm-list">
				{#each confirmItems as item, i (i)}<li>{item}</li>{/each}
			</ul>
			<p>
				{tf(
					'backups_page.confirm_lost',
					'What is on this server now in these parts and not in the backup is lost, for example accounts or settings added since the backup was made.'
				)}
			</p>
		{/if}
		{#if restoreSignsOut(kind, chosen)}
			<p>
				{tf(
					'backups_page.confirm_signed_out',
					'Everyone is signed out. What this server knows as revoked, disabled or used stays that way: API tokens, accounts, invites and device tokens. Links to set a password have to be sent again.'
				)}
			</p>
			{#if chosen.has('restore_database') && !noAccounts}
				<p>
					{tf(
						'backups_page.confirm_accounts',
						'Sign in afterwards with an account and password from the backup. If the backup was made on this server, your own account stays as it is now.'
					)}
				</p>
			{/if}
		{/if}
		{#if confirmItems.length}<p>{t('settings.backup_tab.confirm_undo')}</p>{/if}
		{#if restoreGaps(gaps, t)}
			<Notice tone="warning" message={restoreGaps(gaps, t)} />
		{/if}
		{#if noAccounts}
			<Checkbox
				id="restore-without-accounts"
				label={t('backups_page.restore_without_accounts')}
				bind:checked={withoutAccounts}
			/>
		{/if}
		{#if restoreNeedsRestart(kind, chosen)}
			<Notice tone="warning" message={t('backup.restart_required')} />
		{/if}
		{#snippet footer()}
			<Button onclick={() => (confirming = false)}>{t('actions.cancel')}</Button>
			<Button
				variant={confirmItems.length ? 'danger' : 'primary'}
				disabled={noAccounts && !withoutAccounts}
				onclick={restore}>{t('settings.backup_tab.confirm_button')}</Button
			>
		{/snippet}
	</Dialog>
{/if}

<style>
	/* What "Only the tables the repair emptied" excludes */
	.restore-options :global(label:has(input:disabled)) {
		color: var(--text-muted);
		cursor: default;
	}
	/* In a backup, left out and the counts side by side where there is room */
	.contents {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(16rem, 1fr));
		gap: var(--space-4) var(--space-6);
		padding: var(--space-3) var(--row-pad-x);
	}
	.contents-part {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		min-width: 0;
	}
	.parts {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.part {
		display: flex;
		flex-wrap: wrap;
		gap: 0 var(--space-2);
		min-width: 0;
	}
	.part-mark {
		color: var(--success);
	}
	.part.is-out > span:first-child {
		color: var(--text-muted);
	}
	.part-reason {
		flex-basis: 100%;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.parts-title {
		margin: 0;
		font-size: var(--text-sm);
		font-weight: 600;
	}
	.state-error {
		margin: 0;
		color: var(--danger);
	}

	.group-pad {
		padding: var(--space-3) var(--row-pad-x);
	}
	.action-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2) var(--space-4);
		padding: var(--space-3) var(--row-pad-x);
		border-bottom: 1px solid var(--rule);
	}
	.action-text {
		flex: 1 1 280px;
		min-width: 0;
	}
	.action-text p {
		margin: 0;
	}
	.action-name {
		font-weight: var(--strong);
	}
	.action-help {
		max-width: var(--measure);
		color: var(--text-muted);
		font-size: var(--text-sm);
		overflow-wrap: anywhere;
	}
	.action-end {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
	/* Wide: the action's button in the settings' control column, lined up with the controls below */
	@container settings-rows (min-width: 900px) {
		.action-row {
			display: grid;
			grid-template-columns: minmax(0, 1fr) var(--setting-control-w, 30rem);
		}
	}
	.inline-controls {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
	#scheduled-backup-details[hidden],
	.shown-when[hidden] {
		display: none;
	}

	.restore-steps {
		display: flex;
		flex-direction: column;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.restore-step {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		padding: var(--space-3) var(--row-pad-x);
		border-bottom: 1px solid var(--rule);
		border-inline-start: 3px solid transparent;
	}
	.restore-step[aria-current='step'] {
		border-inline-start-color: var(--accent);
	}
	.step-title {
		display: flex;
		align-items: center;
		gap: var(--space-2);
		margin: 0;
		font-size: var(--text-base);
		font-weight: 600;
	}
	.step-n {
		display: inline-grid;
		place-items: center;
		width: 1.5rem;
		height: 1.5rem;
		border: 1px solid var(--border);
		border-radius: 50%;
		font-size: var(--text-sm);
	}
	.restore-step[aria-current='step'] .step-n {
		border-color: var(--accent);
		color: var(--accent);
	}
	.step-body {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		padding-inline-start: calc(1.5rem + var(--space-2));
		min-width: 0;
	}
	.step-label {
		font-weight: var(--strong);
	}
	.step-help {
		margin: 0;
		max-width: var(--measure);
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.step-error {
		margin: 0;
		color: var(--danger);
		font-size: var(--text-sm);
	}
	.restore-options {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		margin: 0;
		padding: 0;
		border: 0;
	}
	.restore-options[hidden] {
		display: none;
	}
	.restore-result {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
	.confirm-list {
		margin: var(--space-2) 0;
		padding-inline-start: 1.25em;
	}
	@media (max-width: 480px) {
		.step-body {
			padding-inline-start: 0;
		}
	}
</style>
