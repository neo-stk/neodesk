/**
 * Devices › Add devices (/devices/add) without a DOM: its 5 simplified
 * tabs, which ones an account gets, and which one ?tab= opens.
 * - invites ("Quick setup"): Companion install links + silent Windows rollout
 * - tokens ("Tokens & codes"): device/rollout tokens + pairing codes
 * - companion: release import, auto-import, versions, staged rollout
 * - server: headless Linux / Windows Server
 * - manual: RustDesk / Desktop manual setup, QR, diagram, API key
 * Legacy tab ids (agents, receiver, silent-install, pairing) map cleanly.
 * Tested in tests/unit/devices-area/devices-add.test.ts.
 */

import { isAdminRole } from '#lib/clients/companion.ts';

export const ADD_TABS = ['invites', 'tokens', 'companion', 'server', 'manual'] as const;
export type AddTab = (typeof ADD_TABS)[number];

/** The sentence under the page title for each tab */
export const ADD_TAB_DESC: Readonly<Record<AddTab, string>> = {
	invites: 'devices_add.invites_desc',
	tokens: 'tokens.page_description',
	companion: 'companion.page_description',
	server: 'headless.add_description',
	manual: 'keys.page_description'
};

export interface AddTabContext {
	can: (permission: string) => boolean;
	role: string | null | undefined;
}

const NEEDS: Readonly<Record<AddTab, (c: AddTabContext) => boolean>> = {
	// Quick setup: install links (enrollment.approve) and silent rollout (enrollment.manage)
	invites: (c) => c.can('enrollment.approve') || c.can('enrollment.manage'),
	// Tokens & codes: device tokens (enrollment.manage) and pairing codes (enrollment.approve)
	tokens: (c) => c.can('enrollment.manage') || c.can('enrollment.approve'),
	// requireAdmin on the server
	companion: (c) => isAdminRole(c.role),
	// A server without a desktop joins with an invite link (A282)
	server: (c) => c.can('enrollment.approve'),
	// The values a client needs, for the accounts that let computers join
	manual: (c) => c.can('enrollment.manage') || c.can('enrollment.approve')
};

/** The tabs this account gets, in order */
export function addTabs(ctx: AddTabContext): AddTab[] {
	return ADD_TABS.filter((tab) => NEEDS[tab](ctx));
}

/** Legacy tab ids mapped to the simplified tabs */
const OLD_TABS: Readonly<Record<string, AddTab>> = {
	agents: 'companion',
	receiver: 'invites',
	'silent-install': 'invites',
	pairing: 'tokens'
};

/** ?tab= as one of the account's tabs (any letter case, legacy ids too); anything else is the first */
export function pickAddTab(raw: string | null | undefined, tabs: readonly AddTab[]): AddTab {
	const lower = String(raw ?? '').toLowerCase();
	const name = OLD_TABS[lower] ?? lower;
	return tabs.find((tab) => tab === name) ?? tabs[0] ?? 'manual';
}
