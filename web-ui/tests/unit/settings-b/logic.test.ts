// @vitest-environment node
/**
 * Settings B's rules without a DOM: time zones and the billing period,
 * backup restore steps and the next scheduled backup, update checks and
 * install results, configuration file groups, translation rows.
 */
import fs from 'node:fs';
import path from 'node:path';
import { describe, expect, test } from 'vitest';
import type { ConfigFile } from '../../../src/lib/api/settings-system.ts';
import {
	groupFiles,
	isDirty,
	newFileText,
	restartHintKey,
	showsRestart
} from '../../../src/lib/settings-b/advanced.ts';
import {
	canRestore,
	fileKind,
	nextBackup,
	restoreFields,
	restoreHint,
	restoreNeedsRestart,
	restoreOutcome,
	restoreSignsOut,
	restoredPartLabel
} from '../../../src/lib/settings-b/backup.ts';
import {
	buildRows,
	clampCoverage,
	codeFromHash,
	filterRows,
	languageStatus,
	missingAreas,
	showsReviewNote
} from '../../../src/lib/settings-b/languages.ts';
import {
	chosenZone,
	serversGiven,
	skewValid,
	zoneChoices,
	zoneLabel,
	zoneNow
} from '../../../src/lib/settings-b/time.ts';
import { zoneOffset } from '#lib/i18n/format.ts';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';
import {
	awaitRestart,
	buildTools,
	channelRepo,
	channelSourceKey,
	checkState,
	componentRows,
	currentStep,
	goVersionNumber,
	hasServerUpdate,
	hasUpdateFailures,
	installBlocked,
	isDockerMode,
	isRecoverableDisconnect,
	needsReload,
	preflightNotice,
	preflightWarningKey,
	progressPercent,
	recoveredResult,
	retentionValid,
	shaMatches,
	toolchainWillInstall
} from '../../../src/lib/settings-b/updates.ts';

describe('time zones', () => {
	const winter = new Date('2026-01-15T12:00:00Z');

	test('offset of a zone, UTC for UTC, nothing for an unknown name', () => {
		expect(zoneOffset('Europe/Berlin', winter)).toBe('UTC+01:00');
		expect(zoneOffset('Asia/Kolkata', winter)).toBe('UTC+05:30');
		expect(zoneOffset('UTC', winter)).toMatch(/^UTC(\+00:00)?$/);
		expect(zoneOffset('Mars/Olympus', winter)).toBe('');
		expect(zoneOffset('', winter)).toBe('');
	});

	test('choices: known zones, the server list and the saved zone, plain names first, unknown names left out', () => {
		const list = zoneChoices('Europe/Warsaw', ['Bad/Zone', 'America/New_York']);
		expect(list[0]).toBe('UTC');
		expect(list).toContain('Europe/Warsaw');
		expect(list).toContain('America/New_York');
		expect(list).not.toContain('Bad/Zone');
		const regional = list.filter((z) => z.includes('/'));
		expect(regional).toEqual([...regional].sort());
	});

	test('label with the offset, underscores as spaces', () => {
		expect(zoneLabel('America/New_York', winter)).toBe('America/New York (UTC-05:00)');
	});

	test('the custom name wins over the pick', () => {
		expect(chosenZone('  Europe/Paris ', 'UTC')).toBe('Europe/Paris');
		expect(chosenZone('', 'Asia/Tokyo')).toBe('Asia/Tokyo');
		expect(chosenZone('', '')).toBe('UTC');
	});

	test('billing period is the calendar month in that zone', () => {
		// 23:30 UTC on 31 Dec is already January in Tokyo
		const now = new Date('2026-12-31T23:30:00Z');
		setFormatPrefs({ formats: 'en-GB' });
		const tokyo = zoneNow('Asia/Tokyo', now);
		expect(tokyo?.time).toBe('1 Jan 2027, 08:30');
		expect(tokyo?.start).toBe('1 January 2027');
		expect(tokyo?.end).toBe('31 January 2027');
		expect(tokyo?.next).toBe('1 February 2027');
		const utc = zoneNow('UTC', now);
		expect(utc?.start).toBe('1 December 2026');
		expect(utc?.next).toBe('1 January 2027');
		expect(zoneNow('Nowhere/Here', now)).toBeNull();
	});

	test('February has its last day', () => {
		const feb = zoneNow('UTC', new Date('2028-02-10T00:00:00Z'));
		expect(feb?.end).toBe('29 February 2028');
	});

	test('the server rules for the allowed difference and the time servers', () => {
		expect(skewValid(2000)).toBe(true);
		expect(skewValid(600000)).toBe(true);
		expect(skewValid(600001)).toBe(false);
		expect(skewValid(0)).toBe(false);
		expect(skewValid(Number.NaN)).toBe(false);
		expect(serversGiven(' , pool.ntp.org')).toBe(true);
		expect(serversGiven(' , ')).toBe(false);
	});
});

