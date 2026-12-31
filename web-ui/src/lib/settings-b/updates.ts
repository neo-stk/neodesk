/**
 * Updates tab: plain rules about a check, its preflight and an install
 * result (old settings.js, "Self-Update"). No DOM, no requests.
 */

import type {
	Changes,
	Channel,
	InstallResult,
	Preflight,
	ServerInfo,
	UpdateCheck
} from '#lib/api/settings-system.ts';

export type UpdateState = 'idle' | 'checking' | 'uptodate' | 'available' | 'baseline' | 'error';

/** owner/repo the channel's releases come from; the project's repository when the server names none */
export function channelRepo(channel: Pick<Channel, 'owner' | 'repo'>): string {
	return `${channel.owner || 'neo-stk'}/${channel.repo || 'neodesk'}`;
}

/**
 * The text that says what the channel installs: releases of the repository
 * (v* tags) or its development builds. The channel's branch field is an
 * id stored by installs, not a git branch, so the text does not name it.
 */
export function channelSourceKey(channel: Pick<Channel, 'channel'>): string {
	return channel.channel === 'development'
		? 'settings.updates_tab.channel_source_development'
		: 'settings.updates_tab.channel_source_stable';
}

/** Docker image installs without the host updater update on the host, not from the page */
export function isDockerMode(
	check: Pick<UpdateCheck, 'deployment_mode' | 'docker_image_mode' | 'docker_helper'> | null
): boolean {
	if (!check || check.docker_helper) return false;
	return check.deployment_mode === 'docker-image' || !!check.docker_image_mode;
}

/** Docker Compose install wired to the host updater service (no docker.sock in container) */
export function isDockerHelper(check: Pick<UpdateCheck, 'docker_helper'> | null): boolean {
	return !!check?.docker_helper;
}

/** What a check found */
export function checkState(check: UpdateCheck): Exclude<UpdateState, 'idle' | 'checking' | 'error'> {
	if (check.baseline_established) return 'baseline';
	if (check.update_available) return 'available';
	return 'uptodate';
}

export type ComponentId = 'console' | 'webui' | 'server' | 'agent' | 'scripts' | 'other';

export const COMPONENTS: Readonly<Record<ComponentId, { label: string; auto: boolean }>> = {
	console: { label: 'updates.component_console', auto: true },
	// The new console's sources (web-ui/): part of the console, rebuilt on the server
	webui: { label: 'updates.component_console', auto: true },
	server: { label: 'updates.component_server', auto: true },
	agent: { label: 'updates.component_companion', auto: false },
	scripts: { label: 'updates.component_scripts', auto: true },
	other: { label: 'updates.component_other', auto: false }
};

export interface ComponentRow {
	id: string;
	label: string;
	auto: boolean;
	files: number;
}

/** The changed files per part of NeoDesk, parts without changes left out */
export function componentRows(grouped: Changes['grouped'] | undefined): ComponentRow[] {
	return Object.entries(grouped ?? {})
		.filter(([, files]) => Array.isArray(files) && files.length > 0)
		.map(([id, files]) => {
			const meta = COMPONENTS[id as ComponentId] ?? COMPONENTS.other;
			return { id, label: meta.label, auto: meta.auto, files: files?.length ?? 0 };
		});
}

/** The server part changed: it is built here, so the build tools matter */
export function hasServerUpdate(changes: Changes | null | undefined): boolean {
	return (changes?.grouped?.server?.length ?? 0) > 0;
}

/** Old message about the Go toolchain, said plainly */
export function preflightWarningKey(message: string): string | null {
	if (/toolchain will be (installed|downloaded)/i.test(message) || /below\s+[\d.]+\s*;/i.test(message)) {
		return 'updates.toolchain_will_install';
	}
	return null;
}

export interface PreflightNotice {
	/** Install is blocked by these issues */
	blocked: boolean;
	issues: string[];
	/** Things to know before installing (warnings and capability checks that failed) */
	warnings: string[];
}

/** The notice above the install: null when there is nothing to say */
export function preflightNotice(pf: Preflight | null): PreflightNotice | null {
	if (!pf || pf.ready === null) return null;
	const capability = Object.entries(pf.capabilities?.groups ?? {})
		.filter(([name, group]) => name !== 'health' && group.ready === false)
		.map(([name, group]) => {
			const failed = (group.checks ?? [])
				.filter((c) => c.ready === false)
				.map((c) => `${c.id}: ${c.error || 'blocked'}`)
				.join(', ');
			return `${name}: ${failed || 'blocked'}`;
		});
	const warnings = [...pf.warnings, ...capability];
	if (pf.ready && warnings.length === 0) return null;
	const blocked = !pf.ready && pf.issues.length > 0;
	return { blocked, issues: blocked ? pf.issues : [], warnings };
}

