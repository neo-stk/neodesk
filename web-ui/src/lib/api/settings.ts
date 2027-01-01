/**
 * Settings › General, Appearance and Sign-in (routes/settings.routes.js,
 * auth.routes.js, meshcentral.routes.js, dashboard.routes.js). Request and
 * response shapes are the server's; the schemas only check what the pages
 * read.
 */

import * as v from 'valibot';
import { api, request, wrapped, Ok, Text, BoolLike, NumLike } from './client.ts';
import { RestartItem } from './restart.ts';

const enc = encodeURIComponent;

/** `{ data: X }` or X itself (Go answers proxied as they come) */
function maybeWrapped<S extends v.GenericSchema>(inner: S): v.GenericSchema<unknown, v.InferOutput<S>> {
	return v.pipe(
		v.unknown(),
		v.transform((raw) => {
			const o = raw && typeof raw === 'object' ? (raw as Record<string, unknown>) : {};
			return o.data && typeof o.data === 'object' ? o.data : raw;
		}),
		inner
	) as v.GenericSchema<unknown, v.InferOutput<S>>;
}

const OptNum = v.optional(v.nullable(NumLike));

/* ── Where each setting's value comes from ── */

/**
 * Where the value in force of a server setting comes from: saved in the
 * console (stored), the environment (env_var names the variable; locked
 * when the environment wins and the console can't change it), or the
 * built-in default. `default` is the default the server applies, left out
 * where there is none.
 */
export const SettingSource = v.object({
	value_source: v.picklist(['stored', 'environment', 'default']),
	env_var: v.optional(v.string()),
	locked: v.boolean(),
	default: v.optional(v.unknown())
});
export type SettingSource = v.InferOutput<typeof SettingSource>;

/**
 * The entries by setting key, "<area>.<field>" with the field's name in
 * its own route's answer: enrollment.mode, device_scope.mode,
 * client_sessions.*, availability_history.*, two_factor.required,
 * console_sessions.single_session, public_endpoints.*, connection_mode.*,
 * smtp.*, clock.*. An entry this console can't read (a source a newer
 * server added) is left out, so the page shows no source for it.
 */
export const SettingSources = v.pipe(
	v.record(v.string(), v.unknown()),
	v.transform((raw) => {
		const out: Record<string, SettingSource> = {};
		for (const [key, entry] of Object.entries(raw)) {
			const parsed = v.safeParse(SettingSource, entry);
			if (parsed.success) out[key] = parsed.output;
		}
		return out;
	})
);
export type SettingSources = v.InferOutput<typeof SettingSources>;

/** Where each server setting's value comes from (server.config) */
export function getSettingSources(signal?: AbortSignal): Promise<SettingSources> {
	return api(wrapped(SettingSources), '/api/panel/settings/sources', { signal });
}

/* ── Prometheus metrics (read-only) ── */

/**
 * One metrics setting as the server read it at its start: its variable,
 * the value in force and the built-in default. Switches are booleans, the
 * buckets numbers, the allowlist a list, the listener an address ('' for
 * the API port), the token only whether it is set.
 */
export const MetricsSetting = v.object({
	key: v.string(),
	env_var: v.string(),
	value: v.unknown(),
	default: v.optional(v.unknown()),
	value_source: v.picklist(['environment', 'default'])
});
export type MetricsSetting = v.InferOutput<typeof MetricsSetting>;

/** Where /metrics answers: the server's API port or its own listener, the console's port */
export const MetricsEndpoint = v.object({
	target: v.picklist(['server', 'console']),
	port: v.optional(v.number()),
	address: v.optional(v.string()),
	https: v.optional(v.boolean())
});
export type MetricsEndpoint = v.InferOutput<typeof MetricsEndpoint>;

/** `available` is false when the server named no settings (a console on its own) */
export const MetricsSettings = v.object({
	available: v.boolean(),
	enabled: v.boolean(),
	settings: v.array(MetricsSetting),
	endpoints: v.array(MetricsEndpoint)
});
export type MetricsSettings = v.InferOutput<typeof MetricsSettings>;