describe('backup', () => {
	test('file kinds', () => {
		expect(fileKind('neodesk-backup.tar.gz')).toBe('archive');
		expect(fileKind('OLD.JSON')).toBe('json');
		expect(fileKind('notes.txt')).toBe('invalid');
		expect(fileKind(undefined)).toBe('');
	});

	test('restore one step at a time', () => {
		expect(restoreHint('', 0)).toBe('settings.backup_tab.restore_start');
		expect(restoreHint('archive', 0)).toBe('settings.backup_tab.restore_pick_parts');
		expect(restoreHint('archive', 1)).toBe('');
		expect(restoreHint('json', 0)).toBe('');
		expect(canRestore('archive', 0)).toBe(false);
		expect(canRestore('archive', 2)).toBe(true);
		expect(canRestore('json', 0)).toBe(true);
		expect(canRestore('invalid', 3)).toBe(false);
	});

	test('every part is sent, ticked or not', () => {
		expect(restoreFields(new Set(['restore_env']))).toEqual({
			restore_database: false,
			restore_uploads: false,
			restore_secrets: false,
			restore_env: true,
			restore_go_db: false
		});
	});

	test('a restore that brought back nothing, or not every chosen part, does not say Restored (BUGS L408)', () => {
		const full = (restored: string[], skipped: string[], warnings: string[] = []) => ({
			type: 'full',
			restored,
			skipped,
			warnings
		});
		const picked = new Set(['restore_database', 'restore_env'] as const);
		expect(restoreOutcome(full(['database (52 tables)', '.env'], ['uploads']), picked)).toBe('ok');
		// the archive of a Docker install has no .env
		expect(restoreOutcome(full(['database (52 tables)'], ['uploads', '.env']), picked)).toBe('partial');
		expect(restoreOutcome(full([], ['database', 'uploads', '.env']), picked)).toBe('none');
		expect(restoreOutcome(full(['database (52 tables)', '.env'], [], ['Table x: failed']), picked)).toBe(
			'partial'
		);
		// a settings file restores what it has
		expect(
			restoreOutcome({ type: 'config', restored: ['settings'], skipped: ['users'], warnings: [] }, new Set())
		).toBe('ok');
		expect(
			restoreOutcome({ type: 'config', restored: [], skipped: ['users'], warnings: [] }, new Set())
		).toBe('none');
	});

	test('restored parts are named as the choices above name them (BUGS L419)', () => {
		const t = (key: string) => `<${key}>`;
		expect(restoredPartLabel('database (52 tables)', t)).toBe('<settings.backup_tab.opt_database>');
		expect(restoredPartLabel('uploads (1 files)', t)).toBe('<settings.backup_tab.opt_uploads>');
		expect(restoredPartLabel('secrets/keys', t)).toBe('<settings.backup_tab.opt_secrets>');
		expect(restoredPartLabel('.env', t)).toBe('<settings.backup_tab.opt_env>');
		expect(restoredPartLabel('goserver-db', t)).toBe('<settings.backup_tab.opt_godb>');
		expect(restoredPartLabel('fonts', t)).toBe('fonts');
	});

	test('keys, the env file and the server database need a restart; console data does not', () => {
		expect(restoreNeedsRestart('archive', new Set(['restore_database', 'restore_uploads']))).toBe(false);
		expect(restoreNeedsRestart('archive', new Set(['restore_go_db']))).toBe(true);
		expect(restoreNeedsRestart('json', new Set(['restore_secrets']))).toBe(false);
	});

	test('the accounts, the server database and the keys sign everyone out', () => {
		expect(restoreSignsOut('archive', new Set(['restore_uploads', 'restore_env']))).toBe(false);
		for (const part of ['restore_database', 'restore_go_db', 'restore_secrets'] as const) {
			expect(restoreSignsOut('archive', new Set([part]))).toBe(true);
		}
		expect(restoreSignsOut('json', new Set(['restore_database']))).toBe(false);
	});

	test('next scheduled backup', () => {
		const now = Date.parse('2026-11-09T12:00:00Z');
		const on = {
			enabled: true,
			interval_hours: 6,
			retention_count: 7,
			destination_type: 'local' as const,
			destination_path: ''
		};
		expect(nextBackup(null, null, now)).toEqual({ kind: 'unknown' });
		expect(nextBackup({ ...on, enabled: false }, null, now)).toEqual({ kind: 'off' });
		// Never ran: due now
		expect(
			nextBackup(on, { last_attempt_at: null, last_success_at: null, last_file: null, last_error: null }, now)
		).toEqual({
			kind: 'soon'
		});
		const at = nextBackup(
			on,
			{ last_attempt_at: '2026-11-09T10:00:00Z', last_success_at: null, last_file: null, last_error: null },
			now
		);
		expect(at).toEqual({ kind: 'at', at: new Date('2026-11-09T16:00:00Z') });
		// Due within the minute the server waits between checks
		const soon = nextBackup(
			on,
			{ last_attempt_at: '2026-11-09T06:00:30Z', last_success_at: null, last_file: null, last_error: null },
			now
		);
		expect(soon).toEqual({ kind: 'soon' });
	});
});

