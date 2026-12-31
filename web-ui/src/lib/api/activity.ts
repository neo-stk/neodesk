/**
 * App usage reports from devices with the NeoDesk agent's activity
 * tracking (routes/activity.routes.js). Every call needs audit.view.
 * Answers come without the { success, data } envelope. `from` and `to`
 * are ISO strings compared to the report time as text.
 */

import * as v from 'valibot';
import { api } from './client.ts';
import { List } from './lists.ts';

const Str = v.pipe(
	v.optional(v.nullable(v.union([v.string(), v.number()])), ''),
	v.transform((s) => (s === null || s === undefined ? '' : String(s)))
);
const Num = v.pipe(
	v.optional(v.nullable(v.union([v.number(), v.string()])), 0),
	v.transform((n) => Number(n) || 0)
);

export interface Range {
	from?: string | undefined;
	to?: string | undefined;
}

export const ActivitySummary = v.looseObject({
	device_id: Str,
	hostname: Str,
	idle_seconds: Num,
	session_count: Num,
	total_active_seconds: Num,
	reported_at: Str
});
export type ActivitySummary = v.InferOutput<typeof ActivitySummary>;

export async function listActivity(range: Range, signal?: AbortSignal): Promise<ActivitySummary[]> {
	const out = await api(v.looseObject({ summaries: List(ActivitySummary) }), '/api/activity', {
		query: { from: range.from, to: range.to },
		signal
	});
	return out.summaries;
}

export const TopApp = v.looseObject({
	app_name: Str,
	name: Str,
	category: Str,
	total_seconds: v.optional(v.nullable(v.number())),
	session_count: Num
});
export type TopApp = v.InferOutput<typeof TopApp>;

/** Seconds an app was used */
export const appSeconds = (a: TopApp) => Number(a.total_seconds) || 0;

export async function topApps(
	id: string,
	range: Range & { limit?: number },
	signal?: AbortSignal
): Promise<TopApp[]> {
	const out = await api(
		v.looseObject({ top_apps: List(TopApp) }),
		`/api/activity/${encodeURIComponent(id)}/top`,
		{ query: { from: range.from, to: range.to, limit: range.limit }, signal }
	);
	return out.top_apps;
}

export const AppSession = v.looseObject({
	app_name: Str,
	window_title: Str,
	category: Str,
	started_at: Str,
	session_start: Str,
	duration_seconds: v.optional(v.nullable(v.number()))
});
export type AppSession = v.InferOutput<typeof AppSession>;

export async function deviceSessions(id: string, range: Range, signal?: AbortSignal): Promise<AppSession[]> {
	const out = await api(
		v.looseObject({ sessions: List(AppSession) }),
		`/api/activity/${encodeURIComponent(id)}`,
		{ query: { from: range.from, to: range.to }, signal }
	);
	return out.sessions;
}