/** The server's Prometheus metrics settings, read-only (server.config) */
export function getMetricsSettings(signal?: AbortSignal): Promise<MetricsSettings> {
	return api(wrapped(MetricsSettings), '/api/settings/metrics', { signal });
}

/* ── General ── */

export const ServerInfo = v.looseObject({
	app: v.optional(v.looseObject({ version: Text })),
	server: v.optional(v.looseObject({ uptime_seconds: OptNum })),
	go_server: v.optional(v.nullable(v.looseObject({ version: Text }))),
	paths: v.optional(v.looseObject({ database: Text }))
});
export type ServerInfo = v.InferOutput<typeof ServerInfo>;

/** Versions for every signed-in person; database file and uptime with server.config */
export function getServerInfo(signal?: AbortSignal): Promise<ServerInfo> {
	return api(wrapped(ServerInfo), '/api/settings/info', { signal });
}

export const ClientConfig = v.looseObject({
	server_id: Text,
	relay_server: Text,
	api_url: Text,
	endpoint_sources: v.optional(v.nullable(v.looseObject({ host: Text, relay: Text, api: Text })), null),
	phone_unreachable_host: BoolLike
});
export type ClientConfig = v.InferOutput<typeof ClientConfig>;

/** The addresses clients get now (the dashboard's client setup) */
export function getClientConfig(signal?: AbortSignal): Promise<ClientConfig> {
	return api(wrapped(ClientConfig), '/api/dashboard/client-config', { signal });
}

export const PublicEndpoints = v.looseObject({
	public_server_id: Text,
	public_relay_server: Text,
	public_api_url: Text,
	/** The addresses the server's environment sets at every start (PUBLIC_ENDPOINTS_ENV_OVERRIDE) */
	env_locked: v.optional(v.array(v.string()), [])
});
export type PublicEndpoints = v.InferOutput<typeof PublicEndpoints>;

export function getPublicEndpoints(signal?: AbortSignal): Promise<PublicEndpoints> {
	return api(wrapped(PublicEndpoints), '/api/settings/public-endpoints', { signal });
}

export function savePublicEndpoints(body: {
	public_server_id: string;
	public_relay_server: string;
	public_api_url: string;
}): Promise<PublicEndpoints> {
	return api(wrapped(PublicEndpoints), '/api/settings/public-endpoints', { method: 'PUT', body });
}

export interface ConnectionModeSettings {
	mode: 'p2p_first' | 'relay_only';
	p2p_fallback_ms: number;
	same_nat_relay: boolean;
	allow_shared_nat_initiator: boolean;
	logged_in_only_initiator: boolean;
	operator_only_outbound: boolean;
}

export const ConnectionMode = v.looseObject({
	mode: Text,
	p2p_fallback_ms: OptNum,
	same_nat_relay: v.optional(v.nullable(v.boolean())),
	allow_shared_nat_initiator: v.optional(v.nullable(v.boolean())),
	logged_in_only_initiator: v.optional(v.nullable(v.boolean())),
	operator_only_outbound: v.optional(v.nullable(v.boolean())),
	source: Text,
	deployment: Text,
	writable: v.optional(v.nullable(v.boolean())),
	runtime: v.optional(
		v.nullable(
			v.looseObject({ always_use_relay: v.optional(v.nullable(v.boolean())), p2p_fallback_ms: OptNum })
		),
		null
	)
});
export type ConnectionMode = v.InferOutput<typeof ConnectionMode>;

export function getConnectionMode(signal?: AbortSignal): Promise<ConnectionMode> {
	return api(wrapped(ConnectionMode), '/api/settings/connection-mode', { signal });
}

export async function saveConnectionMode(body: ConnectionModeSettings): Promise<RestartItem | null> {
	const out = await api(
		wrapped(v.looseObject({ restart_required: v.optional(v.nullable(RestartItem), null) })),
		'/api/settings/connection-mode',
		{ method: 'PUT', body }
	);
	return out.restart_required ?? null;
}

export interface DeviceScope {
	mode: 'open' | 'restricted';
	/** Who reads a ticket that names no device: everybody, or of limited accounts only whose it is */
	tickets_without_device: 'all' | 'own';
}

