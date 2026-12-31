/**
 * Tickets by email (console/routes/mailintake, package console/mailintake):
 * the mailboxes the server reads over IMAP to open tickets from mails, the
 * connection test, a poll on request and the log of the mails read and
 * sent. Every route needs server.config and answers in the { success,
 * data } envelope. The password comes back as the mask while one is
 * stored; sending the mask back keeps it. A refused field answers 400 with
 * the code "invalid_<field>".
 */

import * as v from 'valibot';
import { api, ApiError, BoolLike, NumLike, Text, wrapped } from './client.ts';

const BASE = '/api/integrations/mail-intake/mailboxes';

/** What the server answers for a stored password */
export const PASSWORD_MASK = '********';

export const MAIL_SECURITIES = ['tls', 'starttls'] as const;
export type MailSecurity = (typeof MAIL_SECURITIES)[number];

/** The IMAP port of each security: 993 for TLS, 143 for STARTTLS */
export const IMAP_PORTS: Readonly<Record<MailSecurity, number>> = { tls: 993, starttls: 143 };

export interface Mailbox {
	id: string;
	name: string;
	/** The support address people write to; the Reply-To of the mails sent */
	address: string;
	host: string;
	port: number;
	security: MailSecurity;
	tls_verify: boolean;
	username: string;
	/** PASSWORD_MASK while one is stored, '' for none */
	password: string;
	folder: string;
	enabled: boolean;
	/** The sender gets a mail with the ticket's number */
	confirm: boolean;
	priority: string;
	category: string;
	/** '' before the first poll */
	last_poll_at: string;
	last_ok_at: string;
	/** What the mail server said when the last poll failed; '' when it worked */
	last_error: string;
	created_by: string;
	created_at: string;
	updated_at: string;
}

const s = (x: string | undefined): string => x ?? '';

export const MailboxSchema = v.pipe(
	v.looseObject({
		id: Text,
		name: Text,
		address: Text,
		host: Text,
		port: v.optional(v.nullable(NumLike)),
		security: Text,
		tls_verify: BoolLike,
		username: Text,
		password: Text,
		folder: Text,
		enabled: BoolLike,
		confirm: BoolLike,
		priority: Text,
		category: Text,
		last_poll_at: Text,
		last_ok_at: Text,
		last_error: Text,
		created_by: Text,
		created_at: Text,
		updated_at: Text
	}),
	v.transform((m): Mailbox => {
		const security: MailSecurity = m.security === 'starttls' ? 'starttls' : 'tls';
		return {
			id: s(m.id),
			name: s(m.name),
			address: s(m.address),
			host: s(m.host),
			port: m.port || IMAP_PORTS[security],
			security,
			tls_verify: m.tls_verify ?? true,
			username: s(m.username),
			password: s(m.password),
			folder: s(m.folder) || 'INBOX',
			enabled: m.enabled ?? false,
			confirm: m.confirm ?? false,
			priority: s(m.priority) || 'medium',
			category: s(m.category) || 'general',
			last_poll_at: s(m.last_poll_at),
			last_ok_at: s(m.last_ok_at),
			last_error: s(m.last_error),
			created_by: s(m.created_by),
			created_at: s(m.created_at),
			updated_at: s(m.updated_at)
		};
	})
);

/** What a mailbox is made or changed from; a field left out stays as it is */
export interface MailboxInput {
	name?: string;
	address?: string;
	host?: string;
	port?: number;
	security?: MailSecurity;
	tls_verify?: boolean;
	username?: string;
	/** PASSWORD_MASK keeps the stored password */
	password?: string;
	folder?: string;
	enabled?: boolean;
	confirm?: boolean;
	priority?: string;
	category?: string;
}

export function listMailboxes(signal?: AbortSignal): Promise<Mailbox[]> {
	return api(wrapped(v.looseObject({ mailboxes: v.optional(v.array(MailboxSchema), []) })), BASE, {
		signal
	}).then((o) => o.mailboxes);
}

export function createMailbox(input: MailboxInput): Promise<Mailbox> {
	return api(wrapped(MailboxSchema), BASE, { method: 'POST', body: input });
}

export function updateMailbox(id: string, changes: MailboxInput): Promise<Mailbox> {
	return api(wrapped(MailboxSchema), `${BASE}/${encodeURIComponent(id)}`, { method: 'PATCH', body: changes });
}

export async function deleteMailbox(id: string): Promise<void> {
	await api(wrapped(v.unknown()), `${BASE}/${encodeURIComponent(id)}`, { method: 'DELETE' });
}

