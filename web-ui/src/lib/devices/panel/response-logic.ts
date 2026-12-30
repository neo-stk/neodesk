/**
 * What the Response section reads from a device's response view
 * (docs/device-response.md): when to read it again, which release the
 * device made by itself, and the strings of an action's status and code.
 */
import type { ResponseAction, ResponseView } from '#lib/api/response.ts';

/** The releases a device reports as released_by (doc 6) */
export const RELEASED_BY = ['until', 'local_admin', 'server_unreachable', 'server_silent'] as const;

/** Who the server names when a part was found on the device's report */
export const FOUND_ON_DEVICE = 'unknown (found on the device)';

/**
 * The string key that stands for who set a block or isolation: "found on
 * the device", or another organization (the server leaves the name out);
 * null when the name itself is shown.
 */
export function byKey(by: string): string | null {
	if (by === FOUND_ON_DEVICE) return 'device_response.found_on_device';
	if (by === '') return 'device_response.by_other_org';
	return null;
}

/** The string key of a code the server answers (an action's or a refusal's) */
export function codeKey(code: string): string {
	return 'device_response.code_' + code;
}

/**
 * The string key of an action's status. A lock the device was told to do
 * and can't confirm comes as failed with lock_unconfirmed: its result is
 * not known.
 */
export function statusKey(a: Pick<ResponseAction, 'action' | 'status' | 'code'>): string {
	switch (a.status) {
		case 'pending':
		case 'running':
			return 'device_response.status_open';
		case 'done':
			return 'device_response.status_done';
		case 'refused':
			return 'device_response.status_refused';
		case 'failed':
			return a.action === 'lock_screen' && a.code === 'lock_unconfirmed'
				? 'device_response.status_not_known'
				: 'device_response.status_failed';
		default:
			return 'device_response.status_not_carried';
	}
}

/** Whether the device still has to answer: an action is open or the isolation unconfirmed */
export function needsRefresh(view: ResponseView): boolean {
	if (view.state.isolation === 'pending') return true;
	return view.actions.some((a) => a.status === 'pending' || a.status === 'running');
}

/**
 * The string key of a release the device made by itself, while nothing is
 * isolated any more; null when there is none to show.
 */
export function releasedKey(view: ResponseView): string | null {
	if (view.state.isolation !== 'none') return null;
	const by = view.state.report?.released_by ?? '';
	return (RELEASED_BY as readonly string[]).includes(by) ? 'device_response.released_' + by : null;
}