export async function getDeviceScope(signal?: AbortSignal): Promise<DeviceScope> {
	const out = await api(
		wrapped(v.looseObject({ mode: Text, tickets_without_device: v.optional(Text) })),
		'/api/settings/device-scope',
		{ signal }
	);
	return {
		mode: out.mode === 'restricted' ? 'restricted' : 'open',
		tickets_without_device: out.tickets_without_device === 'own' ? 'own' : 'all'
	};
}

export function saveDeviceScope(scope: DeviceScope) {
	return api(Ok, '/api/settings/device-scope', { method: 'POST', body: scope });
}

export const AvailabilityHistory = v.looseObject({ enabled: BoolLike, retention_days: OptNum });

export function getAvailabilityHistory(signal?: AbortSignal) {
	return api(wrapped(AvailabilityHistory), '/api/settings/availability-history', { signal });
}

export function saveAvailabilityHistory(enabled: boolean, retentionDays: number) {
	return api(Ok, '/api/settings/availability-history', {
		method: 'POST',
		body: { enabled, retention_days: retentionDays }
	});
}

/* ── MeshCentral ── */

export const MeshStatus = v.looseObject({
	enabled: BoolLike,
	agents_online: OptNum,
	server_id: Text,
	cert_present: BoolLike,
	cert_modified: v.optional(v.nullable(v.union([v.string(), v.number()])))
});
export type MeshStatus = v.InferOutput<typeof MeshStatus>;

/** Off (or not answering): enabled false */
export async function getMeshStatus(signal?: AbortSignal): Promise<MeshStatus> {
	try {
		return await api(maybeWrapped(MeshStatus), '/api/mesh/status', { signal });
	} catch (err) {
		if (err instanceof DOMException && err.name === 'AbortError') throw err;
		return v.parse(MeshStatus, { enabled: false });
	}
}

const MeshGroupRow = v.looseObject({
	id: Text,
	name: Text,
	mesh_id: Text,
	ask_desktop: v.optional(v.boolean(), false),
	ask_terminal: v.optional(v.boolean(), false),
	ask_files: v.optional(v.boolean(), false)
});
export interface MeshGroup {
	id: string;
	name: string;
	/** Made by the server; empty until the group is saved */
	mesh_id: string;
	/** The person at the computer is asked before a session of this kind */
	ask_desktop: boolean;
	ask_terminal: boolean;
	ask_files: boolean;
}

export async function getMeshGroups(signal?: AbortSignal): Promise<MeshGroup[]> {
	const out = await api(
		maybeWrapped(v.looseObject({ groups: v.optional(v.nullable(v.array(MeshGroupRow)), []) })),
		'/api/mesh/groups',
		{ signal }
	);
	return (out.groups ?? []).map((g) => ({
		id: g.id ?? '',
		name: g.name ?? '',
		mesh_id: g.mesh_id ?? '',
		ask_desktop: g.ask_desktop,
		ask_terminal: g.ask_terminal,
		ask_files: g.ask_files
	}));
}

/** The whole list replaces the stored one; a group keeps its MeshID when it is in the list */
export function saveMeshGroups(groups: MeshGroup[]) {
	return request('/api/mesh/groups', { method: 'POST', body: { groups } });
}

export const Recording = v.looseObject({
	id: Text,
	peer_id: Text,
	transport: Text,
	session_type: Text,
	modified: v.optional(v.nullable(v.union([v.string(), v.number()]))),
	size_bytes: OptNum
});
export type Recording = v.InferOutput<typeof Recording>;

export async function getRecordings(signal?: AbortSignal): Promise<Recording[]> {
	const out = await api(
		maybeWrapped(v.looseObject({ recordings: v.optional(v.nullable(v.array(Recording)), []) })),
		'/api/session/recordings',
		{ signal }
	);
	return out.recordings ?? [];
}

/** The .msh file for a group (MeshAgent install); name goes into the file */
export function meshDownloadHref(name: string, meshId?: string): string {
	let href = `/api/mesh/download.msh?name=${enc(name.trim() || 'NeoDesk Mesh')}`;
	if (meshId?.trim()) href += `&mesh_id=${enc(meshId.trim())}`;
	return href;
}

