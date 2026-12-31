/**
 * Reports (routes/reports.routes.js and routes/trends.routes.js).
 * Reading, generating and the trends need audit.view; saving and deleting a
 * saved report need super_admin, admin or global_admin (a role check on
 * the server, not a permission). Answers come without the envelope, except
 * the trends.
 */

import * as v from 'valibot';
import { api, request, TimeMs, TimeMsOr0, wrapped } from './client.ts';
import { List, Str } from './lists.ts';

export interface ReportFilters {
	from?: string | undefined;
	to?: string | undefined;
	/** Keys of device fields shown as columns of the device lists */
	fields?: string[] | undefined;
	/** Key of the device field the Devices report groups by */
	group_by?: string | undefined;
}

export const Report = v.looseObject({
	type: Str,
	label: Str,
	generated_at: Str,
	data: v.pipe(
		v.optional(v.nullable(v.record(v.string(), v.unknown())), null),
		v.transform((d) => d ?? {})
	)
});
export type Report = v.InferOutput<typeof Report>;

export function generateReport(type: string, filters: ReportFilters): Promise<Report> {
	return api(Report, '/api/reports/generate', { method: 'POST', body: { type, ...filters } });
}

/**
 * The report as CSV text and the file name the server gives it
 * (`<type>-report-YYYY-MM-DD.csv`, dated in its time zone); `section`
 * names the list in the data to export
 */
export async function reportCsv(
	type: string,
	filters: ReportFilters,
	section?: string
): Promise<{ text: string; filename: string }> {
	let filename = '';
	const out = await request('/api/reports/generate/csv', {
		method: 'POST',
		body: { type, ...filters, section },
		onHeaders: (h) => {
			filename = (h.get('Content-Disposition') ?? '').match(/filename="?([^";]+)"?/i)?.[1] ?? '';
		}
	});
	return { text: typeof out === 'string' ? out : '', filename };
}

export const SavedReport = v.looseObject({
	id: v.union([v.number(), v.string()]),
	title: Str,
	name: Str,
	report_type: Str,
	type: Str,
	created_by: Str,
	created_at: Str
});
export type SavedReport = v.InferOutput<typeof SavedReport>;

export function listSavedReports(signal?: AbortSignal): Promise<SavedReport[]> {
	return api(v.array(SavedReport), '/api/reports/saved', { signal });
}

const JsonObject = v.pipe(
	v.optional(v.nullable(v.union([v.string(), v.record(v.string(), v.unknown())])), null),
	v.transform((p): Record<string, unknown> => {
		if (!p) return {};
		if (typeof p !== 'string') return p;
		try {
			const parsed: unknown = JSON.parse(p);
			return parsed && typeof parsed === 'object' && !Array.isArray(parsed)
				? (parsed as Record<string, unknown>)
				: {};
		} catch {
			return {};
		}
	})
);

export const SavedReportFull = v.looseObject({
	...SavedReport.entries,
	filters: JsonObject,
	payload: JsonObject
});
export type SavedReportFull = v.InferOutput<typeof SavedReportFull>;

export function getSavedReport(id: number | string): Promise<SavedReportFull> {
	return api(SavedReportFull, `/api/reports/saved/${encodeURIComponent(String(id))}`);
}

/** Generates the report again and stores it. Needs super_admin, admin or global_admin */
export function saveReport(type: string, title: string, filters: ReportFilters) {
	return api(SavedReport, '/api/reports/save', { method: 'POST', body: { type, title, ...filters } });
}

/** Needs super_admin, admin or global_admin */
export function deleteSavedReport(id: number | string) {
	return request(`/api/reports/saved/${encodeURIComponent(String(id))}`, { method: 'DELETE' });
}

/* ── Device fields a report can show ── */

export const ReportField = v.looseObject({
	key: v.string(),
	label: Str,
	type: Str,
	org_id: Str,
	restricted: v.optional(v.boolean(), false)
});
export type ReportField = v.InferOutput<typeof ReportField>;

export const ReportFields = v.looseObject({
	/** The fields the account sees; fields of different organizations can share a key */
	fields: List(ReportField),
	/** The report types that show device fields */
	types: List(v.string()),
	max_columns: v.optional(v.number(), 20)
});
export type ReportFields = v.InferOutput<typeof ReportFields>;

/** Needs audit.view, like every report */
export function listReportFields(signal?: AbortSignal): Promise<ReportFields> {
	return api(ReportFields, '/api/reports/device-fields', { signal });
}

/* ── Schedules: a saved report mailed every day, week or month ── */

const NullableStr = v.pipe(
	v.optional(v.nullable(v.string()), null),
	v.transform((s) => s ?? null)
);

export const ScheduleRecipient = v.looseObject({
	user: v.optional(v.string()),
	email: v.optional(v.string())
});
export type ScheduleRecipient = v.InferOutput<typeof ScheduleRecipient>;