describe('updates', () => {
	const base = {
		local_version: '3.5.219',
		remote_sha: 'eb84feff61c2',
		update_available: false,
		baseline_established: false,
		commits_behind: 0,
		latest_message: '',
		latest_committed_at: null,
		docker_sha_unknown: false,
		deployment_mode: 'native',
		docker_image_mode: false
	};

	test('what a check found', () => {
		expect(checkState({ ...base })).toBe('uptodate');
		expect(checkState({ ...base, update_available: true })).toBe('available');
		expect(checkState({ ...base, update_available: true, baseline_established: true })).toBe('baseline');
		expect(isDockerMode({ deployment_mode: 'docker-image', docker_image_mode: false })).toBe(true);
		expect(isDockerMode({ deployment_mode: 'native', docker_image_mode: true })).toBe(true);
		expect(isDockerMode({ deployment_mode: 'native', docker_image_mode: false })).toBe(false);
		expect(isDockerMode(null)).toBe(false);
	});

	test('the repository of the channel, the project when the server names none', () => {
		expect(channelRepo({ owner: '', repo: '' })).toBe('neo-stk/neodesk');
		expect(channelRepo({ owner: 'acme', repo: 'desk' })).toBe('acme/desk');
	});

	test('where the channel installs from, without the channel id as a git branch (L230)', () => {
		expect(channelSourceKey({ channel: 'stable' })).toBe('settings.updates_tab.channel_source_stable');
		expect(channelSourceKey({ channel: 'development' })).toBe(
			'settings.updates_tab.channel_source_development'
		);
		// The repository has only main: "branch dev" named a branch that
		// does not exist, and stable releases come from tags
		const dir = path.resolve(__dirname, '../../../../neodesk-server/console/static/files/lang');
		for (const file of fs.readdirSync(dir).filter((f) => f.endsWith('.json'))) {
			const tab = JSON.parse(fs.readFileSync(path.join(dir, file), 'utf8')).settings.updates_tab;
			for (const key of ['channel_source_stable', 'channel_source_development']) {
				expect(tab[key], `${file} ${key}`).toContain('{repo}');
				expect(tab[key], `${file} ${key}`).not.toContain('{branch}');
			}
			expect(tab.channel_source, file).toBeUndefined();
		}
	});

	test('changed parts with their files, empty parts left out, unknown parts as other', () => {
		const rows = componentRows({ console: ['a', 'b'], server: [], webui: ['u'], agent: ['x'], weird: ['y'] });
		expect(rows).toEqual([
			{ id: 'console', label: 'updates.component_console', auto: true, files: 2 },
			// The new console's sources: part of the console, rebuilt on the server by the update
			{ id: 'webui', label: 'updates.component_console', auto: true, files: 1 },
			{ id: 'agent', label: 'updates.component_companion', auto: false, files: 1 },
			{ id: 'weird', label: 'updates.component_other', auto: false, files: 1 }
		]);
		expect(hasServerUpdate({ commits: [], grouped: { server: ['s'] }, total_files: 1 })).toBe(true);
		expect(hasServerUpdate({ commits: [], grouped: { server: [] }, total_files: 0 })).toBe(false);
	});

	test('preflight notice: blocked with issues, warnings with failed capability checks, nothing when ready', () => {
		expect(preflightNotice(null)).toBeNull();
		expect(preflightNotice({ ready: true, issues: [], warnings: [] })).toBeNull();
		expect(preflightNotice({ ready: false, issues: ['no write access'], warnings: [] })).toEqual({
			blocked: true,
			issues: ['no write access'],
			warnings: []
		});
		const n = preflightNotice({
			ready: true,
			issues: [],
			warnings: ['w1'],
			capabilities: {
				groups: {
					health: { ready: false, checks: [] },
					update: {
						ready: false,
						checks: [
							{ id: 'console-write', ready: false, error: 'EACCES' },
							{ id: 'ok', ready: true }
						]
					}
				}
			}
		});
		expect(n).toEqual({ blocked: false, issues: [], warnings: ['w1', 'update: console-write: EACCES'] });
		expect(installBlocked({ ready: false, issues: [], warnings: [] })).toBe(true);
		expect(installBlocked({ ready: true, issues: [], warnings: [] })).toBe(false);
		expect(installBlocked(null)).toBe(false);
	});

	test('toolchain messages are said plainly', () => {
		expect(preflightWarningKey('Go toolchain will be installed into data/go')).toBe(
			'updates.toolchain_will_install'
		);
		expect(preflightWarningKey('go is below 1.26.9; upgrading')).toBe('updates.toolchain_will_install');
		expect(preflightWarningKey('Disk almost full')).toBeNull();
	});

	test('build tools state', () => {
		const info = {
			go_available: false,
			go_meets_minimum: false,
			go_version: '',
			go_source: '',
			can_install_go: false,
			vendored_go_installed: false,
			binary_path: '',
			source_present: false
		};
		expect(buildTools({ ...info, go_available: true, go_meets_minimum: true })).toEqual({
			tone: 'good',
			key: 'settings.updates_tab.tools_ready'
		});
		expect(buildTools({ ...info, can_install_go: true })).toEqual({
			tone: 'waiting',
			key: 'updates.auto_available'
		});
		expect(buildTools({ ...info, can_install_go: true, vendored_go_installed: true }).key).toBe(
			'updates.toolchain_ready'
		);
		expect(buildTools({ ...info, go_available: true, go_meets_minimum: false }).tone).toBe('waiting');
		expect(buildTools(info)).toEqual({ tone: 'warning', key: 'updates.no_method' });
		expect(toolchainWillInstall({ ...info, can_install_go: true })).toBe(true);
		expect(
			toolchainWillInstall({ ...info, go_available: true, go_meets_minimum: true, can_install_go: true })
		).toBe(false);
		expect(goVersionNumber('go version go1.23.4 linux/amd64')).toBe('1.23.4');
	});

	test('failures and reloads', () => {
		expect(hasUpdateFailures({ failed: [], services_failed: [] })).toBe(false);
		expect(hasUpdateFailures({ failed: [{}] })).toBe(true);
		expect(hasUpdateFailures({ services_failed: [{}] })).toBe(true);
		expect(hasUpdateFailures({ console_restart_blocked: 'no sudo' })).toBe(true);
		expect(hasUpdateFailures({ restartTimeout: true })).toBe(true);
		expect(hasUpdateFailures({ server_deploy: { success: false } })).toBe(true);
		expect(hasUpdateFailures(null)).toBe(false);
		expect(needsReload(['web-nodejs/public/js/app.js'])).toBe(true);
		expect(needsReload(['README.md', { file: 'x' }])).toBe(false);
	});

	test('a cut-off install call may still finish on the server', () => {
		expect(isRecoverableDisconnect({ status: 504, message: '' })).toBe(true);
		expect(isRecoverableDisconnect({ status: 0, message: 'network' })).toBe(true);
		expect(isRecoverableDisconnect({ status: 500, message: 'Gateway/proxy timeout' })).toBe(true);
		expect(isRecoverableDisconnect({ status: 400, message: 'Valid remote_sha is required' })).toBe(false);
		expect(isRecoverableDisconnect(null)).toBe(false);
		expect(shaMatches('EB84FEFF61C25595', 'eb84fef')).toBe(true);
		expect(shaMatches('eb84fef', '1a2b3c4')).toBe(false);
		// A short form on either side
		expect(shaMatches('eb84feff61c2', 'eb84f')).toBe(true);
		expect(shaMatches('eb84f', 'eb84feff61c2')).toBe(true);
		expect(shaMatches(null, 'eb84fef')).toBe(false);
	});

	test('the result after a recovered install', () => {
		const r = recoveredResult(
			{
				local_sha: 'eb84feff',
				last_result: { applied: 3, failed: [{ file: 'a', error: 'x' }], console_restart_blocked: null }
			},
			'eb84feff61c2'
		);
		expect(r.applied).toHaveLength(3);
		expect(r.failed).toEqual([{ file: 'a', error: 'x' }]);
		expect(r.needs_console_restart).toBe(true);
		const none = recoveredResult({ local_sha: 'eb84feff', last_result: null }, 'eb84feff61c2');
		expect(none.applied).toHaveLength(1);
		const blocked = recoveredResult(
			{ local_sha: null, last_result: { console_restart_blocked: 'no' } },
			'eb84fef'
		);
		expect(blocked.applied).toHaveLength(0);
		expect(blocked.needs_console_restart).toBe(false);
	});

	test('progress: finished steps count, step number', () => {
		const states = {
			confirm: 'done',
			backup: 'skipped',
			console: 'active',
			server: 'pending',
			restart: 'pending',
			done: 'pending'
		} as const;
		expect(progressPercent(states)).toBe(33);
		expect(
			progressPercent({ ...states, console: 'error', server: 'warning', restart: 'done', done: 'done' })
		).toBe(100);
		expect(currentStep('console', 'active')).toBe(3);
		expect(currentStep('console', 'pending')).toBe(2);
		expect(currentStep('confirm', 'pending')).toBe(1);
	});

	test('backups to keep', () => {
		expect(retentionValid(0)).toBe(true);
		expect(retentionValid(1000)).toBe(true);
		expect(retentionValid(1001)).toBe(false);
		expect(retentionValid(2.5)).toBe(false);
		expect(retentionValid(-1)).toBe(false);
	});
});

