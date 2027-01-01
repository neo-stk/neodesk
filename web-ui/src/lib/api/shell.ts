/**
 * The shell of a device without a desktop (A283), or of a managed Mac
 * while nobody is signed in (#1283): who it runs as, and
 * setting that.
 *
 *   GET /api/devices/{id}/shell        getShell
 *   PUT /api/devices/{id}/shell-user   setShellUser ('' goes back to the join's account)
 */
import * as v from 'valibot';
import { api, BoolLike, Text } from './client.ts';

export const ShellState = v.object({
	/** The device runs NeoDesk Headless */
	headless: v.optional(BoolLike, false),
	/** The account the shell runs as, '' for none (the shell stays closed) */
	shell_user: v.optional(Text, ''),
	/** console, device or none */
	source: v.optional(Text, 'none'),
	reported_user: v.optional(Text, ''),
	console_user: v.optional(Text, ''),
	/** The device was joined to take root from the console */
	root_allowed: v.optional(BoolLike, false),
	/** This account may open a shell here: Open a shell on devices and the terminal feature */
	/** A managed Mac that opens such sessions while nobody is signed in */
	managed_mac: v.optional(BoolLike, false),
	/** Its service said a moment ago that nobody is, and the Mac is online */
	nobody_signed_in: v.optional(BoolLike, false),
	/** Whether its organizations let them in, and which ones don't, as far as this account may see them */
	signed_out: v.optional(
		v.nullable(
			v.object({
				allowed: v.optional(BoolLike, false),
				blocked_by: v.optional(v.array(v.object({ id: Text, name: Text })), []),
				blocked_elsewhere: v.optional(BoolLike, false)
			})
		),
		null
	),
	may_shell: v.optional(BoolLike, false)
});
export type ShellState = v.InferOutput<typeof ShellState>;

export function getShell(id: string, signal?: AbortSignal): Promise<ShellState> {
	return api(ShellState, `/api/devices/${encodeURIComponent(id)}/shell`, { signal, activity: false });
}

export function setShellUser(id: string, user: string): Promise<ShellState> {
	return api(ShellState, `/api/devices/${encodeURIComponent(id)}/shell-user`, {
		method: 'PUT',
		body: { shell_user: user }
	});
}