export const ReportSchedule = v.looseObject({
	enabled: v.boolean(),
	frequency: Str,
	/** 0 (Sunday) to 6, for a weekly schedule */
	weekday: v.optional(v.number(), 1),
	/** 1 to 31, for a monthly schedule */
	day: v.optional(v.number(), 1),
	/** "HH:MM" in the server's time zone */
	time_of_day: Str,
	recipients: List(ScheduleRecipient),
	format: Str,
	/** The account the schedule runs as: recipients get what it may see */
	owner: Str,
	/** Device field columns and grouping, for a report that lists devices */
	fields: List(v.string()),
	group_by: Str
});
export type ReportSchedule = v.InferOutput<typeof ReportSchedule>;

export const ScheduleInfo = v.looseObject({
	schedule: v.optional(v.nullable(ReportSchedule), null),
	status: v.looseObject({
		last_attempt_at: NullableStr,
		last_success_at: NullableStr,
		last_error: NullableStr,
		last_sent: v.optional(v.number(), 0),
		/** Why the server turned the schedule off: owner_missing, owner_disabled, owner_no_access */
		stopped: Str
	}),
	next: v.looseObject({ at: NullableStr, time_zone: Str }),
	/** The console can send mail; without it no schedule sends anything */
	mail_ready: v.optional(v.boolean(), false),
	formats: v.optional(v.array(v.string()), ['csv'])
});
export type ScheduleInfo = v.InferOutput<typeof ScheduleInfo>;

/** What a save sends: the whole schedule */
export interface ScheduleBody {
	enabled: boolean;
	frequency: string;
	weekday?: number;
	day?: number;
	time_of_day: string;
	recipients: ScheduleRecipient[];
	format: string;
	fields?: string[];
	group_by?: string;
}

function schedulePath(id: number | string, rest = ''): string {
	return `/api/reports/saved/${encodeURIComponent(String(id))}/schedule${rest}`;
}

/** Needs super_admin, admin or global_admin, like every schedule call */
export function getReportSchedule(id: number | string, signal?: AbortSignal): Promise<ScheduleInfo> {
	return api(ScheduleInfo, schedulePath(id), { signal });
}

/** The account that saves becomes the schedule's owner */
export function saveReportSchedule(id: number | string, body: ScheduleBody): Promise<ScheduleInfo> {
	return api(ScheduleInfo, schedulePath(id), { method: 'PUT', body });
}

export function deleteReportSchedule(id: number | string) {
	return request(schedulePath(id), { method: 'DELETE' });
}

const SentNow = v.looseObject({ sent: v.optional(v.number(), 0) });

/** Mails the report now, for the period a run at this moment covers */
export function sendReportNow(id: number | string) {
	return api(SentNow, schedulePath(id, '/send'), { method: 'POST', body: {} });
}

const ScheduleRow = v.looseObject({
	report_id: v.number(),
	enabled: v.boolean(),
	last_error: NullableStr,
	stopped: Str
});
export type ScheduleRow = v.InferOutput<typeof ScheduleRow>;

/** The schedules of the saved reports the account may read */
export function listReportSchedules(signal?: AbortSignal): Promise<ScheduleRow[]> {
	return api(v.array(ScheduleRow), '/api/reports/schedules', { signal });
}

const RecipientAccount = v.looseObject({
	username: v.string(),
	has_email: v.optional(v.boolean(), false)
});
export type RecipientAccount = v.InferOutput<typeof RecipientAccount>;

/** The accounts a schedule can mail, and whether each has an address */
export function listScheduleRecipients(signal?: AbortSignal): Promise<RecipientAccount[]> {
	return api(v.array(RecipientAccount), '/api/reports/schedule-recipients', { signal });
}

/* ── Trends (last days of sessions and help requests) ── */

/** A session's start and end, and a help request's times, in milliseconds */
const TrendSession = v.pipe(
	v.looseObject({ started_at: TimeMsOr0, ended_at: TimeMs }),
	v.transform((s) => ({ start: s.started_at, end: s.ended_at }))
);
const TrendHelp = v.pipe(
	v.looseObject({ created_at: TimeMsOr0, updated_at: TimeMs, status: Str }),
	v.transform((h) => ({ created: h.created_at, updated: h.updated_at, status: h.status }))
);

export const Trends = v.looseObject({
	days: v.optional(v.number()),
	sessions: List(TrendSession),
	help: List(TrendHelp),
	devices_checked: v.pipe(
		v.optional(v.nullable(v.number()), 0),
		v.transform((n) => n ?? 0)
	),
	devices_total: v.pipe(
		v.optional(v.nullable(v.number()), 0),
		v.transform((n) => n ?? 0)
	)
});
export type Trends = v.InferOutput<typeof Trends>;

export function getTrends(days: number, signal?: AbortSignal): Promise<Trends> {
	return api(wrapped(Trends), '/api/reports/trends', { query: { days }, signal });
}
