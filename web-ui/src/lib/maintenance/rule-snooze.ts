/**
 * What the Automation page says and asks about pausing alert rules and
 * muting them for one device: the status line of a paused or muted rule,
 * the questions with their choices (pause, mute, and turning a rule off,
 * which offers a pause first), and the rules and mutes the page lists.
 * The ends themselves come from snooze.ts.
 */

import type { AlertRule, Snooze } from '#lib/api/automation.ts';
import { longOff, SNOOZE_CHOICES, snoozeUntil, type SnoozeChoice } from './snooze.ts';
import { pluralKey } from '#lib/i18n/i18n.svelte.ts';
import { wallClockText } from '#lib/i18n/format.ts';

type Translate = (key: string, values?: Record<string, string | number>) => string;

/** What the status column says about a rule's pause and mutes; null for each it lacks */
export function snoozeStatus(
	rule: Pick<AlertRule, 'pause_ends_at' | 'paused_by' | 'paused_for' | 'muted_devices'>,
	t: Translate,
	formatTime: (ms: number) => string
): { paused: string | null; muted: string | null } {
	let paused: string | null = null;
	if (rule.pause_ends_at) {
		const time = formatTime(rule.pause_ends_at);
		paused = rule.paused_by
			? t('maintenance.rule_paused_until_by', { time, name: rule.paused_by })
			: t('maintenance.rule_paused_until', { time });
	} else if (rule.paused_by) {
		// The brake's pause has no end: it lasts until someone resumes the rule
		paused = [
			t('network.status_paused'),
			...(rule.paused_for?.length ? [rule.paused_for.join(', ')] : [])
		].join(': ');
	}
	const count = rule.muted_devices ?? 0;
	const muted =
		count > 0
			? t(pluralKey('maintenance.rule_muted_one', 'maintenance.rule_muted_many', count), { count })
			: null;
	return { paused, muted };
}

/** pause: from the row menu; turn_off: before a rule goes off; mute: one device, from an alert */
export type SnoozeKind = 'pause' | 'turn_off' | 'mute';

export interface SnoozeQuestion {
	kind: SnoozeKind;
	title: string;
	message: string;
	choices: { value: SnoozeChoice; title: string }[];
	confirmLabel: string;
	/** Only when turning a rule off: the answer that turns it off for good */
	offLabel: string | null;
}

/** The dialog's text and choices; the rule's name and, for mute, the device */
export function snoozeQuestion(
	kind: SnoozeKind,
	t: Translate,
	names: { rule: string; device?: string }
): SnoozeQuestion {
	const choices = SNOOZE_CHOICES.map((value) => ({ value, title: t(`maintenance.rule_snooze_${value}`) }));
	const values = { name: names.rule, device: names.device ?? '' };
	if (kind === 'turn_off')
		return {
			kind,
			title: t('maintenance.rule_turn_off_title'),
			message: t('maintenance.rule_turn_off_message', values),
			choices,
			confirmLabel: t('maintenance.rule_pause_confirm'),
			offLabel: t('maintenance.rule_turn_off_for_good')
		};
	if (kind === 'mute')
		return {
			kind,
			title: t('maintenance.rule_mute_title'),
			message: t('maintenance.rule_mute_message', values),
			choices,
			confirmLabel: t('maintenance.rule_mute_confirm'),
			offLabel: null
		};
	return {
		kind,
		title: t('maintenance.rule_pause_title'),
		message: t('maintenance.rule_pause_message', values),
		choices,
		confirmLabel: t('maintenance.rule_pause_confirm'),
		offLabel: null
	};
}

/** The dialog's answer: an end to pause or mute until (an API time), or "off" for good */
export type SnoozeAnswer = { ends_at: string } | 'off';

/** The answer a choice gives now; null when the date picked is no end in the future */
export function snoozeAnswer(choice: SnoozeChoice, now: Date, custom = ''): SnoozeAnswer | null {
	const until = snoozeUntil(choice, now, custom);
	return until === null ? null : { ends_at: new Date(until).toISOString() };
}

/** The rules turned off, not paused, for more than 30 days, by name */
export function longOffRules(rules: AlertRule[], now: Date): AlertRule[] {
	return rules.filter((r) => longOff(r, now)).sort((a, b) => a.name.localeCompare(b.name));
}

/** The mutes for one device among the pauses and mutes (a pause has no device) */
export function deviceMutes(snoozes: Snooze[]): Snooze[] {
	return snoozes.filter((s) => s.device_id !== '');
}

/** The value for a datetime-local input: the moment in the reader's zone, to the minute */
export const localInputValue = (ms: number): string => wallClockText(ms);
