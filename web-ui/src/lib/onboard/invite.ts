/**
 * The choices of the Add a computer sheet and the body it sends.
 */

import * as v from 'valibot';
import { NewInvite, type InviteRequest } from '#lib/api/onboard.ts';
import { formatNumber } from '#lib/i18n/format.ts';
import { t } from '#lib/i18n/i18n.svelte.ts';
import type { SelectOption } from '#lib/ui/Select.svelte';

/** How long an invite works, in hours: 1 day, 7 days (default), 30 days */
export const LIFETIMES = [24, 168, 720] as const;

/** How often an invite can be used: once, 5 or 25 times, or until it expires (default, the server's most) */
export const USES = [1, 5, 25, 1000] as const;

/** The uses that stand for "until it expires" */
export const UNLIMITED_USES = 1000;

/** The folders as a select's options, "no folder" first */
export function folderOptions(folders: readonly { id: number; name: string }[]): SelectOption<number>[] {
	return [
		{ value: 0, label: t('onboard.invite.no_folder') },
		...folders.map((f) => ({ value: f.id, label: f.name }))
	];
}

/** The choice an invite was made with, 7 days when it doesn't say */
export function lifetimeOf(invite: { created_at: string; expires_at: string }): number {
	const hours = (Date.parse(invite.expires_at) - Date.parse(invite.created_at)) / 3_600_000;
	if (Number.isNaN(hours)) return 168;
	return LIFETIMES.reduce<number>(
		(best, h) => (Math.abs(h - hours) < Math.abs(best - hours) ? h : best),
		LIFETIMES[0]
	);
}

export function lifetimeOptions(): SelectOption<number>[] {
	return LIFETIMES.map((h) => ({ value: h, label: t(`onboard.invite.lifetime_${h}`) }));
}

export function usesOptions(): SelectOption<number>[] {
	return USES.map((n) => ({
		value: n,
		label:
			n === 1
				? t('onboard.invite.uses_once')
				: n === UNLIMITED_USES
					? t('onboard.invite.uses_unlimited')
					: t('onboard.invite.uses_n', { count: formatNumber(n) })
	}));
}

export interface InviteForm {
	name: string;
	/** 0 for no folder */
	folder: number;
	email: string;
	hours: number;
	uses: number;
}

/** The body of POST /api/onboard/invites. A filled-in address is mailed at once */
export function inviteBody(f: InviteForm): InviteRequest {
	const email = f.email.trim();
	const body: InviteRequest = { lifetime_hours: f.hours, uses: f.uses };
	if (f.name.trim()) body.name = f.name.trim();
	if (f.folder > 0) body.folder_id = f.folder;
	if (email) {
		body.email = email;
		body.send_email = true;
	}
	return body;
}

const KEPT = 'nd-add-computer';

/**
 * The sheet's invite, kept for this browser tab so opening the sheet again
 * shows the same download and link instead of making a new invite each
 * time. The server keeps only a fingerprint of the code, so the tab is the
 * one place that still has it.
 */
export function keptInvite(now = Date.now()): NewInvite | null {
	try {
		const out = v.safeParse(NewInvite, JSON.parse(sessionStorage.getItem(KEPT) ?? 'null'));
		return out.success && Date.parse(out.output.invite.expires_at) > now ? out.output : null;
	} catch {
		return null;
	}
}

/** Keep the sheet's invite for this tab, or forget it with null */
export function keepInvite(made: NewInvite | null): void {
	try {
		if (made) sessionStorage.setItem(KEPT, JSON.stringify(made));
		else sessionStorage.removeItem(KEPT);
	} catch {
		// Without storage the sheet makes a new invite each time
	}
}
