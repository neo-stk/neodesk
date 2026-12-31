/**
 * One update install, step by step (old settings.js installUpdate,
 * finishInstallUi, pollConsoleRestart). The dialog (UpdateInstall.svelte)
 * draws this state; the requests come in as deps so tests can run it.
 *
 * Steps: confirmation, backup, console files, server, restart, done. The
 * install call can outlive a proxy: when it is cut off, the server's
 * install status is asked every 3 s for up to 10 minutes. When the
 * console restarts itself, the status probe is asked every 2 s (90 times)
 * until the console answers with a new cache version.
 */

import { formatDuration } from '#lib/i18n/format.ts';
import type { InstallResult, InstallStatus } from '#lib/api/settings-system.ts';
import { tf } from '#lib/i18n/i18n.svelte.ts';
import {
	PHASES,
	currentStep,
	hasUpdateFailures,
	isRecoverableDisconnect,
	progressPercent,
	recoveredResult,
	shaMatches,
	type Failures,
	type PhaseId,
	type PhaseState
} from './updates.ts';

export interface InstallDeps {
	install: (sha: string, create_backup: boolean) => Promise<InstallResult>;
	status: () => Promise<InstallStatus>;
	/** The console's cache version now (changes when it restarted) */
	consoleVersion: () => Promise<string>;
	sleep: (ms: number) => Promise<void>;
	now: () => number;
	/** Time of day for the log lines */
	clock: () => string;
}

export type RunState = 'running' | 'success_reload' | 'success_no_reload' | 'partial_error' | 'error';

export type Outcome = Failures & {
	applied?: readonly unknown[];
	removed?: readonly unknown[];
	server_build?: InstallResult['server_build'];
	errorMessage?: string;
};

export const RECOVERY_MAX_MS = 600_000;
export const RECOVERY_STEP_MS = 3000;
export const RESTART_STEP_MS = 2000;
export const RESTART_MAX = 90;

function allPending(): Record<PhaseId, PhaseState> {
	return Object.fromEntries(PHASES.map((p) => [p.id, 'pending'])) as Record<PhaseId, PhaseState>;
}

export class InstallRun {
	phases = $state<Record<PhaseId, PhaseState>>(allPending());
	detail = $state('');
	step = $state(1);
	log = $state<string[]>([]);
	state = $state<RunState>('running');
	outcome = $state.raw<Outcome | null>(null);
	readonly percent = $derived(progressPercent(this.phases));

	#deps: InstallDeps;
	#stopped = false;

	constructor(deps: InstallDeps) {
		this.#deps = deps;
	}

	/** The dialog closed or the page left: stop waiting */
	stop(): void {
		this.#stopped = true;
	}

	setPhase(id: PhaseId, state: PhaseState, detail?: string): void {
		this.phases = { ...this.phases, [id]: state };
		if (detail) this.detail = detail;
		this.step = currentStep(id, state);
	}

	logLine(line: string): void {
		this.log = [...this.log, `[${this.#deps.clock()}] ${line}`];
	}

	async run(sha: string, create_backup: boolean): Promise<void> {
		this.#stopped = false;
		this.phases = allPending();
		this.log = [];
		this.outcome = null;
		this.state = 'running';
		this.detail = tf('updates.preparing', 'Preparing…');
		let before = '';
		try {
			before = await this.#deps.consoleVersion();
		} catch {
			/* unknown: any answer after the restart counts */
		}
		this.setPhase('confirm', 'done');
		if (create_backup) this.setPhase('backup', 'active', tf('updates.creating_backup', 'Creating backup…'));
		else this.setPhase('backup', 'skipped', tf('updates.backup_skipped', 'Backup skipped (per user choice)'));
		this.setPhase('console', 'active', tf('updates.downloading', 'Downloading files…'));
		this.logLine(`Starting update to ${sha.slice(0, 7)}…`);

		let result: InstallResult & { recoveredAfterDisconnect?: boolean };
		try {
			try {
				result = await this.#deps.install(sha, create_backup);
			} catch (err) {
				if (!isRecoverableDisconnect(err)) throw err;
				const msg = tf(
					'updates.proxy_timeout_recovering',
					'Gateway/proxy timeout — checking whether the update is still running on the server…'
				);
				this.logLine(msg);
				this.setPhase('console', 'active', msg);
				result = await this.#recover(sha);
			}
		} catch (err) {
			const message =
				err instanceof Error && err.message
					? err.message
					: tf('updates.install_failed', 'Update installation failed');
			const active = PHASES.find((p) => this.phases[p.id] === 'active');
			if (active) this.setPhase(active.id, 'error', message);
			this.logLine(`ERROR: ${message}`);
			this.#end('error', { errorMessage: message });
			return;
		}
		await this.#finish(result, before);
	}

