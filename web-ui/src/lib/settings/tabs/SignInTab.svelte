<!--
  Settings › Sign-in (server.config): how long RustDesk apps stay signed
  in, whether every console account needs two-factor sign-in, passkeys
  (sign-in without a password, the roles that must use one), one
  session per account, the mail about Sign in as, disabling accounts that
  don't sign in, and the security notices people get by mail about their
  own account, as one draft with one save bar (PATTERN.md rule 1).
  Save sends the parts that changed to their own endpoints, one after the
  other (lib/settings/general.ts saveInParts); the toast offers Undo,
  since these are sign-in rules for everyone. Each row says where its
  value comes from (lib/settings/sources.ts); SESSION_MAX_PER_USER in the
  server's environment locks "One session per account".

  Allowed networks: the addresses and ranges that may sign in to the
  console, one per line. CONSOLE_ALLOW_FROM in the server's environment
  decides over it and makes the field read only; the server refuses a
  list that leaves out the address the saving browser comes from, and
  the row shows that address.

  Your own password and two-factor sign-in are on Your account
  (lib/account/PasswordAndTwoFactor.svelte); directory (LDAP), single
  sign-on and joining are tabs of their own (LdapTab, SsoTab, JoiningTab).

  Element ids are the old page's (the rows and groups carry them), for
  links and the settings search.
