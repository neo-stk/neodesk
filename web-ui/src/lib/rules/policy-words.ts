/**
 * Policy settings in words: each setting's name and a stored value as the
 * Policies page shows it ("Session approval", "Attended", "On"). The
 * Policies page and an organization's Settings tab use the same words.
 *
 *   fieldLabel('connection.mode')            // "Session approval"
 *   valueWords('connection.mode', 'attended') // "Attended: ..."
 */

import { formatWords } from '#lib/i18n/format.ts';
import { t, tf } from '#lib/i18n/i18n.svelte.ts';
import { kindOf, type WhoApplies } from './policies.ts';

/** The string key of each setting's name, by field id ("connection.mode") */
export const FIELD_LABEL: Readonly<Record<string, string>> = {
	'connection.mode': 'policies.connection_mode',
	'connection.max_session_duration_minutes': 'policies.max_session',
	'connection.idle_lock_timeout_minutes': 'policies.idle_lock',
	'connection.wallpaper': 'policies.wallpaper_policy',
	'features.allow_file_transfer': 'policies.allow_file_transfer',
	'features.allow_clipboard': 'policies.allow_clipboard',
	'features.allow_audio': 'policies.allow_audio',
	'features.allow_recording': 'policies.allow_recording',
	'features.allow_printing': 'policies.allow_printing',
	'security.require_2fa': 'policies.require_2fa',
	'security.password_min_length': 'policies.password_min_length',
	'security.password_require_special': 'policies.password_require_special',
	'security.password_max_age_days': 'policies.password_max_age',
	'security.allowed_operators': 'policies.allowed_operators',
	'security.allow_uninstall': 'policies.allow_uninstall',
	'security.share_idle_time': 'policies.share_idle_time',
	'security.allow_shell': 'policies.allow_shell',
	'security.allow_shell_signed_out': 'policies.allow_shell_signed_out',
	'security.shell_login': 'policies.shell_login',
	'security.auto_update_headless': 'policies.auto_update_headless',
	'security.require_security_chip': 'policies.require_security_chip',
	'security.refuse_unverified_sessions': 'policies.refuse_unverified_sessions',
	'network.block_direct_p2p': 'policies.block_direct_p2p',
	'network.allowed_relay_servers': 'policies.allowed_relays',
	'network.ip_allowlist': 'policies.ip_allowlist',
	'network.ip_blocklist': 'policies.ip_blocklist',
	'update.auto_update': 'policies.auto_update',
	'update.channel': 'policies.update_channel'
};

const CHOICE_LABEL: Readonly<Record<string, string>> = {
	attended: 'policies.mode_attended',
	unattended: 'policies.mode_unattended',
	ask_always: 'policies.mode_ask',
	show: 'policies.wallpaper_show',
	hide_during_session: 'policies.wallpaper_hide_session',
	hide_always: 'policies.wallpaper_hide_always',
	stable: 'policies.channel_stable',
	beta: 'policies.channel_beta',
	account: 'policies.shell_login_account',
	device_password: 'policies.shell_login_device_password'
};

/** A setting's name; the field id when the console has none for it */
export function fieldLabel(field: string): string {
	const key = FIELD_LABEL[field];
	return key ? t(key) : field;
}

/** Settings' names as a list in the console's language: "A, B, and C" */
export function fieldList(fields: readonly string[]): string {
	return formatWords(fields.map(fieldLabel));
}

/**
 * The settings the apps take from their heartbeat's answer (the server's
 * api.policyOptions), not from the device policy:
 * they need no enrollment and no HTTPS.
 */
export const HEARTBEAT_FIELDS: ReadonlySet<string> = new Set([
	'update.auto_update',
	'update.channel',
	'security.share_idle_time'
]);

/**
 * Which app applies which of a device group's settings, in words: the
 * settings both apps apply, those only one of them applies, then whether
 * any is left that no app applies. The desktop app reads its policy only
 * when it's enrolled and the console is on HTTPS, so its sentences say
 * so, but for the settings of HEARTBEAT_FIELDS.
 */