export interface MailboxCheck {
	ok: boolean;
	/** What failed, in the mail server's words */
	error: string;
	/** Mails in the folder */
	messages: number;
}

const CheckSchema = v.pipe(
	v.looseObject({ ok: BoolLike, error: Text, messages: v.optional(v.nullable(NumLike)) }),
	v.transform((c): MailboxCheck => ({ ok: c.ok ?? false, error: s(c.error), messages: c.messages ?? 0 }))
);

/** Connects, signs in and opens the folder */
export function testMailbox(id: string): Promise<MailboxCheck> {
	return api(wrapped(CheckSchema), `${BASE}/${encodeURIComponent(id)}/test`, { method: 'POST' });
}

export interface PollResult {
	/** The first poll only noted where the folder ends: old mail opens no tickets */
	started: boolean;
	tickets: number;
	comments: number;
	ignored: number;
	failed: number;
}

export interface MailboxRun {
	ok: boolean;
	error: string;
	result: PollResult;
	/** Another poll of this mailbox was running (409 "busy") */
	busy: boolean;
}

const Count = v.pipe(
	v.optional(v.nullable(NumLike)),
	v.transform((n) => n ?? 0)
);

const RunSchema = v.pipe(
	v.looseObject({
		ok: BoolLike,
		error: Text,
		result: v.optional(
			v.nullable(
				v.looseObject({ started: BoolLike, tickets: Count, comments: Count, ignored: Count, failed: Count })
			)
		)
	}),
	v.transform((r): MailboxRun => ({
		ok: r.ok ?? false,
		error: s(r.error),
		busy: false,
		result: {
			started: r.result?.started ?? false,
			tickets: r.result?.tickets ?? 0,
			comments: r.result?.comments ?? 0,
			ignored: r.result?.ignored ?? 0,
			failed: r.result?.failed ?? 0
		}
	}))
);

/** Reads the new mails now. A poll already running answers busy instead of an error. */
export async function runMailbox(id: string): Promise<MailboxRun> {
	try {
		return await api(wrapped(RunSchema), `${BASE}/${encodeURIComponent(id)}/run`, { method: 'POST' });
	} catch (err) {
		if (err instanceof ApiError && err.status === 409 && err.code === 'busy')
			return {
				ok: false,
				error: '',
				busy: true,
				result: { started: false, tickets: 0, comments: 0, ignored: 0, failed: 0 }
			};
		throw err;
	}
}

export type MailDirection = 'in' | 'out';

/** One mail of the log: read (in) or sent (out) */
export interface MailLogEntry {
	id: string;
	direction: MailDirection;
	message_id: string;
	/** 0 when the mail reached no ticket */
	ticket_id: number;
	comment_id: number;
	/** The sender of a mail read, the recipient of a mail sent */
	address: string;
	subject: string;
	outcome: string;
	/** Why a mail was left alone, what kind of mail was sent, "<kind>: <error>" for one that failed */
	reason: string;
	at: string;
}

const LogEntrySchema = v.pipe(
	v.looseObject({
		id: Text,
		direction: Text,
		message_id: Text,
		ticket_id: v.optional(v.nullable(NumLike)),
		comment_id: v.optional(v.nullable(NumLike)),
		address: Text,
		subject: Text,
		outcome: Text,
		reason: Text,
		at: Text
	}),
	v.transform((m): MailLogEntry => ({
		id: s(m.id),
		direction: m.direction === 'out' ? 'out' : 'in',
		message_id: s(m.message_id),
		ticket_id: m.ticket_id ?? 0,
		comment_id: m.comment_id ?? 0,
		address: s(m.address),
		subject: s(m.subject),
		outcome: s(m.outcome),
		reason: s(m.reason),
		at: s(m.at)
	}))
);

/** The newest mails a mailbox read and sent, newest first */
export function mailboxLog(id: string, limit = 100, signal?: AbortSignal): Promise<MailLogEntry[]> {
	return api(
		wrapped(v.looseObject({ messages: v.optional(v.array(LogEntrySchema), []) })),
		`${BASE}/${encodeURIComponent(id)}/log?limit=${limit}`,
		{ signal }
	).then((o) => o.messages);
}

/** The field a refusal of the server is about ("invalid_host" -> "host"), '' when it names none */
export function refusedField(err: unknown): string {
	const code = err instanceof ApiError ? (err.code ?? '') : '';
	return code.startsWith('invalid_') ? code.slice('invalid_'.length) : '';
}
