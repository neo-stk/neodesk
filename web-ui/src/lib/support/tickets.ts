/**
 * Ticket rules without a DOM: filters, overdue, the side column's counts,
 * tones and the status actions a ticket offers. The page and its tests use
 * these.
 */

import type { Ticket, TicketAttachment, TicketComment } from '#lib/api/tickets.ts';
import { parseDate } from '#lib/i18n/format.ts';

export type StatusFilter = '' | 'open' | 'in_progress' | 'resolved' | 'closed';
export type PriorityFilter = '' | 'critical' | 'high' | 'medium' | 'low';
/** '' every ticket, 'device' the ones people opened at their computer, 'mail' the ones a mail opened */
export type SourceFilter = '' | 'device' | 'mail';

export interface TicketFilters {
	status: StatusFilter;
	priority: PriorityFilter;
	search: string;
	source?: SourceFilter;
}

export function isFiltered(f: TicketFilters): boolean {
	return Boolean(f.status || f.priority || f.source || f.search.trim());
}

/** The person at the computer opened it, in the app on the computer */
export function fromComputer(t: Pick<Ticket, 'source'>): boolean {
	return t.source === 'device';
}

/**
 * The NeoDesk alert that opened it (an alert rule that opens tickets; the
 * server writes created_by "alert #<id>"), null for any other ticket
 */
export function openedByAlert(t: { created_by?: string | null }): string | null {
	return /^alert #(\d+)$/.exec(t.created_by ?? '')?.[1] ?? null;
}

/** A mail to a support mailbox opened it (Settings, Email, Tickets by email) */
export function fromMail(t: Pick<Ticket, 'source'>): boolean {
	return t.source === 'mail';
}

/**
 * The line under the title of a ticket a mail opened: "Opened by mail
 * from Erika Muster (erika@example.com)", or with the address alone when
 * the mail named no sender (the reporter is then the address). Other
 * tickets get none.
 */
export function mailMark(
	t: Pick<Ticket, 'source' | 'reporter' | 'requester_email'>,
	text: { named: string; unnamed: string }
): string | null {
	if (!fromMail(t)) return null;
	const address = t.requester_email.trim();
	const name = t.reporter.trim();
	if (name && name.toLowerCase() !== address.toLowerCase())
		return text.named.replaceAll('{name}', name).replaceAll('{address}', address);
	return text.unnamed.replaceAll('{address}', address || name);
}

/**
 * The names that wrote in by mail on a ticket: its sender and the authors
 * of its comments from mails. A file of the ticket uploaded by one of them
 * came with a mail (the server keeps the sender's name as uploaded_by).
 */
export function mailNames(
	t: Pick<Ticket, 'source' | 'reporter'> & { comments: readonly Pick<TicketComment, 'from' | 'author'>[] }
): Set<string> {
	const out = new Set<string>();
	if (fromMail(t) && t.reporter.trim()) out.add(t.reporter.trim());
	for (const c of t.comments) if (c.from === 'mail' && c.author.trim()) out.add(c.author.trim());
	return out;
}

/** A file that came with a mail */
export function fileByMail(a: Pick<TicketAttachment, 'uploaded_by'>, names: ReadonlySet<string>): boolean {
	return names.has(a.uploaded_by.trim());
}

/** What the app on a computer wrote: its author is agent:<device id> */
export function byComputer(author: string): boolean {
	return author.startsWith('agent:');
}

/**
 * A comment the signed-in account wrote in the console: only its author
 * may edit or delete it (admins included), and never one the person at the
 * computer wrote.
 */
export function ownComment(c: Pick<TicketComment, 'from' | 'author'>, me: string): boolean {
	return !!me && c.from !== 'device' && c.from !== 'sync' && !byComputer(c.author) && c.author === me;
}

/**
 * The line under the title of a ticket a computer opened, around the link
 * to the computer: the translated text with {name} filled in, cut at
 * {device}. Staff's tickets get none.
 */
export function computerMark(
	t: Pick<Ticket, 'source' | 'device_id' | 'reporter'>,
	text: { named: string; unnamed: string }
): { before: string; device: string; after: string } | null {
	if (!fromComputer(t)) return null;
	const name = t.reporter.trim();
	const template = name ? text.named.replaceAll('{name}', name) : text.unnamed;
	const at = template.indexOf('{device}');
	if (at < 0 || !t.device_id)
		return { before: template.replace('{device}', '').trim(), device: '', after: '' };
	return {
		before: template.slice(0, at),
		device: t.device_id,
		after: template.slice(at + '{device}'.length)
	};
}

