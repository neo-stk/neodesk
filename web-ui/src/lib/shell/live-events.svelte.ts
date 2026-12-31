/**
 * Real-time events for people who approve devices (public/js/app.js):
 *
 * - /ws/panel-events (the server checks enrollment.approve on upgrade):
 *   registration_pending, registration_changed and help_request. Each
 *   message goes to the notification list, updates the registration count,
 *   and goes to the pages that listen (onPanelEvents, and the window event
 *   app:refresh after an approval).
 * - The number of devices waiting for approval next to "Enrollment
 *   requests" in the sidebar: GET /api/registrations/count at start, every
 *   15 s while the tab is visible, and after each registration event.
 *   Stops after a 401.
 */

import { ApiError } from '#lib/api/client.ts';
import { poll, socket, type LiveSocket } from '#lib/state/live.ts';
import { registrationCount } from './api.ts';

export const COUNT_POLL_MS = 15_000;

class LiveEvents {
	/** Devices waiting for approval, null until known */
	registrations = $state<number | null>(null);
}

export const live = new LiveEvents();

type Listener = (payload: Record<string, unknown>) => void;
// A list of callbacks, not something markup reads
// eslint-disable-next-line svelte/prefer-svelte-reactivity
const listeners = new Set<Listener>();

/** Get every panel event; returns the function that stops it */
export function onPanelEvents(fn: Listener): () => void {
	listeners.add(fn);
	return () => listeners.delete(fn);
}

let stopCount: (() => void) | null = null;
let sock: LiveSocket | null = null;

export async function loadRegistrationCount(): Promise<void> {
	try {
		live.registrations = await registrationCount();
	} catch (err) {
		if (err instanceof ApiError && err.status === 401) stopLiveEvents();
		throw err;
	}
}

function dispatch(payload: Record<string, unknown>): void {
	const type = payload.type;
	if (type === 'registration_pending' || type === 'registration_changed') {
		void loadRegistrationCount().catch(() => {});
	}
	// An approval creates the device at once; the devices page reloads
	if (type === 'registration_changed')
		window.dispatchEvent(new CustomEvent('app:refresh', { detail: payload }));
	for (const fn of listeners) fn(payload);
}

/** Start the count and the socket (approvers only; the shell checks the permission) */
export function startLiveEvents(): void {
	if (stopCount) return;
	// A count in the navigation, like the bell's: it keeps coming while live updates are paused
	stopCount = poll(loadRegistrationCount, { every: COUNT_POLL_MS, essential: true });
	sock = socket('/ws/panel-events', {
		onmessage(data) {
			if (data && typeof data === 'object' && !Array.isArray(data)) dispatch(data as Record<string, unknown>);
		}
	});
}

export function stopLiveEvents(): void {
	stopCount?.();
	stopCount = null;
	sock?.close();
	sock = null;
}