/** Install stays off while the preflight says it can't work */
export function installBlocked(pf: Preflight | null): boolean {
	return !!pf && pf.ready === false;
}

/** What the backup needs and what is free, when it may not fit; else null */
export function backupShort(pf: Preflight | null): { need: number; free: number } | null {
	const disk = pf?.backup_disk;
	if (!disk || disk.sufficient !== false) return null;
	return { need: disk.minimum_free_bytes, free: disk.available_bytes ?? 0 };
}

export type ToolsState = { tone: 'good' | 'waiting' | 'warning'; key: string };

/** Can the server part be built on this server? (old checkServerBuildInfo) */
export function buildTools(info: ServerInfo): ToolsState {
	const hasGo = info.go_available && info.go_meets_minimum !== false;
	const needs_upgrade = info.go_available && info.go_meets_minimum === false;
	if (hasGo) return { tone: 'good', key: 'settings.updates_tab.tools_ready' };
	if (needs_upgrade || info.can_install_go) {
		return {
			tone: 'waiting',
			key: info.vendored_go_installed ? 'updates.toolchain_ready' : 'updates.auto_available'
		};
	}
	return { tone: 'warning', key: 'updates.no_method' };
}

/** The toolchain is installed or updated during the update */
export function toolchainWillInstall(info: ServerInfo): boolean {
	const hasGo = info.go_available && info.go_meets_minimum !== false;
	const needs_upgrade = info.go_available && info.go_meets_minimum === false;
	return !!(needs_upgrade || (!hasGo && info.can_install_go));
}

/** "go version go1.23.4 linux/amd64" → "1.23.4" */
export function goVersionNumber(goVersion: string): string {
	return (goVersion.replace(/^go version\s+/, '').split(/\s+/)[0] ?? '').replace(/^go/, '');
}

/** Where the build tools come from, as a word */
export const GO_SOURCES: Readonly<Record<string, string>> = {
	path: 'settings.updates_tab.tools_system',
	system: 'settings.updates_tab.tools_system',
	vendored: 'settings.updates_tab.tools_console'
};

// ── Install ──

export const PHASES = [
	{ id: 'confirm', key: 'updates.phase_confirm' },
	{ id: 'backup', key: 'updates.phase_backup' },
	{ id: 'console', key: 'updates.phase_console' },
	{ id: 'server', key: 'updates.phase_server' },
	{ id: 'restart', key: 'updates.phase_restart' },
	{ id: 'done', key: 'updates.phase_done' }
] as const;

export type PhaseId = (typeof PHASES)[number]['id'];
export type PhaseState = 'pending' | 'active' | 'done' | 'warning' | 'error' | 'skipped';

const FINISHED: ReadonlySet<PhaseState> = new Set(['done', 'skipped', 'warning', 'error']);

/** Share of finished steps, 0 to 100 */
export function progressPercent(states: Readonly<Record<PhaseId, PhaseState>>): number {
	const done = PHASES.filter((p) => FINISHED.has(states[p.id])).length;
	return Math.round((done / PHASES.length) * 100);
}

/** "Step 3 of 6": the step that runs now, or the last one that changed */
export function currentStep(phase: PhaseId, state: PhaseState): number {
	const idx = PHASES.findIndex((p) => p.id === phase);
	return state === 'pending' ? Math.max(1, idx) : idx + 1;
}

export interface Failures {
	failed?: readonly unknown[];
	services_failed?: readonly unknown[];
	console_restart_blocked?: string | null;
	restartTimeout?: boolean;
	server_deploy?: { success?: boolean } | null;
	errorMessage?: string;
}

export function hasUpdateFailures(result: Failures | null | undefined): boolean {
	if (!result) return false;
	return (
		(result.failed?.length ?? 0) > 0 ||
		(result.services_failed?.length ?? 0) > 0 ||
		!!result.console_restart_blocked ||
		!!result.restartTimeout ||
		result.server_deploy?.success === false
	);
}

