/**
 * Tickets by email without a DOM: what a mailbox's last read says, how
 * the port follows the security, and the words for what became of a mail
 * of the log and for a poll. The panel, its sheet and their tests use
 * these.
 */

import { formatBytes, formatNumber } from '#lib/i18n/format.ts';
import { LIMITS } from '#lib/limits.ts';
import {
	IMAP_PORTS,
	type MailboxCheck,
	type MailLogEntry,
	type Mailbox,
	type MailboxRun,
	type MailSecurity
} from '#lib/api/mail-intake.ts';
import { t } from '#lib/i18n/i18n.svelte.ts';

/** off: switched off; new: never read yet; ok: the last read worked; error: it failed */
export type MailboxState = 'off' | 'new' | 'ok' | 'error';

export function mailboxState(m: Pick<Mailbox, 'enabled' | 'last_poll_at' | 'last_error'>): MailboxState {
	if (!m.enabled) return 'off';
	if (m.last_error) return 'error';
	return m.last_poll_at ? 'ok' : 'new';
}

/**
 * The port after the security changed: it moves along while it is empty
 * or still the other security's port, and stays once someone typed one.
 */
export function portFor(security: MailSecurity, port: string | number | null, typed: boolean): string {
	const now = String(port ?? '').trim();
	if (typed && now) return now;
	const ports = Object.values(IMAP_PORTS).map(String);
	return !now || ports.includes(now) ? String(IMAP_PORTS[security]) : now;
}

const SENT_KINDS = ['confirm', 'comment', 'status'] as const;
const IGNORED = [
	'auto_submitted',
	'auto_reply',
	'bulk',
	'bounce',
	'own_mail',
	'rate_limited',
	'no_sender',
	'too_large',
	'duplicate'
] as const;

/** What became of a mail, in words: "Ticket opened", "Left alone", "Not sent" */
export function outcomeText(m: Pick<MailLogEntry, 'direction' | 'outcome'>): string {
	if (m.outcome === 'failed')
		return m.direction === 'out' ? t('mailintake.outcome_not_sent') : t('mailintake.outcome_failed');
	if (m.outcome === 'ticket' || m.outcome === 'comment' || m.outcome === 'ignored' || m.outcome === 'sent')
		return t(`mailintake.outcome_${m.outcome}`);
	return m.outcome;
}

/**
 * Why a mail was left alone, which mail was sent, or why one could not be
 * read or sent, in words. '' when there is nothing to say. A mail that
 * failed to go out carries "<kind>: <what the mail server said>".
 */
export function reasonText(m: Pick<MailLogEntry, 'direction' | 'outcome' | 'reason'>): string {
	const reason = m.reason.trim();
	if (!reason) return '';
	if (m.direction === 'out') {
		const at = reason.indexOf(':');
		const kind = at < 0 ? reason : reason.slice(0, at).trim();
		const what = (SENT_KINDS as readonly string[]).includes(kind) ? t(`mailintake.sent_${kind}`) : kind;
		if (m.outcome !== 'failed') return what;
		const error = at < 0 ? '' : reason.slice(at + 1).trim();
		return error ? t('mailintake.sent_failed', { kind: what, error }) : what;
	}
	if (reason === 'unreadable') return t('mailintake.reason_unreadable');
	if (reason === 'too_large')
		return t('mailintake.reason_too_large', { size: formatBytes(LIMITS.mailIntakeMailBytes) });
	if ((IGNORED as readonly string[]).includes(reason)) return t(`mailintake.reason_${reason}`);
	return reason;
}

/** What a poll on request did, in one line */
export function runText(r: MailboxRun): string {
	if (r.busy) return t('mailintake.run_busy');
	if (!r.ok) return r.error || t('mailintake.run_failed');
	const x = r.result;
	if (x.started) return t('mailintake.run_started');
	if (!x.tickets && !x.comments && !x.ignored && !x.failed) return t('mailintake.run_nothing');
	return t('mailintake.run_done', {
		tickets: x.tickets,
		comments: x.comments,
		ignored: x.ignored,
		failed: x.failed
	});
}

/** What a connection test found, in one line */
export function checkText(c: MailboxCheck, folder: string): string {
	if (!c.ok) return c.error || t('mailintake.test_failed');
	return t('mailintake.test_ok', { folder: folder || 'INBOX', count: formatNumber(c.messages) });
}