	async #recover(sha: string): Promise<InstallResult & { recoveredAfterDisconnect: true }> {
		const started = this.#deps.now();
		let sawRunning = false;
		while (this.#deps.now() - started < RECOVERY_MAX_MS && !this.#stopped) {
			let st: InstallStatus | null = null;
			try {
				st = await this.#deps.status();
			} catch {
				// The console may be restarting in the middle: keep waiting
				this.setPhase('restart', 'active', tf('updates.restarting', 'Waiting for console to restart…'));
			}
			if (st?.in_progress) {
				if (!sawRunning)
					this.logLine(tf('updates.install_still_running', 'Update is still running on the server…'));
				sawRunning = true;
				this.setPhase(
					'console',
					'active',
					tf('updates.install_still_running', 'Update is still running on the server…')
				);
			} else if (st) {
				const last = st.last_result;
				const failure = shaMatches(String(last?.sha ?? ''), sha) ? last?.failed[0] : undefined;
				if (failure) throw new Error(failure.error);
				if (st.pending || shaMatches(st.local_sha, sha)) {
					this.logLine(
						tf(
							'updates.install_recovered',
							'Update finished on the server after the browser connection dropped'
						)
					);
					return recoveredResult(st, sha);
				}
				// It ran, has ended, and the old version is still in place
				if (sawRunning) throw new Error(tf('updates.install_failed', 'Update installation failed'));
			}
			await this.#deps.sleep(RECOVERY_STEP_MS);
		}
		throw new Error(
			tf(
				'updates.install_recovery_timeout',
				'Timed out waiting for the update to finish after a gateway disconnect.'
			)
		);
	}

	async #finish(
		result: InstallResult & { recoveredAfterDisconnect?: boolean },
		before: string
	): Promise<void> {
		for (const p of ['backup', 'console'] as const) {
			if (this.phases[p] !== 'done' && this.phases[p] !== 'skipped') this.setPhase(p, 'done');
		}
		const deployFailed = result.server_deploy?.success === false;
		if (result.server_build) {
			if (result.server_build.success && !deployFailed) {
				const secs = result.server_build.duration_ms ? Math.round(result.server_build.duration_ms / 1000) : 0;
				const built = tf('updates.server_built', 'Server program downloaded and checked');
				const detail = secs ? `${built}, ${formatDuration(secs)}` : built;
				this.setPhase('server', 'done', detail);
				this.logLine(detail);
			} else if (result.server_build.success && deployFailed) {
				const detail = tf('updates.server_deploy_failed', 'Server deploy failed');
				this.setPhase('server', 'error', detail);
				this.logLine(`${detail}: ${result.server_deploy?.error ?? ''}`);
			} else {
				const detail = tf('updates.server_build_failed', 'The server program could not be downloaded');
				this.setPhase('server', 'error', detail);
				this.logLine(`${detail}: ${result.server_build.error ?? ''}`);
			}
		} else if (result.recoveredAfterDisconnect) {
			this.setPhase('server', 'done', tf('updates.install_recovered', 'Update finished on the server'));
		} else {
			this.setPhase('server', 'skipped', tf('updates.server_skipped', 'Server program skipped'));
		}
		this.logLine(
			`${tf('updates.applied', 'Applied')}: ${result.applied?.length ?? 0}, ${tf('updates.failed', 'Failed')}: ${
				result.failed?.length ?? 0
			}, ${tf('updates.removed', 'Removed')}: ${result.removed?.length ?? 0}`
		);
		for (const f of result.failed ?? []) this.logLine(`${f.file}: ${f.error ?? ''}`);

		for (const s of result.services_failed ?? []) this.logLine(`${s.service}: ${s.error ?? ''}`);

		if (result.needs_console_restart && !result.console_restart_blocked) {
			this.setPhase('restart', 'active', tf('updates.restarting', 'Waiting for console to restart…'));
			this.logLine(tf('updates.console_will_restart', 'Console process will restart now…'));
			// systemd/NSSM need a few seconds to replace the process
			await this.#deps.sleep(result.recoveredAfterDisconnect ? 2000 : 8000);
			await this.#waitForRestart(result, before);
		} else if (result.console_restart_blocked) {
			this.setPhase('restart', 'error', result.console_restart_blocked);
			this.logLine(result.console_restart_blocked);
			this.setPhase(
				'done',
				'done',
				tf('updates.complete_with_errors', 'The update finished, but some steps failed.')
			);
			this.#end(hasUpdateFailures(result) ? 'partial_error' : 'success_no_reload', result);
		} else {
			this.setPhase('restart', 'skipped', tf('updates.no_restart_needed', 'No restart required'));
			this.setPhase('done', 'done', tf('updates.complete', 'Update applied'));
			this.#end(hasUpdateFailures(result) ? 'partial_error' : 'success_no_reload', result);
		}
	}

	async #waitForRestart(result: InstallResult, before: string): Promise<void> {
		for (let attempt = 1; attempt <= RESTART_MAX && !this.#stopped; attempt++) {
			this.setPhase(
				'restart',
				'active',
				`${tf('updates.restarting', 'Waiting for console to restart…')} (${attempt}/${RESTART_MAX})`
			);
			try {
				const version = await this.#deps.consoleVersion();
				if (!(before && version && version === before)) {
					const done = tf('updates.restart_complete', 'Console restarted successfully');
					this.setPhase('restart', 'done', done);
					this.setPhase('done', 'done', tf('updates.complete', 'Update applied'));
					this.logLine(done);
					const merged = { ...result, restartTimeout: false };
					this.#end(hasUpdateFailures(merged) ? 'partial_error' : 'success_reload', merged);
					return;
				}
			} catch {
				// Still down
			}
			await this.#deps.sleep(RESTART_STEP_MS);
		}
		if (this.#stopped) return;
		const late = tf('updates.restart_timeout', 'The console did not come back in time.');
		this.setPhase('restart', 'warning', late);
		this.setPhase('done', 'done', tf('updates.complete', 'Update applied'));
		this.logLine(late);
		this.#end('partial_error', { ...result, restartTimeout: true });
	}

	#end(state: RunState, outcome: Outcome): void {
		this.outcome = outcome;
		this.state = state;
	}
}