export function appliesWords(w: WhoApplies): string {
	const headless = w.headless ?? [];
	if (!w.both.length && !w.desktop.length && !w.companion.length && !headless.length)
		return tf(
			'policies.not_applied_yet',
			'Neither NeoDesk Desktop nor NeoDesk Companion applies this group yet. It is saved and handed to devices that ask.'
		);
	const out: string[] = [];
	// The update settings reach the apps with their heartbeat, not with the
	// device policy, so they need no enrollment or HTTPS (#498)
	const both = w.both.filter((f) => !HEARTBEAT_FIELDS.has(f));
	const bothPlain = w.both.filter((f) => HEARTBEAT_FIELDS.has(f));
	const desktop = w.desktop.filter((f) => !HEARTBEAT_FIELDS.has(f));
	const desktopPlain = w.desktop.filter((f) => HEARTBEAT_FIELDS.has(f));
	if (both.length)
		out.push(
			tf(
				'policies.applied_by_both',
				"NeoDesk Desktop and NeoDesk Companion apply {settings}, NeoDesk Desktop only when it's enrolled and the console is on HTTPS.",
				{ settings: fieldList(both) }
			)
		);
	if (bothPlain.length)
		out.push(
			tf('policies.applied_by_both_plain', 'NeoDesk Desktop and NeoDesk Companion apply {settings}.', {
				settings: fieldList(bothPlain)
			})
		);
	if (desktop.length)
		out.push(
			tf(
				'policies.applied_by_desktop',
				"Only NeoDesk Desktop applies {settings}, and only when it's enrolled and the console is on HTTPS.",
				{ settings: fieldList(desktop) }
			)
		);
	if (desktopPlain.length)
		out.push(
			tf('policies.applied_by_desktop_plain', 'Only NeoDesk Desktop applies {settings}.', {
				settings: fieldList(desktopPlain)
			})
		);
	if (w.companion.length)
		out.push(
			tf('policies.applied_by_companion', 'Only NeoDesk Companion applies {settings}.', {
				settings: fieldList(w.companion)
			})
		);
	if (headless.length)
		out.push(
			tf('policies.applied_by_headless', 'NeoDesk on servers without a desktop applies {settings}.', {
				settings: fieldList(headless)
			})
		);
	if (w.none.length)
		out.push(tf('policies.applied_by_none_rest', "The other settings here aren't applied by any app yet."));
	return out.join(' ');
}

/**
 * The first releases of NeoDesk Desktop and NeoDesk Companion that apply
 * the session features and the allowed IP ranges (FIRST_APPLIED); older
 * ones apply only the rest of what whoApplies names.
 */
export const APPLIED_SINCE = { desktop: '1.6.0-rc.2', companion: '0.0.15' } as const;

/** The settings the apps of APPLIED_SINCE were the first to apply */
export const FIRST_APPLIED: ReadonlySet<string> = new Set([
	'features.allow_file_transfer',
	'features.allow_clipboard',
	'features.allow_audio',
	'features.allow_recording',
	'features.allow_printing',
	'network.ip_allowlist'
]);

/** The first releases of both apps that apply the blocked IP ranges */
export const BLOCKED_RANGES_SINCE = { desktop: '1.7.1', companion: '1.7.1' } as const;

/**
 * Which apps apply a device group's settings at all, in words, beside
 * appliesWords: from which version NeoDesk Desktop and NeoDesk Companion
 * apply the settings of the group they were late to, and that the RustDesk
 * apps apply no setting of a policy. "" for a group no app applies.
 */
export function clientWords(w: WhoApplies): string {
	const applied = [...w.both, ...w.desktop, ...w.companion];
	if (!applied.length) return '';
	const out: string[] = [];
	const late = applied.filter((f) => FIRST_APPLIED.has(f));
	if (late.length)
		out.push(
			tf(
				'policies.applied_since',
				'NeoDesk Desktop applies {settings} from version {desktop} on, NeoDesk Companion from version {companion} on. Older versions ignore them.',
				{ settings: fieldList(late), ...APPLIED_SINCE }
			)
		);
	const blocked = applied.filter((f) => f === 'network.ip_blocklist');
	if (blocked.length)
		out.push(
			tf(
				'policies.applied_since',
				'NeoDesk Desktop applies {settings} from version {desktop} on, NeoDesk Companion from version {companion} on. Older versions ignore them.',
				{ settings: fieldList(blocked), ...BLOCKED_RANGES_SINCE }
			)
		);
	out.push(
		tf(
			'policies.stock_rustdesk',
			"RustDesk apps from rustdesk.com don't read the policy, so a computer running one isn't held to these settings."
		)
	);
	return out.join(' ');
}

/** A choice in words ("Attended: ..."); the stored word when the console has none */
export function choiceLabel(value: string): string {
	const key = CHOICE_LABEL[value];
	return key ? t(key) : value;
}

export const onWord = () => tf('policies.switch_on', 'On');
export const offWord = () => tf('policies.switch_off', 'Off');

/** A stored value in words: On or Off, a choice's name, a list joined, a number as it is */
export function valueWords(field: string, value: unknown): string {
	const kind = kindOf(field);
	if (kind?.kind === 'switch') return value ? onWord() : offWord();
	if (kind?.kind === 'choice') return choiceLabel(String(value));
	if (Array.isArray(value)) return value.length ? value.join(', ') : tf('settings_ui.none', 'none');
	if (value && typeof value === 'object') return JSON.stringify(value);
	return String(value);
}
