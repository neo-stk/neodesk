/**
 * Maintenance windows (console/routes/maintenance, mounted at
 * /api/maintenance): times in which the alerts of some devices are held
 * instead of sent, with a grace time after each run. Reading the windows
 * and which devices they hold needs device.view; creating, changing,
 * ending, extending and deleting them needs org.manage_devices, and a
 * window for the whole server (scope "all") also server.config.
 *
 * Refusals carry a code: maintenance_scope (devices outside the account's
 * scope), maintenance_whole_server, maintenance_unknown_targets,
 * maintenance_schedule, maintenance_name, maintenance_not_running.
 */

import * as v from 'valibot';
import { api, request, TimeMsOr0, wrapped } from './client.ts';
import { Num, Str } from './lists.ts';

const enc = encodeURIComponent;

export const WINDOW_STATES = ['running', 'grace', 'upcoming', 'over'] as const;
export type WindowState = (typeof WINDOW_STATES)[number];

export const Window = v.looseObject({
	id: v.pipe(v.union([v.string(), v.number()]), v.transform(String)),
	name: Str,
	note: Str,
	/** Fleet-task targets, one per line: device ids, group names, org:, group:, tag:, site:, or "all" */
	scope: Str,
	/** once, weekly or cron */
	schedule: Str,
	starts_at: TimeMsOr0,
	ends_at: TimeMsOr0,
	days: v.optional(v.nullable(v.array(v.string())), []),
	start_time: Str,
	duration_minutes: Num,
	cron: Str,
	/** The window's own zone; '' for the server's */
	time_zone: Str,
	grace_minutes: Num,
	/** '' (made on the Automation page), devices (device list) or fleet_task */
	source: Str,
	created_by: Str,
	/** The zone its times are read in */
	zone: Str,
	state: v.optional(v.picklist(WINDOW_STATES), 'over'),
	/** The run that is on now, or the next one; 0 when there is none */
	run_starts_at: TimeMsOr0,
	run_ends_at: TimeMsOr0,
	/** How many devices it holds now; -1 for the whole server */
	devices: Num,
	/** How many alerts it held */
	held: Num,
	can_edit: v.optional(v.boolean(), false)
});
export type MaintenanceWindow = v.InferOutput<typeof Window>;

const WindowList = wrapped(
	v.looseObject({
		windows: v.optional(v.nullable(v.array(Window)), []),
		server_zone: Str
	})
);

export interface WindowList {
	windows: MaintenanceWindow[];
	serverZone: string;
}

/** The windows the account sees, running ones first; state narrows them (running includes grace) */
export async function listWindows(state: WindowState | '' = '', signal?: AbortSignal): Promise<WindowList> {
	const out = await api(WindowList, '/api/maintenance/windows', {
		query: state ? { state } : undefined,
		signal
	});
	return { windows: out.windows ?? [], serverZone: out.server_zone };
}

/** What create and update take; every field is optional on an update */
export interface WindowBody {
	name?: string;
	note?: string;
	/** One target per line */
	scope?: string;
	/** Device ids; used instead of scope when given */
	devices?: string[];
	/** Starts a window that runs once, now, for that many minutes */
	minutes?: number;
	schedule?: 'once' | 'weekly' | 'cron';
	starts_at?: string;
	ends_at?: string;
	days?: string[];
	start_time?: string;
	duration_minutes?: number;
	cron?: string;
	/** '' for the server's zone */
	time_zone?: string;
	grace_minutes?: number;
	/** "devices" when started from the device list */
	source?: 'devices';
}

const Saved = wrapped(v.looseObject({ window: Window }));

export async function createWindow(body: WindowBody): Promise<MaintenanceWindow> {
	return (await api(Saved, '/api/maintenance/windows', { method: 'POST', body })).window;
}

export async function updateWindow(id: string, body: WindowBody): Promise<MaintenanceWindow> {
	return (await api(Saved, `/api/maintenance/windows/${enc(id)}`, { method: 'PATCH', body })).window;
}

export async function deleteWindow(id: string): Promise<void> {
	await request(`/api/maintenance/windows/${enc(id)}`, { method: 'DELETE' });
}

/** Ends the run that is on now; the grace time follows */
export async function endWindow(id: string): Promise<MaintenanceWindow> {
	return (await api(Saved, `/api/maintenance/windows/${enc(id)}/end`, { method: 'POST', body: {} })).window;
}

/** The run that is on (or in its grace time) ends that many minutes later */
export async function extendWindow(id: string, minutes: number): Promise<MaintenanceWindow> {
	return (
		await api(Saved, `/api/maintenance/windows/${enc(id)}/extend`, { method: 'POST', body: { minutes } })
	).window;
}

export const HeldDevice = v.looseObject({
	window_id: Str,
	window_name: Str,
	/** The end of the run; the grace time follows */
	ends_at: TimeMsOr0,
	/** The run is over and the grace time runs */
	grace: v.optional(v.boolean(), false),
	/** The window's grace time in minutes */
	grace_minutes: Num,
	/** The account may end the run now (Manage devices, sees every device of the window) */
	can_end: v.optional(v.boolean(), false),
	/** The account may extend the run (not a fleet task's open window) */
	can_extend: v.optional(v.boolean(), false)
});
export type HeldDevice = v.InferOutput<typeof HeldDevice>;

const HeldList = wrapped(
	v.looseObject({
		devices: v.optional(v.nullable(v.record(v.string(), HeldDevice)), {}),
		all: v.optional(v.nullable(HeldDevice), null)
	})
);

export interface HeldDevices {
	/** By device id */
	devices: Record<string, HeldDevice>;
	/** A window for the whole server that holds every device now, or null */
	all: HeldDevice | null;
}

/** The devices a window holds now (in the account's scope); deviceId asks for one */
export async function heldDevices(deviceId = '', signal?: AbortSignal): Promise<HeldDevices> {
	const out = await api(HeldList, '/api/maintenance/devices', {
		query: deviceId ? { device_id: deviceId } : undefined,
		signal
	});
	return { devices: out.devices ?? {}, all: out.all ?? null };
}