/**
 * The tickets a filter shows. Search looks in the title and the
 * description, ignoring case (as the server's LIKE did); "#47" or "47"
 * also finds ticket 47.
 */
export function filterTickets(list: readonly Ticket[], f: TicketFilters): Ticket[] {
	const q = f.search.trim().toLowerCase();
	const idQuery = /^#?\d+$/.test(q) ? Number(q.replace('#', '')) : null;
	return list.filter((t) => {
		if (f.source && t.source !== f.source) return false;
		if (f.status && t.status !== f.status) return false;
		if (f.priority && t.priority !== f.priority) return false;
		if (!q) return true;
		if (idQuery !== null && t.id === idQuery) return true;
		return t.title.toLowerCase().includes(q) || t.description.toLowerCase().includes(q);
	});
}

export function isOverdue(t: Ticket, now = Date.now()): boolean {
	if (t.status === 'resolved' || t.status === 'closed') return false;
	const due = parseDate(t.sla_due_at);
	return !!due && due.getTime() < now;
}

/** Past their due time and not done, most overdue first */
export function overdueTickets(list: readonly Ticket[], now = Date.now()): Ticket[] {
	const due = (t: Ticket) => parseDate(t.sla_due_at)?.getTime() ?? 0;
	return list.filter((t) => isOverdue(t, now)).sort((a, b) => due(a) - due(b));
}

export function countByStatus(
	list: readonly Ticket[]
): Record<'open' | 'in_progress' | 'resolved' | 'closed', number> {
	const c = { open: 0, in_progress: 0, resolved: 0, closed: 0 };
	for (const t of list) if (t.status in c) c[t.status as keyof typeof c]++;
	return c;
}

/** Open and in-progress tickets per priority */
export function openByPriority(
	list: readonly Ticket[]
): Record<'critical' | 'high' | 'medium' | 'low', number> {
	const c = { critical: 0, high: 0, medium: 0, low: 0 };
	for (const t of list) {
		if (t.status !== 'open' && t.status !== 'in_progress') continue;
		if (t.priority in c) c[t.priority as keyof typeof c]++;
	}
	return c;
}

/** Open and in progress wait for someone; resolved is good; closed is over */
export function statusTone(status: string): 'waiting' | 'good' | 'neutral' {
	if (status === 'open' || status === 'in_progress') return 'waiting';
	return status === 'resolved' ? 'good' : 'neutral';
}

/** Priority as a severity */
export function priorityTone(priority: string): 'danger' | 'warning' | 'neutral' {
	if (priority === 'critical' || priority === 'high') return 'danger';
	return priority === 'medium' ? 'warning' : 'neutral';
}

/** Keys are made from server values: keep only letters and underscores */
export function safeKey(value: string): string {
	return value.replace(/[^a-z_]/g, '');
}

export type StatusAction =
	| { kind: 'reopen' }
	| { kind: 'status'; status: 'in_progress' | 'resolved' | 'closed' }
	| { kind: 'assign' }
	| { kind: 'unassign' };

/**
 * The status and assignee buttons a ticket offers, in the old order; a
 * resolved or closed ticket offers to open it again first
 */
export function statusActions(t: Pick<Ticket, 'status' | 'assigned_to'>, me: string): StatusAction[] {
	const out: StatusAction[] = [];
	if (t.status === 'resolved' || t.status === 'closed') out.push({ kind: 'reopen' });
	if (t.status === 'open') out.push({ kind: 'status', status: 'in_progress' });
	if (t.status === 'open' || t.status === 'in_progress') out.push({ kind: 'status', status: 'resolved' });
	if (t.status !== 'closed') out.push({ kind: 'status', status: 'closed' });
	if (me && t.assigned_to !== me) out.push({ kind: 'assign' });
	if (t.assigned_to) out.push({ kind: 'unassign' });
	return out;
}

/** Recent tickets show "5h ago"; older than a week the date without the time */
export function createdIsOld(created: string, now = Date.now()): boolean {
	const d = parseDate(created);
	return !!d && now - d.getTime() > 7 * 86_400_000;
}
