import { ApiError } from '#lib/api/client.ts';
import type { Connection, ConnectionInput, EventInput, EventTarget, Logins } from '#lib/api/wazuh.ts';
import { parseAddress } from '#lib/people/forwarding.ts';

export const sides = ['api', 'indexer'] as const;
export type Side = (typeof sides)[number];
export type UserMethod = 'manual' | 'setup';
type Errors<T> = Partial<Record<keyof T, string>>;

export const emptyLogins: Logins = { api_user: '', api_password: '', indexer_user: '', indexer_password: '' };

/**
 * The form of a connection; a new one of an account that isn't
 * server-wide is an organization's, of its first organization.
 */
export function connectionForm(connection?: Connection | null, serverWide = true, firstOrg = '') {
	return {
		...emptyLogins,
		name: connection?.name ?? '',
		scope: connection?.scope ?? (serverWide ? 'server' : 'organization'),
		org_id: connection?.org_id ?? (serverWide ? '' : firstOrg),
		whole_manager: connection?.whole_manager ?? false,
		api_url: connection?.api_url ?? '',
		indexer_url: connection?.indexer_url ?? '',
		dashboard_url: connection?.dashboard_url ?? '',
		ca_certs: connection?.ca_certs ?? '',
		request_budget_count: String(connection?.request_budget_count ?? 30),
		api_user: connection?.api_user ?? '',
		indexer_user: connection?.indexer_user ?? ''
	};
}
export type ConnectionForm = ReturnType<typeof connectionForm>;

function integerInRange(raw: string, max: number) {
	return /^\d+$/.test(raw.trim()) && Number(raw) >= 1 && Number(raw) <= max;
}

