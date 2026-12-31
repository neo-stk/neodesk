/**
 * Time zones tab: the zone list, what a zone means right now, and the
 * billing period in that zone (old settings.js fillTimezoneSelect,
 * renderBillingPeriod). No DOM.
 */

import {
	dayKey,
	formatDate,
	formatDateTime,
	knownZone,
	shiftDay,
	timeZones,
	zoneOffset
} from '#lib/i18n/format.ts';
import { tf } from '#lib/i18n/i18n.svelte.ts';
import { ipv4, ipv6 } from '#lib/util/address.ts';

/**
 * The picker's zones: what the browser knows, the server's list, the saved
 * zone and UTC, without names the browser can't use. Names without a
 * region (UTC) first, then by name, so each region's zones are together.
 */
export function zoneChoices(saved: string, common: readonly string[]): string[] {
	return timeZones({ current: saved, extra: common })
		.map((z) => z.value)
		.filter(knownZone);
}

/** "Europe/Berlin (UTC+01:00)" */
export function zoneLabel(zone: string, at: Date = new Date()): string {
	return `${zone.replace(/_/g, ' ')} (${zoneOffset(zone, at)})`;
}

/** The custom name wins when there is one (old resolveSelectedTimezone) */
export function chosenZone(custom: string, picked: string): string {
	return custom.trim() || picked || 'UTC';
}

export interface ZoneNow {
	offset: string;
	/** Date and time there, in the reader's formats ("3 Dec 2026, 16:49") */
	time: string;
	/** First and last day of the current billing month, as long dates */
	start: string;
	end: string;
	/** First day of the next billing month */
	next: string;
}

/**
 * What the zone means now: the offset and its date and time, and the
 * calendar month there (the billing period). Null for an unknown zone.
 */
export function zoneNow(zone: string, now: Date = new Date()): ZoneNow | null {
	const offset = zoneOffset(zone, now);
	if (!offset) return null;
	const today = dayKey(now, { timeZone: zone });
	const first = `${today.slice(0, 7)}-01`;
	// The 1st plus 31 days is always in the next month
	const next = `${shiftDay(first, 31).slice(0, 7)}-01`;
	const long = (day: string) => formatDate(day, { style: 'long' });
	return {
		offset,
		time: formatDateTime(now, { timeZone: zone, label: false }),
		start: long(first),
		end: long(shiftDay(next, -1)),
		next: long(next)
	};
}

/** Server error codes and the keys that say them as sentences */
export const TIME_ERRORS: Readonly<
	Record<string, { key: string; field: 'server_timezone' | 'ntp_servers' | 'max_skew_ms' }>
> = {
	invalid_server_timezone: { key: 'settings.time.error_timezone', field: 'server_timezone' },
	invalid_ntp_servers: { key: 'settings.time.error_servers', field: 'ntp_servers' },
	invalid_max_skew: { key: 'settings.time.error_skew', field: 'max_skew_ms' }
};

/** The form's own check before saving: the server's rule (billingClockConfigService validateSettings) */
export function skewValid(ms: number): boolean {
	return Number.isFinite(ms) && ms > 0 && ms <= 600000;
}

/* ── The draft of Settings › Time ── */

export interface TimeValues {
	zone: string;
	/** A zone typed in; it wins over the picked one */
	custom: string;
	ntp_servers: string[];
	max_skew_ms: number | null;
	require_synced_clock: boolean;
	trust_os_ntp: boolean;
	[key: string]: unknown;
}

const NTP_HOST = /^[a-zA-Z0-9]([a-zA-Z0-9.-]*[a-zA-Z0-9])?$/;

/** What is wrong with one time server ('' when nothing): a host name or an IP address (IsValidNTPServerEntry) */
export function ntpServerProblem(entry: string): string {
	const s = entry.trim();
	if (!s) return '';
	return s.length <= 253 && (ipv4(s) || ipv6(s) || NTP_HOST.test(s))
		? ''
		: tf(
				'settings.time.server_invalid',
				'Enter a host name or IP address without a port, like pool.ntp.org.'
			);
}

/** The problems of the form by field */
export function timeProblems(v: TimeValues): Partial<Record<keyof TimeValues & string, string>> {
	const out: Partial<Record<string, string>> = {};
	if (!v.ntp_servers.length || v.ntp_servers.some((s) => ntpServerProblem(s)))
		out.ntp_servers = tf(
			'settings.time.error_servers_list',
			'Enter at least one time server. Each row is a host name or IP address.'
		);
	if (!skewValid(Number(v.max_skew_ms)) || v.max_skew_ms === null || !Number.isInteger(Number(v.max_skew_ms)))
		out.max_skew_ms = tf(
			'settings.time.error_skew',
			'Enter an allowed difference between 1 and 600000 milliseconds.'
		);
	return out;
}

/** What a save sends (saveClockSettings) */
export function clockPayload(v: TimeValues) {
	return {
		ntp_servers: v.ntp_servers
			.map((s) => s.trim())
			.filter(Boolean)
			.join(','),
		max_skew_ms: Number(v.max_skew_ms),
		require_synced_clock: v.require_synced_clock,
		trust_os_ntp: v.trust_os_ntp,
		server_timezone: chosenZone(v.custom, v.zone)
	};
}
