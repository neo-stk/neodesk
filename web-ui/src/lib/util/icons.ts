/**
 * One icon per meaning (Material Symbols names), so the same action looks
 * the same everywhere: the kit's meanings (#lib/util/display.ts) and
 * NeoDesk's own ones for devices, sessions and requests.
 */

import { ICONS as KIT_ICONS } from '#lib/util/display.ts';

/** NeoDesk's meanings the kit doesn't have; setupKit hands them over, so Icon knows them too */
export const OWN_ICONS = {
	connect: 'desktop_windows',
	connect_app: 'open_in_new',
	guest_link: 'share',
	snapshot: 'photo_camera',
	groups: 'workspaces',
	access_policy: 'shield',
	ban: 'block',
	unban: 'lock_open',
	hold: 'lock',
	release: 'lock_open',
	organization: 'business',
	terminal: 'terminal',
	files: 'folder_open',
	run: 'play_arrow',
	network_port: 'settings_ethernet',
	power_on: 'power_settings_new',
	sleep: 'bedtime',
	power_off: 'power_off',
	billing: 'payments',
	check_now: 'network_ping',
	connect_terminal: 'terminal',
	compliance_scan: 'fact_check',
	remediate: 'build',
	update: 'system_update',
	encode: 'code',
	decode: 'text_fields',
	generate: 'summarize',
	help_request: 'support_agent',
	enrollment_request: 'how_to_reg'
} as const;

export const ICONS = { ...KIT_ICONS, ...OWN_ICONS } as const;

export type IconMeaning = keyof typeof ICONS;