describe('configuration files', () => {
	const file = (over: Partial<ConfigFile>): ConfigFile => ({
		id: 'x',
		path: '/x',
		requires_restart: 'none',
		can_create: false,
		exists: true,
		writable: true,
		size: 1,
		mtime: null,
		...over
	});

	test('editable first (existing before new), read-only after, missing apart', () => {
		const g = groupFiles([
			file({ id: 'ro', writable: false }),
			file({ id: 'new', exists: false, can_create: true }),
			file({ id: 'gone', exists: false, can_create: false }),
			file({ id: 'rw' })
		]);
		expect(g.editable.map((f) => f.id)).toEqual(['rw', 'new']);
		expect(g.readOnly.map((f) => f.id)).toEqual(['ro']);
		expect(g.unavailable.map((f) => f.id)).toEqual(['gone']);
	});

	test('restart hint and the restart row', () => {
		expect(restartHintKey('console')).toBe('settings.advanced_restart_console');
		expect(restartHintKey('goserver')).toBe('settings.advanced_restart_goserver');
		expect(restartHintKey('none')).toBe('settings.advanced_restart_none');
		expect(restartHintKey('weird')).toBe('settings.advanced_restart_generic');
		expect(showsRestart(file({ requires_restart: 'console' }))).toBe(true);
		expect(showsRestart(file({ requires_restart: 'none' }))).toBe(false);
		expect(showsRestart(file({ requires_restart: 'console', exists: false, can_create: false }))).toBe(false);
		expect(showsRestart(null)).toBe(false);
		expect(newFileText('New file')).toBe('# New file\n');
		expect(isDirty('a', 'a')).toBe(false);
		expect(isDirty('a\n', 'a')).toBe(true);
	});
});

