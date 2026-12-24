/**
 * What an alert rule saw, as the Alerts tab shows it (#583): the alert
 * history keeps it beside the stored English message (alertreading.Stored
 * on the server), and this writes it in the reader's language and formats
 * with the strings the alert mails use: "CPU use (%): 1,092.5, above 90",
 * "Warranty end: 5 Jan 2027 (33 days left)".
 */
import { formatDate, formatDuration, formatNumber } from '#lib/i18n/format.ts';

type T = (key: string, params?: Record<string, string | number>) => string;

export interface AlertReading {
	kind?: string;
	metric?: string;
	op?: string;
	value?: number;
	threshold?: number;
	field?: string;
	date?: string;
	left?: number;
	days?: number;
	/** Kind "wazuh": the Wazuh rule, its level, the device ("name (id)") or agent, the alert's description */
	wazuh_rule?: string;
	level?: number;
	device?: string;
	description?: string;
	/**
	 * Kind "security": what a built-in alert was about, how many there were,
	 * the first of them by name; of a detection "<what>:<account>"
	 */
	about?: string;
	count?: number;
	items?: string[];
}

/** The built-in rules of the security alerts (alerts.SecurityRuleTypes on the server), by what they are about */
const SECURITY_RULES: Record<string, string> = {
	security_new_device: 'new_device',
	security_join_request: 'join_request',
	security_failed_signin: 'failed_signin',
	security_detection: 'detection'
};

/** The name of an alert's built-in rule in the reader's language; '' for a rule people made */
export function builtInRuleName(ruleType: string, t: T): string {
	const about = SECURITY_RULES[ruleType];
	return about ? say(t, `security_alerts.rule_${about}`) : '';
}

const OPS: Record<string, string> = {
	gt: 'gt',
	gte: 'gte',
	lt: 'lt',
	lte: 'lte',
	eq: 'eq',
	neq: 'neq',
	'>': 'gt',
	'>=': 'gte',
	'<': 'lt',
	'<=': 'lte',
	'==': 'eq',
	'=': 'eq',
	'!=': 'neq'
};

const num = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v);

/** The text a key gives, or '' when the language lacks it (t answers the key) */
function say(t: T, key: string, params?: Record<string, string | number>): string {
	const text = t(key, params);
	return text === key ? '' : text;
}

const days = (n: number) => formatDuration(Math.abs(n) * 86400);

/**
 * The reading in the reader's words; '' when there is none or it can't be
 * read, and the tab then shows the stored message.
 */
export function readingText(stored: unknown, t: T): string {
	if (!stored || typeof stored !== 'object') return '';
	const reading = stored as AlertReading;
	if (reading.kind === 'metric') {
		const op =
			OPS[
				String(reading.op ?? '')
					.trim()
					.toLowerCase()
			];
		if (!op || !reading.metric || !num(reading.value) || !num(reading.threshold)) return '';
		const metric = say(t, `automation.type_${reading.metric}`) || reading.metric;
		return say(t, `automation.reading_${op}`, {
			metric,
			value: formatNumber(reading.value, { maximumFractionDigits: 2 }),
			threshold: formatNumber(reading.threshold, { maximumFractionDigits: 2 })
		});
	}
	if (reading.kind === 'date') {
		const field = reading.field ?? '';
		if (!field || !num(reading.left) || !num(reading.days)) return '';
		if (!reading.date) {
			return reading.days === 0
				? say(t, 'automation.reading_date_restricted_today', { field })
				: say(t, 'automation.reading_date_restricted', { field, days: days(reading.days) });
		}
		const date = formatDate(reading.date);
		if (reading.left > 0)
			return say(t, 'automation.reading_date_ahead', { field, date, days: days(reading.left) });
		if (reading.left < 0)
			return say(t, 'automation.reading_date_past', { field, date, days: days(reading.left) });
		return say(t, 'automation.reading_date_today', { field, date });
	}
	if (reading.kind === 'wazuh') {
		if (!reading.wazuh_rule || !num(reading.level)) return '';
		const params = {
			rule: reading.wazuh_rule,
			level: formatNumber(reading.level),
			device: reading.device ?? '',
			description: reading.description ?? ''
		};
		return say(t, reading.device ? 'wazuh_alerts.reading' : 'wazuh_alerts.reading_no_device', params);
	}
	if (reading.kind === 'security') {
		if (!reading.about || !num(reading.count)) return '';
		let items = reading.items ?? [];
		if (reading.about === 'detection')
			items = items.map((it) => {
				const [what, ...account] = it.split(':');
				return say(t, `channels.msg.security_${what}`, { subject: account.join(':') });
			});
		let list = items.join(', ');
		if (reading.count > items.length)
			list += ' ' + say(t, 'security_alerts.more', { count: formatNumber(reading.count - items.length) });
		return say(t, `security_alerts.message_${reading.about}`, { count: formatNumber(reading.count), list });
	}
	return '';
}