export function recordingHref(id: string): string {
	return `/api/mesh/recordings/${enc(id)}`;
}

/* ── Sign-in: your account ── */

export function changePassword(current: string, next: string, confirm: string) {
	return api(Ok, '/api/auth/password', {
		method: 'POST',
		body: { current_password: current, new_password: next, confirm_password: confirm }
	});
}

export interface TotpStatus {
	enabled: boolean;
	/** What turns it off: the password, or a current code where the account has no password here */
	disableWith: 'password' | 'code';
}

export async function getTotpStatus(signal?: AbortSignal): Promise<TotpStatus> {
	const out = await api(
		v.looseObject({ enabled: BoolLike, disable_with: v.optional(v.nullable(v.string())) }),
		'/api/auth/totp/status',
		{ signal }
	);
	return { enabled: out.enabled === true, disableWith: out.disable_with === 'code' ? 'code' : 'password' };
}

export const TotpSetup = v.looseObject({ qr_code: Text, secret: Text });

export function setupTotp() {
	return api(TotpSetup, '/api/auth/totp/setup', { method: 'POST' });
}

export async function enableTotp(code: string): Promise<string[]> {
	const out = await api(
		v.looseObject({ recovery_codes: v.optional(v.nullable(v.array(v.string())), []) }),
		'/api/auth/totp/enable',
		{ method: 'POST', body: { code } }
	);
	return out.recovery_codes ?? [];
}

/** A current code makes eight new recovery codes; the old ones stop working */
export async function renewRecoveryCodes(code: string): Promise<string[]> {
	const out = await api(
		v.looseObject({ recovery_codes: v.optional(v.nullable(v.array(v.string())), []) }),
		'/api/auth/totp/recovery-codes',
		{ method: 'POST', body: { code } }
	);
	return out.recovery_codes ?? [];
}

/** A local account sends its password, a directory or single sign-on account a current code */
export function disableTotp(proof: { password: string } | { code: string }) {
	return api(Ok, '/api/auth/totp/disable', { method: 'POST', body: proof });
}

/** Settings › Sign-in: whether every local account must have two-factor sign-in */
export async function getTwoFactorPolicy(signal?: AbortSignal): Promise<boolean> {
	const out = await api(wrapped(v.looseObject({ required: BoolLike })), '/api/settings/two-factor', {
		signal
	});
	return out.required === true;
}

export function saveTwoFactorPolicy(required: boolean) {
	return api(Ok, '/api/settings/two-factor', { method: 'PUT', body: { required } });
}

/** Settings › Sign-in › Passkeys: sign-in without a password, and the roles that must use a passkey */
export const PasskeyPolicy = v.looseObject({
	signin: v.optional(v.boolean(), true),
	required_roles: v.optional(v.array(v.string()), [])
});
export type PasskeyPolicy = v.InferOutput<typeof PasskeyPolicy>;

export async function getPasskeyPolicy(signal?: AbortSignal): Promise<PasskeyPolicy> {
	return api(wrapped(PasskeyPolicy), '/api/settings/passkeys', { signal });
}

export function savePasskeyPolicy(body: { signin: boolean; required_roles: string[] }) {
	return api(Ok, '/api/settings/passkeys', { method: 'PUT', body });
}

/**
 * Settings › Sign-in › Allowed networks: the addresses and ranges that may
 * sign in to the console. CONSOLE_ALLOW_FROM in the server's environment
 * (source "env") decides over the saved list, which the page then shows
 * read only.
 */
export const ConsoleAllowFrom = v.looseObject({
	/** The list in force; empty: every network */
	allow_from: v.optional(v.array(v.string()), []),
	source: v.optional(v.string(), 'none'),
	env_value: v.optional(v.nullable(v.string()), null),
	/** Why CONSOLE_ALLOW_FROM can't be read; only this machine may sign in then */
	env_error: v.optional(v.string(), ''),
	/** The list saved here */
	saved: v.optional(v.array(v.string()), []),
	/** The address the server sees this browser at */
	your_address: v.optional(v.string(), '')
});
export type ConsoleAllowFrom = v.InferOutput<typeof ConsoleAllowFrom>;

