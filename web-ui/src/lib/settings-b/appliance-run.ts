/**
 * What the Updates page knows about an update or going back that the
 * update service runs, while the server restarts in between.
 */
import type { ApplianceView } from '#lib/api/settings-system.ts';

type Run = Pick<ApplianceView, 'version' | 'request_waiting' | 'progress'>;

/** Asked for and waiting, or running */
export const inProgress = (a: Run): boolean => a.request_waiting || !!a.progress;

/** What this page asked the update service for */
export type Asked = { kind: 'install' | 'upload' | 'go_back'; version: string };

/** The version in the name a release gives its update file, '' for another name */
export const bundleVersion = (file: string): string =>
	/^neodesk-appliance-(\d[\w.-]*?)-linux-/.exec(file)?.[1] ?? '';

/** The text for what runs or waits: its key and the version it names, null while nothing does */
export function runText(a: Run, asked: Asked | null): { key: string; version: string } | null {
	const step = (key: string, version: string) => ({ key: `updates.appliance.${key}`, version });
	if (a.progress) {
		const version = a.progress.version || asked?.version || '';
		const known = ['download', 'check', 'backup', 'go_back'].includes(a.progress.step ?? '');
		return step(`step_${known ? a.progress.step : 'install'}`, version);
	}
	if (!a.request_waiting) return null;
	if (asked?.kind === 'go_back') return step('step_go_back', asked.version);
	// The server doesn't say what waits: only what was asked for here has a version
	return asked?.version ? step('requested_note', asked.version) : step('requested_any', '');
}

/**
 * Takes each state the page gets. Once a run is over and the server has
 * another version than when it began, the page's code is the old one:
 * `reload` is called.
 */
export function watchRun(reload: () => void): (state: Run) => void {
	let before = '';
	return (state) => {
		if (inProgress(state)) {
			before ||= state.version ?? '';
			return;
		}
		const changed = !!before && !!state.version && state.version !== before;
		before = '';
		if (changed) reload();
	};
}
