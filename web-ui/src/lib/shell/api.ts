/**
 * Endpoints the shell calls: notifications, the registration count,
 * sign-out and session check, and people for the global search.
 */

import * as v from 'valibot';
import { api, request, wrapped, BoolLike, Text, NumLike, TimeMs } from '#lib/api/client.ts';

/* ── Notifications: GET /api/nd/notifications, POST .../:id/read, POST .../read-all ── */

const NotifId = v.pipe(v.union([v.string(), v.number()]), v.transform(String));

export interface Notification {
	id: string;
	kind: string;
	title: string;
	hostname: string;
	device_id: string;
	platform: string;
	ip: string;
	message: string;
	link: string;
	status: string;
	read: boolean;
	created_at: string;
	/** Tickets: the name the person at the computer gave, or the sender of the mail */
	reporter: string;
	/** Tickets: where they came from, 'device' or 'mail'; '' for other kinds */
	source: string;
	/** A device back after a restart: when the account restarted it; '' for other kinds */
	restarted_at?: string;
}

export const Notification = v.pipe(
	v.looseObject({
		id: NotifId,
		kind: Text,
		title: Text,
		hostname: Text,
		device_id: Text,
		platform: Text,
		ip: Text,
		message: Text,
		link: Text,
		status: Text,
		read: BoolLike,
		created_at: Text,
		reporter: Text,
		source: Text,
		restarted_at: Text
	}),
	v.transform((n): Notification => ({
		id: n.id,
		kind: n.kind ?? '',
		title: n.title ?? '',
		hostname: n.hostname ?? '',
		device_id: n.device_id ?? '',
		platform: n.platform ?? '',
		ip: n.ip ?? '',
		message: n.message ?? '',
		link: n.link ?? '',
		status: n.status ?? '',
		read: n.read ?? false,
		created_at: n.created_at ?? '',
		reporter: n.reporter ?? '',
		source: n.source ?? '',
		restarted_at: n.restarted_at ?? ''
	}))
);

/** `{ items, unread_count }`, or a bare array from older servers */
export const NotificationList = v.union([
	v.looseObject({
		items: v.optional(v.array(Notification), []),
		unread_count: v.optional(v.nullable(v.unknown()))
	}),
	v.pipe(
		v.array(Notification),
		v.transform((items) => ({ items, unread_count: null as unknown }))
	)
]);

export const NOTIFICATION_LIMIT = 10;

export async function listNotifications(): Promise<{ items: Notification[]; unread: number }> {
	const out = await api(NotificationList, '/api/nd/notifications', {
		query: { limit: NOTIFICATION_LIMIT }
	});
	const n = Number(out.unread_count);
	const unread =
		out.unread_count !== null && out.unread_count !== undefined && Number.isFinite(n) && n >= 0
			? n
			: out.items.filter((i) => !i.read).length;
	return { items: out.items, unread };
}

export function markNotificationRead(id: string): Promise<unknown> {
	// Sent as the person follows the notification's link, so it must survive leaving the page
	return request(`/api/nd/notifications/${encodeURIComponent(id)}/read`, { method: 'POST', keepalive: true });
}

export function markAllNotificationsRead(): Promise<unknown> {
	return request('/api/nd/notifications/read-all', { method: 'POST' });
}

/* ── Registrations waiting for approval: GET /api/registrations/count ── */

const Count = v.looseObject({ count: v.optional(v.unknown()) });

export async function registrationCount(signal?: AbortSignal): Promise<number> {
	const out = await api(Count, '/api/registrations/count', { signal });
	const n = Number(out.count);
	return Number.isFinite(n) ? Math.max(0, n) : 0;
}

/* ── Session: POST /api/auth/logout, GET /api/auth/verify ── */

export function logout(): Promise<unknown> {
	return request('/api/auth/logout', { method: 'POST' });
}

const OptionalNum = v.optional(v.nullable(NumLike));

export const SessionInfo = v.looseObject({
	session: v.optional(
		v.looseObject({
			last_activity_at: TimeMs,
			idle_timeout_ms: OptionalNum,
			max_age_ms: OptionalNum,
			warn_before_ms: OptionalNum,
			absolute_expires_at: TimeMs,
			server_now: TimeMs
		})
	)
});
export type SessionInfo = v.InferOutput<typeof SessionInfo>;

/** activity: the person is here (the session guard's ping), so the server's idle clock restarts */
export function verifySession(activity = false): Promise<SessionInfo> {
	return api(SessionInfo, '/api/auth/verify', { activity });
}

/* ── People for the global search: GET /api/users ── */

const SearchUserRow = v.looseObject({ username: Text, email: Text, role: Text });
const UserList = wrapped(v.looseObject({ users: v.array(SearchUserRow) }));

export async function listUsersForSearch(): Promise<{ username: string; email: string; role: string }[]> {
	const out = await api(UserList, '/api/users');
	return out.users
		.map((u) => ({ username: u.username ?? '', email: u.email ?? '', role: u.role ?? '' }))
		.filter((u) => u.username);
}