export function getConsoleAllowFrom(signal?: AbortSignal): Promise<ConsoleAllowFrom> {
	return api(wrapped(ConsoleAllowFrom), '/api/settings/console-allow-from', { signal });
}

/** Saves the list, entries one per line; refused when it leaves out your own address */
export function saveConsoleAllowFrom(allowFrom: string) {
	return api(Ok, '/api/settings/console-allow-from', { method: 'PUT', body: { allow_from: allowFrom } });
}

/** Settings › Sign-in › Security notices: which mails people get about their own account */
export const SecurityNotices = v.looseObject({
	new_signin: v.optional(v.boolean(), true),
	password_changed: v.optional(v.boolean(), true),
	two_factor_changed: v.optional(v.boolean(), true),
	email_changed: v.optional(v.boolean(), true)
});
export type SecurityNotices = v.InferOutput<typeof SecurityNotices>;

export function getSecurityNotices(signal?: AbortSignal): Promise<SecurityNotices> {
	return api(wrapped(SecurityNotices), '/api/settings/security-notices', { signal });
}

export function saveSecurityNotices(body: Partial<SecurityNotices>) {
	return api(Ok, '/api/settings/security-notices', { method: 'PUT', body });
}

/** The rule for inactive accounts: days without a sign-in before an account is disabled, 0 for off */
export const InactiveAccounts = v.looseObject({
	days: v.optional(v.number(), 0),
	notice_days: v.optional(v.number(), 7),
	min_days: v.optional(v.number(), 14),
	max_days: v.optional(v.number(), 3650)
});
export type InactiveAccounts = v.InferOutput<typeof InactiveAccounts>;

export function getInactiveAccounts(signal?: AbortSignal): Promise<InactiveAccounts> {
	return api(wrapped(InactiveAccounts), '/api/settings/inactive-accounts', { signal });
}

/** Needs server.config; 0 turns the rule off */
export function saveInactiveAccounts(days: number) {
	return api(Ok, '/api/settings/inactive-accounts', { method: 'PUT', body: { days } });
}

/* ── Sign-in: for everyone ── */

export const Enrollment = v.looseObject({
	mode: Text,
	rich_approve: v.optional(v.nullable(v.boolean())),
	tag_picker: v.optional(v.nullable(v.boolean())),
	pending_count: OptNum
});
export type Enrollment = v.InferOutput<typeof Enrollment>;

export function getEnrollment(signal?: AbortSignal): Promise<Enrollment> {
	return api(wrapped(Enrollment), '/api/settings/enrollment', { signal });
}

/** The approval options; the enrollment mode is set on Device tokens (lib/api/enrollment.ts) */
export function saveEnrollment(body: { rich_approve: boolean; tag_picker: boolean }) {
	return api(wrapped(Enrollment), '/api/settings/enrollment', { method: 'PUT', body });
}

/**
 * The server key check: whether devices need the server's key to connect.
 * While it is off, how many devices connected without the key since
 * counting_since (an API time; '' while nothing is counted).
 */
export const ServerKeyCheck = v.looseObject({
	enforced: v.optional(v.boolean(), false),
	devices_without_key: v.optional(v.number(), 0),
	counting_since: Text
});
export type ServerKeyCheck = v.InferOutput<typeof ServerKeyCheck>;

export function getServerKeyCheck(signal?: AbortSignal): Promise<ServerKeyCheck> {
	return api(wrapped(ServerKeyCheck), '/api/settings/server-key-check', { signal });
}

export function saveServerKeyCheck(enforced: boolean): Promise<ServerKeyCheck> {
	return api(wrapped(ServerKeyCheck), '/api/settings/server-key-check', {
		method: 'PUT',
		body: { enforced }
	});
}

export const KeyExchangeDevice = v.looseObject({
	id: v.string(),
	name: v.optional(v.string(), ''),
	platform: v.optional(v.string(), ''),
	app_version: v.optional(v.string(), ''),
	kx_version: v.optional(v.number(), 0),
	source: v.optional(v.string(), ''),
	seen_at: Text,
	last_online_at: v.optional(v.nullable(v.string()))
});
export type KeyExchangeDevice = v.InferOutput<typeof KeyExchangeDevice>;