-->
<script lang="ts">
	import { getImpersonationSettings, saveImpersonationSettings } from '#lib/api/impersonation.ts';
	import { getConsoleSessions, saveConsoleSessions } from '#lib/api/sessions.ts';
	import {
		getClientSessions,
		getConsoleAllowFrom,
		getInactiveAccounts,
		getSecurityNotices,
		getSettingSources,
		getPasskeyPolicy,
		getTwoFactorPolicy,
		saveClientSessions,
		saveConsoleAllowFrom,
		savePasskeyPolicy,
		saveInactiveAccounts,
		saveSecurityNotices,
		saveTwoFactorPolicy,
		type ConsoleAllowFrom,
		type InactiveAccounts,
		type SettingSources
	} from '#lib/api/settings.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { roleLabel } from '#lib/people/users.ts';
	import { loadCustomRoles } from '#lib/state/custom-roles.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import ChoiceList from '#lib/ui/ChoiceList.svelte';
	import Input from '#lib/ui/Input.svelte';
	import ShowWhen from '#lib/ui/ShowWhen.svelte';
	import States from '#lib/ui/States.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import ChangesBar from '#lib/ui/settings/ChangesBar.svelte';
	import SettingRow from '#lib/ui/settings/SettingRow.svelte';
	import SettingsBody from '#lib/ui/settings/SettingsBody.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import { SettingsDraft, saveAndConfirm, type Change } from '#lib/ui/settings/draft.svelte.ts';
	import { DOCS_URL } from '#lib/util/links.ts';
	import { partsWithChanges, saveInParts } from '../general.ts';
	import { sessionProblems } from '../signin.ts';
	import { passkeyRoles } from '../signin-roles.ts';
	import { sourceInfo, sourceRow, type SourceInfo } from '../sources.ts';

	const canConfig = can('server.config');
	/** session.DefaultMaxPerUser: sessions per account without the switch or SESSION_MAX_PER_USER */
	const DEFAULT_MAX_PER_USER = 10;
	const errText = (err: unknown) =>
		err instanceof Error && err.message ? err.message : t('errors.server_error');

	interface Values {
		expiry_days: number | null;
		sliding: boolean;
		max_days: number | null;
		two_factor_required: boolean;
		passkey_signin: boolean;
		/** The roles that must sign in with a passkey, comma-separated in the order of passkeyRoles */
		passkey_roles: string;
		single_session: boolean;
		/** The allowed networks, one entry per line; '' for every network */
		allow_from: string;
		impersonation_mail: boolean;
		inactive_on: boolean;
		inactive_days: number | null;
		new_signin: boolean;
		password_changed: boolean;
		two_factor_changed: boolean;
		email_changed: boolean;
		[key: string]: unknown;
	}

	type Part =
		| 'sessions'
		| 'two_factor'
		| 'passkeys'
		| 'single_session'
		| 'allow_from'
		| 'impersonation'
		| 'inactive'
		| 'notices';
	const ORDER: readonly Part[] = [
		'sessions',
		'two_factor',
		'passkeys',
		'single_session',
		'allow_from',
		'impersonation',
		'inactive',
		'notices'
	];
	const NOTICES = ['new_signin', 'password_changed', 'two_factor_changed', 'email_changed'] as const;
	const PARTS: Record<Part, readonly string[]> = {
		sessions: ['expiry_days', 'sliding', 'max_days'],
		two_factor: ['two_factor_required'],
		passkeys: ['passkey_signin', 'passkey_roles'],
		single_session: ['single_session'],
		allow_from: ['allow_from'],
		impersonation: ['impersonation_mail'],
		inactive: ['inactive_on', 'inactive_days'],
		notices: NOTICES
	};
	const TITLES: Record<Part, string> = {
		sessions: 'settings.client_sessions_title',
		two_factor: 'settings.signin.require_2fa',
		passkeys: 'settings.passkeys_title',
		single_session: 'settings.signin.single_session',
		allow_from: 'settings.signin.allow_from_title',
		impersonation: 'settings.signin.impersonation_mail',
		inactive: 'settings.inactive_label',
		notices: 'settings.notices.title'
	};
	const title = (p: Part) => t(TITLES[p]);

	const onOff = (v: unknown) => (v ? t('settings.side.on') : t('settings.side.off'));
	const rolesOf = (v: unknown) =>
		String(v ?? '')
			.split(',')
			.filter(Boolean);
	/** The entries of the allowed networks as the field holds them: one per line */
	const entriesOf = (v: unknown) =>
		String(v ?? '')
			.split(/[\s,]+/)
			.filter(Boolean);
	const roleList = (v: unknown) =>
		rolesOf(v)
			.map((r) => roleLabel(r, t))
			.join(', ') || t('settings.passkey_roles_none');
	const draft = new SettingsDraft<Values>(
		{
			expiry_days: 7,
			sliding: true,
			max_days: 30,
			two_factor_required: false,
			passkey_signin: true,
			passkey_roles: '',
			single_session: false,
			allow_from: '',
			impersonation_mail: true,
			inactive_on: false,
			inactive_days: 90,
			new_signin: true,
			password_changed: true,
			two_factor_changed: true,
			email_changed: true
		},
		{
			expiry_days: { label: t('settings.client_sessions_expiry_days') },
			sliding: { label: t('settings.client_sessions_sliding'), format: onOff },
			max_days: { label: t('settings.client_sessions_max_days') },
			two_factor_required: { label: t('settings.signin.require_2fa'), format: onOff },
			passkey_signin: { label: t('settings.passkey_signin'), format: onOff },
			passkey_roles: { label: t('settings.passkey_roles'), format: roleList },
			single_session: { label: t('settings.signin.single_session'), format: onOff },
			allow_from: {
				label: t('settings.signin.allow_from_title'),
				format: (v) => entriesOf(v).join(', ') || tf('settings_ui.empty', 'empty')
			},
			impersonation_mail: { label: t('settings.signin.impersonation_mail'), format: onOff },
			inactive_on: { label: t('settings.inactive_label'), format: onOff },
			inactive_days: { label: t('settings.inactive_days') },
			...Object.fromEntries(NOTICES.map((k) => [k, { label: t(`settings.notices.${k}`), format: onOff }]))
		}
	);
	$effect(() => draft.track());

	let loaded = $state(false);
	let loadError = $state('');
	let sources = $state.raw<SettingSources>({});
	/**
	 * How many sessions an account may have with the switch off, for the
	 * help. The server says it only while the switch is off (source
	 * "default"); otherwise it is session.DefaultMaxPerUser.
	 */
	let offLimit = $state(DEFAULT_MAX_PER_USER);
	/** SESSION_MAX_PER_USER as the older answer says it, for servers without sources */
	let sessionEnv = $state<{ value: string; limit: number } | null>(null);
	/** The allowed networks as the server reads them; null for a server without them */
	let allowFrom = $state.raw<ConsoleAllowFrom | null>(null);
	/** The server's bounds for the inactive accounts rule and how early it warns */
	let inactive = $state.raw<InactiveAccounts>({ days: 0, notice_days: 7, min_days: 14, max_days: 3650 });

	const v = $derived(draft.values);
	const problems = $derived.by(() => {
		const p = sessionProblems(v);
		const n = Number(v.inactive_days);
		const daysOk =
			!v.inactive_on ||
			(v.inactive_days !== null && Number.isInteger(n) && n >= inactive.min_days && n <= inactive.max_days);
		return {
			expiry_days: p.expiry_days ? t(p.expiry_days) : '',
			max_days: p.max_days ? t(p.max_days) : '',
			inactive_days: daysOk
				? ''
				: t('settings.inactive_days_invalid', { min: inactive.min_days, max: inactive.max_days })
		};
	});

	async function loadForm() {
		try {
			const [sessions, twoFactor, consoleSessions, impersonation, inactiveRule, notices, passkeys, networks] =
				await Promise.all([
					getClientSessions(),
					getTwoFactorPolicy(),
					getConsoleSessions(),
					getImpersonationSettings(),
					getInactiveAccounts(),
					getSecurityNotices(),
					getPasskeyPolicy(),
					// A server without the allowed networks has no row for them
					getConsoleAllowFrom().catch(() => null),
					// Custom roles keep their place and label in the passkey rule
					loadCustomRoles(),
					getSettingSources()
						.then((s) => (sources = s))
						.catch(() => (sources = {}))
				]);
			offLimit = consoleSessions.source === 'default' ? consoleSessions.limit : DEFAULT_MAX_PER_USER;
			sessionEnv =
				consoleSessions.source === 'env'
					? { value: String(consoleSessions.env_value ?? ''), limit: consoleSessions.limit }
					: null;
			inactive = inactiveRule;
			allowFrom = networks;
			draft.load({
				expiry_days: Number(sessions.expiry_days ?? 7),
				sliding: sessions.sliding !== false,
				max_days: Number(sessions.max_days ?? 30),
				two_factor_required: twoFactor,
				passkey_signin: passkeys.signin,
				passkey_roles: passkeyRoles(passkeys.required_roles)
					.filter((r) => passkeys.required_roles.includes(r))
					.join(','),
				single_session: consoleSessions.single_session,
				allow_from: (networks?.saved ?? []).join('\n'),
				impersonation_mail: impersonation.notice_mail,
				inactive_on: inactiveRule.days > 0,
				inactive_days: inactiveRule.days > 0 ? inactiveRule.days : 90,
				new_signin: notices.new_signin,
				password_changed: notices.password_changed,
				two_factor_changed: notices.two_factor_changed,
				email_changed: notices.email_changed
			});
			loadError = '';
			loaded = true;
		} catch (err) {
			// Without the saved values the form would overwrite them with defaults
			loadError = errText(err);
		}
	}

	async function savePart(part: Part, values: Values) {
		if (part === 'sessions')
			await saveClientSessions({
				expiry_days: Number(values.expiry_days),
				sliding: values.sliding,
				max_days: Number(values.max_days)
			});
		else if (part === 'two_factor') await saveTwoFactorPolicy(values.two_factor_required);
		else if (part === 'passkeys')
			await savePasskeyPolicy({
				signin: values.passkey_signin,
				required_roles: rolesOf(values.passkey_roles)
			});
		else if (part === 'single_session') await saveConsoleSessions(values.single_session);
		else if (part === 'allow_from') await saveConsoleAllowFrom(entriesOf(values.allow_from).join('\n'));
		else if (part === 'impersonation') await saveImpersonationSettings(values.impersonation_mail);
		else if (part === 'inactive')
			await saveInactiveAccounts(values.inactive_on ? Number(values.inactive_days) : 0);
		else
			await saveSecurityNotices({
				new_signin: values.new_signin,
				password_changed: values.password_changed,
				two_factor_changed: values.two_factor_changed,
				email_changed: values.email_changed
			});
	}

	async function save() {
		if (draft.busy) return;
		// The upper limit is hidden while sessions are not renewed: a wrong value there goes back to the saved one
		if (!v.sliding && problems.max_days) draft.reset('max_days');
		const parts = partsWithChanges(draft.changes, PARTS, ORDER);
		const marked = [
			...(parts.includes('sessions') && problems.expiry_days ? ['client-sessions-expiry-days'] : []),
			...(parts.includes('sessions') && problems.max_days ? ['client-sessions-max-days'] : []),
			...(parts.includes('inactive') && problems.inactive_days ? ['inactive-accounts-days'] : [])
		];
		if (marked.length) {
			draft.error = tf(
				'settings_ui.fix_marked',
				'Some values are not right yet. They are marked on the page.'
			);
			document.getElementById(`${marked[0]}-control`)?.focus();
			return;
		}
		const values = $state.snapshot(draft.values) as Values;
		await saveAndConfirm(draft, () => saveInParts(parts, PARTS, title, (p) => savePart(p, values)), {
			undo,
			reload: loadForm
		});
	}

	/** Undo in the toast: every saved change back to the value it had */
	async function undo(changes: Change[]) {
		const back = {
			...($state.snapshot(draft.loaded) as Values),
			...Object.fromEntries(changes.map((c) => [c.field, c.fromValue]))
		} as Values;
		const parts = partsWithChanges(changes, PARTS, ORDER);
		await saveInParts(parts, PARTS, title, (p) => savePart(p, back));
	}

	$effect(() => {
		if (canConfig) void loadForm();
	});

	const src = (key: string): SourceInfo => sourceInfo(sources[key]);
	/** The server names no source for the Sign in as mail, inactive accounts and notices yet */
	const NO_SOURCE = sourceInfo(undefined);
	const singleInfo = $derived.by(() => {
		const info = src('console_sessions.single_session');
		if (info.lockedBy || !sessionEnv) return info;
		return { ...info, lockedBy: 'SESSION_MAX_PER_USER' };
	});

	/**
	 * With SESSION_MAX_PER_USER set, the row shows what the variable gives:
	 * on for one session, off for more, and says the number once, with the
	 * variable named in the source line only
	 */
	const envRow = $derived.by(() => {
		if (!sessionEnv) return null;
		const { value, limit } = sessionEnv;
		const help =
			limit === 1
				? tf('settings.signin.single_session_on', "A new sign-in signs out the account's other browser.")
				: limit === 0
					? tf(
							'settings.signin.sessions_any',
							'An account can be signed in on any number of browsers and devices at once.'
						)
					: tf(
							'settings.signin.sessions_up_to',
							'An account can be signed in on up to {max} browsers and devices at once.',
							{ max: limit }
						);
		const text = tf(
			'settings.signin.single_session_env_source',
			'Set in the environment file ({name}={value}). Remove it there to use this switch.',
			{ name: SESSION_ENV, value }
		);
		return { checked: limit === 1, help, source: { kind: 'environment' as const, text } };
	});
	const SESSION_ENV = 'SESSION_MAX_PER_USER';

	const NETWORK_ENV = 'CONSOLE_ALLOW_FROM';
	/** The field's placeholder: an address and a range, one per line */
	const NETWORK_EXAMPLE = '192.0.2.10\n198.51.100.0/24';
	/** CONSOLE_ALLOW_FROM locks the allowed networks: the field shows its list, read only */
	const networkInfo = $derived.by(() => {
		const info = src('console_allow_from.allow_from');
		if (info.lockedBy || allowFrom?.source !== 'env') return info;
		return {
			...info,
			lockedBy: NETWORK_ENV,
			source: {
				kind: 'environment' as const,
				text: tf('settings_ui.source_env_locked', 'Set in the environment file ({name}), change it there', {
					name: NETWORK_ENV
				})
			}
		};
	});
	const networkLocked = $derived(networkInfo.lockedBy !== '');
	const networkHelp = $derived(
		[
			t('settings.signin.allow_from_hint'),
			allowFrom?.your_address
				? t('settings.signin.allow_from_your_address', { address: allowFrom.your_address })
				: ''
		]
			.filter(Boolean)
			.join(' ')
	);
	const networkError = $derived(
		networkLocked && allowFrom?.env_error
			? t('settings.signin.allow_from_env_error', { name: NETWORK_ENV, error: allowFrom.env_error })
			: ''
	);

	function days(e: Event): number | null {
		const raw = (e.currentTarget as HTMLInputElement).value;
		return raw === '' ? null : Number(raw);
	}
