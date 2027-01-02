/**
 * What the Updates page knows about an update or going back that the
 * update service runs, while the server restarts in between.
 */
import type { ApplianceView } from '#lib/api/settings-system.ts';

type Run = Pick<ApplianceView, 'version' | 'request_waiting' | 'progress'>;

/** Asked for and waiting, or running */
export const inProgress = (a: Run): boolean => a.request_waiting || !!a.progress;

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