/** Settings, Joining, Oldest key exchange: the minimum and the devices on older versions */
export const KeyExchange = v.looseObject({
	min_version: v.optional(v.number(), 0),
	newest_version: v.optional(v.number(), 1),
	/** The oldest apps that run version 2, once it can be chosen */
	version_2_apps: v.optional(v.looseObject({ desktop: v.string(), companion: v.string() })),
	old_devices: v.optional(v.array(KeyExchangeDevice), []),
	unseen_devices_count: v.optional(v.number(), 0)
});
export type KeyExchange = v.InferOutput<typeof KeyExchange>;

export function getKeyExchange(signal?: AbortSignal): Promise<KeyExchange> {
	return api(wrapped(KeyExchange), '/api/settings/key-exchange', { signal });
}

export function saveKeyExchange(minVersion: number): Promise<KeyExchange> {
	return api(wrapped(KeyExchange), '/api/settings/key-exchange', {
		method: 'PUT',
		body: { min_version: minVersion }
	});
}

export const ClientSessions = v.looseObject({
	expiry_days: OptNum,
	sliding: v.optional(v.nullable(v.boolean())),
	max_days: OptNum
});

export function getClientSessions(signal?: AbortSignal) {
	return api(wrapped(ClientSessions), '/api/settings/client-sessions', { signal });
}

export function saveClientSessions(body: { expiry_days: number; sliding: boolean; max_days: number }) {
	return api(Ok, '/api/settings/client-sessions', { method: 'PUT', body });
}

/** LDAP as the Go server stores it (GET answers the object itself) */
export type LdapConfig = Record<string, unknown>;

export function getLdap(signal?: AbortSignal): Promise<LdapConfig> {
	return api(v.record(v.string(), v.unknown()), '/api/settings/ldap', { signal });
}

export function saveLdap(body: LdapConfig) {
	return api(Ok, '/api/settings/ldap', { method: 'PUT', body });
}

export const TestResult = v.looseObject({
	success: v.optional(v.nullable(v.boolean())),
	error: Text,
	authorization_endpoint: Text,
	token_endpoint: Text,
	userinfo_endpoint: Text
});
export type TestResult = v.InferOutput<typeof TestResult>;

/** The answer says success or error; it is not an HTTP error */
export function testLdap(body: LdapConfig): Promise<TestResult> {
	return api(TestResult, '/api/settings/ldap/test', { method: 'POST', body });
}

export type OidcConfig = Record<string, unknown>;

export function getOidc(signal?: AbortSignal): Promise<OidcConfig> {
	return api(v.record(v.string(), v.unknown()), '/api/settings/oidc', { signal });
}

export function saveOidc(body: OidcConfig) {
	return api(Ok, '/api/settings/oidc', { method: 'PUT', body });
}

export function testOidc(issuerUrl: string, allowedPrivateCidrs: string): Promise<TestResult> {
	return api(TestResult, '/api/settings/oidc/test', {
		method: 'POST',
		body: { issuer_url: issuerUrl, allowed_private_cidrs: allowedPrivateCidrs }
	});
}

/* ── Appearance ── */

/** The stored appearance: flat keys, strings, colours, slides (brandingService DEFAULT_BRANDING) */
export type Branding = Record<string, unknown>;

export const Readability = v.optional(
	v.nullable(
		v.looseObject({
			issues: v.optional(
				v.array(
					v.looseObject({
						severity: Text,
						message_key: Text,
						message_params: v.optional(v.nullable(v.record(v.string(), v.union([v.string(), v.number()])))),
						message: Text
					})
				),
				[]
			)
		})
	),
	null
);
export type Readability = v.InferOutput<typeof Readability>;

const BrandingAnswer = v.looseObject({
	data: v.record(v.string(), v.unknown()),
	readability: Readability,
	revision: v.optional(v.nullable(v.union([v.string(), v.number()]))),
	/** The branding mode, and whether this server may hide the "Powered by NeoDesk" badge */
	mode: v.optional(v.picklist(['neodesk', 'custom']), 'neodesk'),
	can_hide_powered_by: v.optional(v.boolean(), false)
});
export type BrandingAnswer = v.InferOutput<typeof BrandingAnswer>;