</script>

{#snippet bar()}<ChangesBar {draft} onsave={save} />{/snippet}

{#if canConfig}
	<SettingsBody {bar}>
		{#if loadError && !loaded}
			<States kind="error" message={loadError} onretry={() => void loadForm()} />
		{:else if !loaded}
			<States kind="loading" />
		{:else}
			<SettingsGroup
				id="client-sessions-form"
				title={t('settings.client_sessions_title')}
				description={t('settings.client_sessions_desc')}
				consequence={tf(
					'settings.signin.client_sessions_next',
					'Applies from the next sign-in of a RustDesk app. Apps signed in now keep their session.'
				)}
			>
				<SettingRow
					id="client-sessions-expiry-days"
					label={t('settings.client_sessions_expiry_days')}
					help={tf(
						'settings.signin.expiry_help',
						'When Extend session on activity is off, apps must sign in again after this many days.'
					)}
					error={problems.expiry_days}
					keyName="API_TOKEN_EXPIRY_DAYS"
					{...sourceRow(draft, 'expiry_days', src('client_sessions.expiry_days'))}
				>
					{#snippet control(f)}
						<Input
							id={f.id}
							describedby={f.describedby}
							invalid={f.invalid}
							type="number"
							min="1"
							max="365"
							width="short"
							value={v.expiry_days}
							oninput={(e) => draft.set('expiry_days', days(e))}
						/>
					{/snippet}
				</SettingRow>
				<SettingRow
					id="client-sessions-sliding"
					label={t('settings.client_sessions_sliding')}
					help={t('settings.client_sessions_sliding_hint')}
					checked={v.sliding}
					onchange={(on) => draft.set('sliding', on)}
					controls="client-sessions-max-group"
					{...sourceRow(draft, 'sliding', src('client_sessions.sliding'))}
				/>
				<!-- The upper limit counts only while sessions are renewed -->
				<ShowWhen id="client-sessions-max-group" class="setting-rows-when" when={v.sliding}>
					<SettingRow
						id="client-sessions-max-days"
						label={t('settings.client_sessions_max_days')}
						help={tf(
							'settings.signin.max_days_help',
							'Upper limit for the renewal, counted from the first sign-in.'
						)}
						error={problems.max_days}
						{...sourceRow(draft, 'max_days', src('client_sessions.max_days'))}
					>
						{#snippet control(f)}
							<Input
								id={f.id}
								describedby={f.describedby}
								invalid={f.invalid}
								type="number"
								min="1"
								max="365"
								width="short"
								value={v.max_days}
								oninput={(e) => draft.set('max_days', days(e))}
							/>
						{/snippet}
					</SettingRow>
				</ShowWhen>
			</SettingsGroup>

			<SettingsGroup
				id="console-signin-section"
				title={tf('settings.signin.console_title', 'Signing in to the console')}
				description={tf(
					'settings.signin.console_note',
					'Rules for every account that signs in to this console.'
				)}
				consequence={tf(
					'settings.signin.console_effect',
					'Applies from the next sign-in. People signed in now stay signed in.'
				)}
			>
				<SettingRow
					id="require-two-factor"
					label={t('settings.signin.require_2fa')}
					help={t('settings.signin.require_2fa_hint')}
					checked={v.two_factor_required}
					onchange={(on) => draft.set('two_factor_required', on)}
					{...sourceRow(draft, 'two_factor_required', src('two_factor.required'))}
				/>
				<SettingRow
					id="passkey-signin"
					label={t('settings.passkey_signin')}
					help={t('settings.passkey_signin_hint')}
					checked={v.passkey_signin}
					onchange={(on) => draft.set('passkey_signin', on)}
					terms={['passkey', 'WebAuthn', 'FIDO2']}
					{...sourceRow(draft, 'passkey_signin', src('passkeys.signin'))}
				/>
				<SettingRow
					id="passkey-required-roles"
					label={t('settings.passkey_roles')}
					help={t('settings.passkey_roles_hint')}
					group
					terms={['passkey', 'security key', 'phishing']}
					{...sourceRow(draft, 'passkey_roles', src('passkeys.required_roles'))}
				>
					{#snippet control(f)}
						<div id={f.id}>
							<ChoiceList
								type="checkbox"
								name="passkey_required_roles"
								labelledby={f.labelledby}
								describedby={f.describedby}
								selected={rolesOf(v.passkey_roles)}
								onchange={(role, on) => {
									const now = new Set(rolesOf(v.passkey_roles));
									if (on) now.add(role);
									else now.delete(role);
									draft.set(
										'passkey_roles',
										passkeyRoles([...now])
											.filter((r) => now.has(r))
											.join(',')
									);
								}}
								choices={passkeyRoles(rolesOf(v.passkey_roles)).map((r) => ({
									id: `passkey-role-${r}`,
									value: r,
									title: roleLabel(r, t)
								}))}
							/>
						</div>
					{/snippet}
				</SettingRow>
				{@const single = sourceRow(draft, 'single_session', singleInfo)}
				<SettingRow
					id="single-session"
					label={tf('settings.signin.single_session', 'One session per account')}
					help={envRow?.help ??
						tf(
							'settings.signin.single_session_hint',
							"A new sign-in signs out the account's other browser. Off: an account can be signed in on up to {max} browsers and devices at once.",
							{ max: offLimit }
						)}
					checked={envRow ? envRow.checked : v.single_session}
					onchange={(on) => draft.set('single_session', on)}
					disabled={singleInfo.lockedBy !== ''}
					keyName={envRow ? undefined : SESSION_ENV}
					terms={[SESSION_ENV]}
					{...single}
					source={envRow?.source ?? single.source}
					onreset={singleInfo.lockedBy ? undefined : single.onreset}
				/>
				<SettingRow
					id="impersonation-mail"
					label={t('settings.signin.impersonation_mail')}
					help={t('settings.signin.impersonation_mail_hint')}
					checked={v.impersonation_mail}
					onchange={(on) => draft.set('impersonation_mail', on)}
					{...sourceRow(draft, 'impersonation_mail', NO_SOURCE)}
				/>
				<SettingRow
					id="inactive-accounts"
					label={t('settings.inactive_label')}
					help={t('settings.inactive_hint', { notice: inactive.notice_days })}
					checked={v.inactive_on}
					onchange={(on) => draft.set('inactive_on', on)}
					controls="inactive-accounts-days-group"
					{...sourceRow(draft, 'inactive_on', NO_SOURCE)}
				/>
				<ShowWhen id="inactive-accounts-days-group" class="setting-rows-when" when={v.inactive_on}>
					<SettingRow
						id="inactive-accounts-days"
						label={t('settings.inactive_days')}
						help={t('settings.inactive_days_hint', { min: inactive.min_days, max: inactive.max_days })}
						error={problems.inactive_days}
						changed={draft.isChanged('inactive_days')}
					>
						{#snippet control(f)}
							<Input
								id={f.id}
								describedby={f.describedby}
								invalid={f.invalid}
								type="number"
								min={inactive.min_days}
								max={inactive.max_days}
								width="short"
								value={v.inactive_days}
								oninput={(e) => draft.set('inactive_days', days(e))}
							/>
						{/snippet}
						<a
							class="inactive-docs"
							href={`${DOCS_URL}/people/users-and-roles#accounts-nobody-uses`}
							target="_blank"
							rel="noopener noreferrer">{tf('settings.inactive_docs', 'Accounts this leaves alone')}</a
						>
					</SettingRow>
				</ShowWhen>
			</SettingsGroup>

			{#if allowFrom}
				{@const networks = sourceRow(draft, 'allow_from', networkInfo, (d) =>
					Array.isArray(d) ? d.join('\n') : ''
				)}
				<SettingsGroup
					id="console-allow-from-section"
					title={t('settings.signin.allow_from_title')}
					description={t('settings.signin.allow_from_note')}
					consequence={t('settings.signin.allow_from_effect')}
				>
					<SettingRow
						id="console-allow-from"
						label={t('settings.signin.allow_from')}
						help={networkHelp}
						error={networkError}
						disabled={networkLocked}
						keyName={NETWORK_ENV}
						terms={[NETWORK_ENV, 'IP', 'CIDR', 'allowlist', 'firewall']}
						{...networks}
						onreset={networkLocked ? undefined : networks.onreset}
					>
						{#snippet control(f)}
							<Textarea
								id={f.id}
								describedby={f.describedby}
								invalid={f.invalid}
								class="mono"
								rows={4}
								spellcheck="false"
								autocomplete="off"
								placeholder={NETWORK_EXAMPLE}
								disabled={networkLocked}
								value={networkLocked ? (allowFrom?.allow_from ?? []).join('\n') : v.allow_from}
								oninput={(e) => draft.set('allow_from', (e.currentTarget as HTMLTextAreaElement).value)}
							/>
						{/snippet}
					</SettingRow>
				</SettingsGroup>
			{/if}

			<SettingsGroup
				id="security-notices"
				title={t('settings.notices.title')}
				description={t('settings.notices.note')}
			>
				{#each NOTICES as key (key)}
					<SettingRow
						id="security-notice-{key}"
						label={t(`settings.notices.${key}`)}
						help={t(`settings.notices.${key}_hint`)}
						checked={v[key]}
						onchange={(on) => draft.set(key, on)}
						{...sourceRow(draft, key, NO_SOURCE)}
					/>
				{/each}
			</SettingsGroup>
		{/if}
	</SettingsBody>
{/if}

<style>
	.inactive-docs {
		font-size: var(--text-sm);
	}
	/* Rows that show for one choice sit in the list like the others */
	:global(.show-when.setting-rows-when) {
		gap: 0;
		margin-bottom: 0;
	}
</style>