describe('translations', () => {
	const lang = {
		error: null,
		is_reference: false,
		missing_keys: 0,
		untranslated_keys: 0,
		needs_review: false
	};

	test('status tones', () => {
		expect(languageStatus({ ...lang, error: 'bad json' })).toEqual({
			tone: 'danger',
			key: 'languages.status_error'
		});
		expect(languageStatus({ ...lang, is_reference: true, missing_keys: 3 }).key).toBe(
			'languages.status_reference'
		);
		expect(languageStatus({ ...lang, missing_keys: 2, needs_review: true }).tone).toBe('warning');
		expect(languageStatus({ ...lang, needs_review: true }).tone).toBe('waiting');
		// Every key there, but texts still in English: not complete
		expect(languageStatus({ ...lang, untranslated_keys: 1150 })).toEqual({
			tone: 'warning',
			key: 'languages.status_incomplete'
		});
		expect(languageStatus(lang)).toEqual({ tone: 'good', key: 'languages.status_complete' });
		expect(showsReviewNote({ ...lang, missing_keys: 2, needs_review: true })).toBe(true);
		expect(showsReviewNote({ ...lang, needs_review: true })).toBe(false);
		expect(clampCoverage(140)).toBe(100);
		expect(clampCoverage(null)).toBe(0);
	});

	test('a language code in the address', () => {
		expect(codeFromHash('#de')).toBe('de');
		expect(codeFromHash('#zh-TW')).toBe('zh-TW');
		expect(codeFromHash('#zh%2DTW')).toBe('zh-TW');
		expect(codeFromHash('#backup-create')).toBeNull();
		expect(codeFromHash('')).toBeNull();
		expect(codeFromHash('#%E0%A4%A')).toBeNull();
	});

	test('rows: missing keys are marked even though the merged texts fill them with English', () => {
		const en = { _meta: { name: 'English' }, a: { one: 'One', two: 'Two' }, b: 'Bee' };
		const de = { _meta: { name: 'Deutsch' }, a: { one: 'Eins', two: 'Two' }, b: 'Biene' };
		const rows = buildRows(en, de, {
			missing: [
				{ key: 'a.two', en_value: 'Two' },
				{ key: 'c.new', en_value: 'New' }
			]
		});
		expect(rows).toEqual([
			{ key: 'a.one', en: 'One', value: 'Eins', missing: false, untranslated: false },
			{ key: 'a.two', en: 'Two', value: '', missing: true, untranslated: false },
			{ key: 'b', en: 'Bee', value: 'Biene', missing: false, untranslated: false },
			{ key: 'c.new', en: 'New', value: '', missing: true, untranslated: false }
		]);
		// English: its own texts
		expect(buildRows(en, null, null).map((r) => r.value)).toEqual(['One', 'Two', 'Bee']);
	});

	test('rows: a text still in English is marked as such', () => {
		const en = { a: { one: 'One', two: 'Two' } };
		const fr = { a: { one: 'Un', two: 'Two' } };
		const rows = buildRows(en, fr, { missing: [], untranslated: [{ key: 'a.two', en_value: 'Two' }] });
		expect(rows.map((r) => [r.key, r.value, r.missing, r.untranslated])).toEqual([
			['a.one', 'Un', false, false],
			['a.two', 'Two', false, true]
		]);
	});

	test('search and filter, areas of missing texts', () => {
		const rows = [
			{ key: 'settings.a', en: 'Save', value: 'Speichern', missing: false, untranslated: false },
			{ key: 'settings.b', en: 'Close', value: '', missing: true, untranslated: false },
			{ key: 'devices.c', en: 'Ban', value: '', missing: true, untranslated: false },
			{ key: 'settings.d', en: 'Open', value: '', missing: true, untranslated: false },
			{ key: 'devices.e', en: 'Wake', value: 'Wake', missing: false, untranslated: true }
		];
		expect(filterRows(rows, 'all', 'SPEICH').map((r) => r.key)).toEqual(['settings.a']);
		expect(filterRows(rows, 'missing', '').map((r) => r.key)).toEqual([
			'settings.b',
			'devices.c',
			'settings.d',
			'devices.e'
		]);
		expect(filterRows(rows, 'missing', 'settings.').map((r) => r.key)).toEqual(['settings.b', 'settings.d']);
		expect(missingAreas(rows)).toEqual([
			{ area: 'devices', count: 2 },
			{ area: 'settings', count: 2 }
		]);
	});
});

describe('waiting for the console after a restore or a rebuild', () => {
	const run = (answers: (string | Error)[], settleMs = Infinity, max = 10) => {
		let i = 0;
		const slept: number[] = [];
		const version = async () => {
			const a = answers[Math.min(i++, answers.length - 1)]!;
			if (a instanceof Error) throw a;
			return a;
		};
		return awaitRestart('v1', { version, sleep: async (ms) => void slept.push(ms) }, { max, settleMs }).then(
			(end) => ({ end, slept })
		);
	};

	test('down, then a new version: restarted; the same version after being down counts too', async () => {
		expect((await run(['v1', new Error('down'), new Error('down'), 'v2'])).end).toBe('restarted');
		expect((await run([new Error('down'), 'v1'])).end).toBe('restarted');
	});

	test('a console that never goes down stays (rebuild without a supervisor) or times out', async () => {
		expect((await run(['v1'], 6000)).end).toBe('stayed');
		expect((await run(['v1'], Infinity, 3)).end).toBe('timeout');
	});
});
