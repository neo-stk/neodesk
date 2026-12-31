/**
 * The supporter's side of a quick support session: what its state says,
 * when it is over, and the link that opens it in the desktop app.
 *
 * waiting: the link is out. opened, asking: the app runs and asks the
 * person. allowed: Connect. declined, ended, expired: over.
 */

import { goto } from '$app/navigation';
import type { SessionState, SupportSession } from '#lib/api/onboard.ts';
import { link } from '#lib/nav.ts';

/** How often the dialog asks for the session's state */
export const POLL_MS = 2000;

export function isOver(status: SessionState): boolean {
	return status === 'declined' || status === 'ended' || status === 'expired';
}

export function canConnect(s: Pick<SupportSession, 'status' | 'device_id'>): boolean {
	return s.status === 'allowed' && !!s.device_id;
}

/** The language key (below onboard.support) of the state's line */
export function stateKey(s: Pick<SupportSession, 'status' | 'ended_by' | 'password_ready'>): string {
	switch (s.status) {
		case 'waiting':
			return 'onboard.support.state_waiting';
		case 'opened':
		case 'asking':
			return 'onboard.support.state_asking';
		case 'allowed':
			return s.password_ready ? 'onboard.support.state_allowed' : 'onboard.support.state_allowed_wait';
		case 'declined':
			return 'onboard.support.state_declined';
		case 'expired':
			// A link the supporter took back before anyone used it did not run out
			return s.ended_by === 'supporter' ? 'onboard.support.state_cancelled' : 'onboard.support.state_expired';
		default:
			if (s.ended_by === 'refused') return 'onboard.support.state_refused';
			return s.ended_by === 'timeout'
				? 'onboard.support.state_timeout'
				: s.ended_by === 'customer'
					? 'onboard.support.state_ended_customer'
					: 'onboard.support.state_ended';
	}
}

/** The tone of the state for Status */
export function stateTone(status: SessionState): string {
	if (status === 'allowed') return 'good';
	if (status === 'declined') return 'danger';
	if (isOver(status)) return 'neutral';
	return 'waiting';
}

/** The browser viewer's address, standalone in its own tab; the viewer asks the server for the password itself */
export function viewerPath(deviceId: string): string {
	return '/remote/' + encodeURIComponent(deviceId) + '?standalone=1';
}

/**
 * Where Connect goes: a new tab for the viewer, this tab for the desktop
 * app's link, and a console page (Connect by ID opens its session inside
 * the console, as Remote sessions does)
 */
export const go = {
	page(path: string): void {
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- link() adds the base
		void goto(link(path));
	},
	tab(path: string): void {
		window.open(path, '_blank');
	},
	here(url: string): void {
		window.location.href = url;
	}
};