/** Changed web files: the page should load again to show them */
export function needsReload(applied: readonly unknown[] | undefined): boolean {
	return (applied ?? []).some((p) => typeof p === 'string' && /\.(js|css|html|ejs)$/i.test(p));
}

/** The install call lost its connection (proxy timeout), but the update may still run on the server */
export function isRecoverableDisconnect(err: unknown): boolean {
	if (!err || typeof err !== 'object') return false;
	const e = err as { status?: number; message?: string };
	// 524 is Cloudflare's timeout
	if (e.status === 502 || e.status === 504 || e.status === 524 || e.status === 0) return true;
	const msg = String(e.message ?? '');
	return /gateway\/proxy timeout/i.test(msg);
}

/** Same commit, also when one side is the short form */
export function shaMatches(a: string | null | undefined, b: string | null | undefined): boolean {
	if (!a || !b) return false;
	const left = a.trim().toLowerCase();
	const right = b.trim().toLowerCase();
	if (!left || !right) return false;
	return left === right || left.startsWith(right.slice(0, 7)) || right.startsWith(left.slice(0, 7));
}

/** The result after the browser lost the install call and the server finished it (old recoverInstallAfterDisconnect) */
export function recoveredResult(
	status: {
		local_sha?: string | null;
		last_result?: {
			applied?: unknown;
			failed?: InstallResult['failed'];
			services_failed?: InstallResult['services_failed'];
			console_restart_blocked?: string | null;
			server_build?: InstallResult['server_build'];
			server_deploy?: InstallResult['server_deploy'];
		} | null;
	},
	targetSha: string
): InstallResult & { recoveredAfterDisconnect: true } {
	const lr = status.last_result ?? null;
	const saved = shaMatches(status.local_sha, targetSha);
	const count = typeof lr?.applied === 'number' ? lr.applied : saved ? 1 : 0;
	return {
		applied: Array.from({ length: count }, () => 'recovered'),
		failed: lr?.failed ?? [],
		removed: [],
		services_failed: lr?.services_failed ?? [],
		needs_console_restart: !lr?.console_restart_blocked,
		console_restart_blocked: lr?.console_restart_blocked ?? null,
		server_build: lr?.server_build ?? null,
		server_deploy: lr?.server_deploy ?? null,
		toolchainInstall: null,
		autoRebuild: null,
		agentRebuildQueued: false,
		agentRebuildDeferred: false,
		agentRebuildRemoteSHA: '',
		recoveredAfterDisconnect: true
	};
}

/** Backups to keep: a whole number from 0 (keep all) to 1000 */
export function retentionValid(n: number): boolean {
	return Number.isInteger(n) && n >= 0 && n <= 1000;
}

/** How often the console is asked while it restarts, and how often at most */
export const RESTART_PROBE_MS = 2000;
export const RESTART_PROBES = 90;

/**
 * Wait until the console answers after a restart: with another cache
 * version, or at all after it was down. `settleMs`: a console that stays
 * up with the same version that long did not restart ('stayed'); a
 * rebuild without a supervisor does not end the process.
 */
export async function awaitRestart(
	before: string,
	deps: { version: () => Promise<string>; sleep: (ms: number) => Promise<void> },
	opts: { max?: number; settleMs?: number } = {}
): Promise<'restarted' | 'stayed' | 'timeout'> {
	const max = opts.max ?? RESTART_PROBES;
	const settle = opts.settleMs ?? Infinity;
	let down = false;
	for (let attempt = 1; attempt <= max; attempt++) {
		await deps.sleep(RESTART_PROBE_MS);
		try {
			const version = await deps.version();
			if (down || (before && version !== before)) return 'restarted';
			if (attempt * RESTART_PROBE_MS >= settle) return 'stayed';
		} catch {
			down = true;
		}
	}
	return 'timeout';
}

/** Why the console does not restart by itself after a restore (no supervisor), or null */
export function restartBlocked(answer: unknown): string | null {
	const v =
		answer && typeof answer === 'object'
			? (answer as { console_restart_blocked?: unknown }).console_restart_blocked
			: null;
	return typeof v === 'string' && v ? v : null;
}

/** The console's cache version now; '' when it does not answer */
export async function consoleVersionNow(status: () => Promise<{ cache_version?: string }>): Promise<string> {
	try {
		return (await status()).cache_version ?? '';
	} catch {
		return '';
	}
}

export const sleepMs = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));