export function getBranding(signal?: AbortSignal): Promise<BrandingAnswer> {
	return api(BrandingAnswer, '/api/settings/branding', { signal });
}

export function saveBranding(body: Branding): Promise<BrandingAnswer> {
	return api(BrandingAnswer, '/api/settings/branding', { method: 'POST', body });
}

/** Upload a picture of the branding: the logo, or with `target` the dark logo, the icon or the mail logo */
export async function uploadLogo(
	file: File,
	target: 'logo_url' | 'logo_dark_url' | 'icon_url' | 'mail_logo_url' = 'logo_url'
): Promise<string> {
	const form = new FormData();
	form.append('logo', file);
	const out = await api(v.looseObject({ url: v.string() }), '/api/settings/branding/upload-logo', {
		method: 'POST',
		body: form,
		...(target === 'logo_url' ? {} : { query: { for: target } })
	});
	return out.url;
}

export const BackgroundImage = v.looseObject({
	name: Text,
	url: Text,
	/** The stored settings or a saved appearance use it: it can't be deleted */
	in_use: v.optional(v.boolean(), false)
});
export type BackgroundImage = v.InferOutput<typeof BackgroundImage>;

export function listBackgrounds(signal?: AbortSignal): Promise<BackgroundImage[]> {
	return api(wrapped(v.array(BackgroundImage)), '/api/settings/branding/backgrounds', { signal });
}

/** Delete an uploaded background picture that nothing uses */
export function deleteBackground(name: string) {
	return api(Ok, `/api/settings/branding/backgrounds/${enc(name)}`, { method: 'DELETE' });
}

export const UploadedBackground = v.looseObject({
	url: v.string(),
	data: v.optional(v.nullable(v.record(v.string(), v.unknown()))),
	revision: v.optional(v.nullable(v.union([v.string(), v.number()])))
});
export type UploadedBackground = v.InferOutput<typeof UploadedBackground>;

/**
 * Upload a background picture with progress (0-100). With a target
 * (bg_image_url, login_bg_image_url ...) the server saves it as that background
 * right away and answers the saved appearance.
 */
export function uploadBackground(
	file: File,
	target: string,
	csrfToken: string,
	onProgress?: (percent: number) => void
): Promise<UploadedBackground> {
	return new Promise((resolve, reject) => {
		const form = new FormData();
		form.append('background', file);
		if (target) form.append('target', target);
		const xhr = new XMLHttpRequest();
		xhr.open('POST', '/api/settings/branding/upload-background');
		xhr.withCredentials = true;
		if (csrfToken) xhr.setRequestHeader('X-CSRF-Token', csrfToken);
		xhr.setRequestHeader('Accept', 'application/json');
		xhr.upload.onprogress = (e) => {
			if (e.lengthComputable && onProgress)
				onProgress(Math.max(1, Math.min(99, Math.round((e.loaded / e.total) * 100))));
		};
		xhr.onload = () => {
			let body: unknown;
			try {
				body = JSON.parse(xhr.responseText);
			} catch {
				body = null;
			}
			const err = body && typeof body === 'object' ? (body as { error?: unknown }).error : undefined;
			if (xhr.status < 200 || xhr.status >= 300) {
				reject(new Error(typeof err === 'string' && err ? err : `HTTP ${xhr.status}`));
				return;
			}
			const parsed = v.safeParse(UploadedBackground, body);
			if (!parsed.success) {
				reject(new Error(`HTTP ${xhr.status}`));
				return;
			}
			onProgress?.(100);
			resolve(parsed.output);
		};
		xhr.onerror = () => reject(new Error('network'));
		xhr.onabort = () => reject(new Error('network'));
		xhr.send(form);
	});
}

/** Reset the appearance; with remove_pictures also delete the uploaded pictures no saved appearance uses */
export function resetBranding(remove_pictures = false) {
	return api(Ok, '/api/settings/branding/reset', {
		method: 'POST',
		...(remove_pictures ? { body: { remove_pictures: true } } : {})
	});
}