function validAddress(raw: string, https: boolean) {
	if (!/^https?:\/\//i.test(raw) || /[\s?#\\]/.test(raw)) return false;
	try {
		const url = new URL(raw);
		return (!https || url.protocol === 'https:') && !url.username && !url.password;
	} catch {
		return false;
	}
}

function normalizedAddress(raw: string) {
	return raw.trim().replace(/\/$/, '');
}

export function addressChanged(form: ConnectionForm, connection: Connection | null, side: Side) {
	return !!connection && normalizedAddress(form[`${side}_url`]) !== connection[`${side}_url`];
}

export function ownsObjects(connection: Connection, side: Side): boolean {
	const api = connection.setup_objects.api;
	const indexer = connection.setup_objects.indexer;
	return side === 'api'
		? !!(api?.policies?.length || api?.role || api?.user)
		: !!(indexer?.role || indexer?.mapping || indexer?.user);
}

export function connectionErrors(
	form: ConnectionForm,
	connection: Connection | null,
	method: UserMethod
): Errors<ConnectionForm> {
	const errors: Errors<ConnectionForm> = {};
	if (!form.name.trim()) errors.name = 'wazuh.name_required';
	if (!connection && form.scope === 'organization' && !form.org_id)
		errors.org_id = 'wazuh.organization_required';
	if (!validAddress(form.api_url.trim(), true)) errors.api_url = 'wazuh.https_required';
	if (form.indexer_url.trim() && !validAddress(form.indexer_url.trim(), true))
		errors.indexer_url = 'wazuh.https_required';
	if (form.dashboard_url.trim() && !validAddress(form.dashboard_url.trim(), false))
		errors.dashboard_url = 'wazuh.http_required';
	if (!integerInRange(form.request_budget_count, 300))
		errors.request_budget_count = 'wazuh.connection_budget_error';

	for (const side of sides) {
		const userField = `${side}_user` as const;
		const passwordField = `${side}_password` as const;
		const hasAddress = !!form[`${side}_url`].trim();
		if (!hasAddress) continue;
		const changed = addressChanged(form, connection, side);
		if (changed && connection && ownsObjects(connection, side)) continue;
		if (method === 'setup') {
			if (changed) errors[`${side}_url`] = 'wazuh.change_address_manual';
			continue;
		}
		const user = form[userField].trim();
		const password = form[passwordField];
		if (!/^[a-zA-Z0-9._-]{1,64}$/.test(user)) errors[userField] = 'wazuh.user_required';
		if (!password && (changed || user !== connection?.[userField] || !connection?.[passwordField])) {
			errors[passwordField] = 'wazuh.password_required';
		} else if (password === '********') {
			errors[passwordField] = 'wazuh.password_required';
		}
	}
	return errors;
}

export function connectionBody(
	form: ConnectionForm,
	connection: Connection | null,
	method: UserMethod
): ConnectionInput {
	const body: ConnectionInput = {};
	for (const field of ['name', 'api_url', 'indexer_url', 'ca_certs', 'dashboard_url'] as const) {
		const value = form[field].trim();
		const changed = field.endsWith('_url')
			? normalizedAddress(value) !== connection?.[field]
			: value !== connection?.[field];
		if (changed) body[field] = value;
	}
	const budget = Number(form.request_budget_count);
	if (budget !== connection?.request_budget_count) body.request_budget_count = budget;
	if (!connection) {
		body.scope = form.scope;
		if (form.scope === 'organization') body.org_id = form.org_id;
	}
	if (form.scope === 'organization' && form.whole_manager !== (connection?.whole_manager ?? false))
		body.whole_manager = form.whole_manager;
	// The server asks for the API's address beside an indexer that a
	// one-group connection starts to read
	if (connection && (body.indexer_url || body.whole_manager === false)) body.api_url = form.api_url.trim();
	if (method === 'manual') {
		for (const side of sides) {
			if (!form[`${side}_url`].trim()) continue;
			const user = `${side}_user` as const;
			const password = `${side}_password` as const;
			if (form[user].trim() !== connection?.[user] || addressChanged(form, connection, side))
				body[user] = form[user].trim();
			if (form[password]) body[password] = form[password];
		}
	}
	return body;
}

export function loginBody(logins: Logins, hasIndexer: boolean): Partial<Logins> {
	const body: Partial<Logins> = {};
	for (const side of sides) {
		if (side === 'indexer' && !hasIndexer) continue;
		const user = `${side}_user` as const;
		const password = `${side}_password` as const;
		if (logins[user].trim()) body[user] = logins[user].trim();
		if (logins[password]) body[password] = logins[password];
	}
	return body;
}

export function adminErrors(
	logins: Logins,
	hasIndexer: boolean,
	mode: 'create' | 'repair' | 'delete'
): Errors<Logins> {
	const body = loginBody(logins, hasIndexer);
	const errors: Errors<Logins> = {};
	const empty = Object.keys(body).length === 0;
	for (const side of sides) {
		if (side === 'indexer' && !hasIndexer) continue;
		const user = `${side}_user` as const;
		const password = `${side}_password` as const;
		const required = mode === 'create' || (mode === 'repair' && empty && side === 'api');
		if (!body[user] && (required || body[password])) errors[user] = 'wazuh.admin_user_required';
		if (!body[password] && (required || body[user])) errors[password] = 'wazuh.password_required';
	}
	return errors;
}

export function eventForm(target: EventTarget) {
	return {
		enabled: target.enabled,
		mode: target.mode,
		events: target.events,
		all: target.events.length === 0,
		include_file_names: target.include_file_names,
		custom_fields: target.custom_fields,
		request_budget_count: String(target.request_budget_count),
		syslog_address: target.syslog_address
	};
}
type EventForm = ReturnType<typeof eventForm>;

export const eventBudgetLimit = (connectionBudget: number) => Math.max(0, Math.min(30, connectionBudget - 5));

export function eventErrors(
	form: EventForm,
	target: EventTarget,
	connectionBudget: number
): Errors<EventForm> {
	const errors: Errors<EventForm> = {};
	if (!form.all && !form.events.length) errors.events = 'wazuh.select_events';
	if (
		form.mode === 'api' &&
		Number(form.request_budget_count) !== target.request_budget_count &&
		!integerInRange(form.request_budget_count, eventBudgetLimit(connectionBudget))
	) {
		errors.request_budget_count = 'wazuh.event_budget_error';
	}
	if (form.mode === 'syslog') {
		const raw = form.syslog_address.trim();
		const address = parseAddress(raw);
		if (!address || !/^(tcp|udp):\/\//.test(raw)) errors.syslog_address = 'wazuh.syslog_address_error';
	}
	return errors;
}

export function eventBody(form: EventForm, target: EventTarget): EventInput {
	const body: EventInput = {};
	for (const key of ['enabled', 'mode', 'include_file_names', 'custom_fields'] as const) {
		if (form[key] !== target[key]) Object.assign(body, { [key]: form[key] });
	}
	const events = form.all ? [] : form.events;
	if (events.length !== target.events.length || events.some((event) => !target.events.includes(event)))
		body.events = events;
	if (form.mode === 'api' && Number(form.request_budget_count) !== target.request_budget_count) {
		body.request_budget_count = Number(form.request_budget_count);
	}
	const address = form.syslog_address.trim();
	if (form.mode === 'syslog' && address !== target.syslog_address) body.syslog_address = address;
	return body;
}

export function fieldForError<T extends object>(error: unknown, fields: T) {
	const code = error instanceof ApiError ? error.code : null;
	const field = code?.startsWith('invalid_') ? code.slice(8) : undefined;
	return field && Object.hasOwn(fields, field) ? field : undefined;
}

/**
 * The agent's block for the event file. only-future-events is no, so an
 * agent that was down reads what NeoDesk wrote meanwhile (Wazuh's default
 * starts at the end of the file).
 */
export const fileConfig = (path: string) =>
	`<localfile>\n  <log_format>json</log_format>\n  <location>${path.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;')}</location>\n  <only-future-events>no</only-future-events>\n</localfile>`;