/** The appearance as a theme file (neodesk-theme.json) */
export function exportBranding(): Promise<unknown> {
	return request('/api/settings/branding/export');
}

export function importBranding(preset: unknown) {
	return api(Ok, '/api/settings/branding/import', { method: 'POST', body: preset });
}

export const BrandingProfile = v.looseObject({
	id: v.union([v.number(), v.string()]),
	name: Text,
	is_active: BoolLike
});
export type BrandingProfile = v.InferOutput<typeof BrandingProfile>;

export function listProfiles(signal?: AbortSignal): Promise<BrandingProfile[]> {
	return api(wrapped(v.array(BrandingProfile)), '/api/settings/branding/profiles', { signal });
}

export function createProfile(name: string, branding: Branding) {
	return api(Ok, '/api/settings/branding/profiles', {
		method: 'POST',
		body: { name, description: '', branding }
	});
}

export function updateProfile(id: number | string, branding: Branding) {
	return api(Ok, `/api/settings/branding/profiles/${enc(String(id))}`, { method: 'PUT', body: { branding } });
}

export function applyProfile(id: number | string) {
	return api(
		v.looseObject({
			data: v.optional(v.nullable(v.record(v.string(), v.unknown()))),
			revision: v.optional(v.nullable(v.union([v.string(), v.number()])))
		}),
		`/api/settings/branding/profiles/${enc(String(id))}/apply`,
		{ method: 'POST' }
	);
}

export async function duplicateProfile(id: number | string, name: string): Promise<string | null> {
	const out = await api(
		v.looseObject({
			data: v.optional(v.nullable(v.looseObject({ id: v.optional(v.union([v.number(), v.string()])) })))
		}),
		`/api/settings/branding/profiles/${enc(String(id))}/duplicate`,
		{ method: 'POST', body: name ? { name } : {} }
	);
	return out.data?.id !== undefined ? String(out.data.id) : null;
}

export function deleteProfile(id: number | string) {
	return api(Ok, `/api/settings/branding/profiles/${enc(String(id))}`, { method: 'DELETE' });
}

export const BuiltinTheme = v.looseObject({ id: v.string(), name: Text, description: Text });
export type BuiltinTheme = v.InferOutput<typeof BuiltinTheme>;

export function listThemes(signal?: AbortSignal): Promise<BuiltinTheme[]> {
	return api(wrapped(v.array(BuiltinTheme)), '/api/settings/themes', { signal });
}

export function applyTheme(id: string) {
	return api(Ok, `/api/settings/themes/${enc(id)}/apply`, { method: 'POST' });
}

export const FontInfo = v.looseObject({ family: v.string(), category: Text, downloaded: BoolLike });
export type FontInfo = v.InferOutput<typeof FontInfo>;

export function searchFonts(
	query: string,
	category: string,
	google: boolean,
	signal?: AbortSignal
): Promise<FontInfo[]> {
	return api(wrapped(v.array(FontInfo)), '/api/settings/fonts', {
		signal,
		query: { q: query, category, source: google ? 'google' : undefined }
	});
}

export const LocalFont = v.looseObject({ family: v.string() });

export function listLocalFonts(signal?: AbortSignal): Promise<{ family: string }[]> {
	return api(wrapped(v.array(LocalFont)), '/api/settings/fonts/local', { signal });
}

const FontDownload = v.looseObject({ success: v.optional(v.boolean()) });

/** POST /api/settings/fonts/download: true when the font's files are on the server now */
export async function downloadFont(family: string): Promise<boolean> {
	const out = await api(wrapped(FontDownload), '/api/settings/fonts/download', {
		method: 'POST',
		body: { family }
	});
	return out.success === true;
}

export function deleteFont(family: string) {
	return api(Ok, `/api/settings/fonts/${enc(family)}`, { method: 'DELETE' });
}

export function uploadFont(file: File, family: string) {
	const form = new FormData();
	form.append('font', file);
	form.append('family', family);
	return api(Ok, '/api/settings/fonts/upload', { method: 'POST', body: form });
}
