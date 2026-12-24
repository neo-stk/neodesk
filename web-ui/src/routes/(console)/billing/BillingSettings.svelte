<!--
  Billing settings (#billing-settings-panel): a closed section in the side
  column, opened by ?settings=1 or ?tab=settings. The link to the server
  clock settings, the rules of the billed time (idle time, free short
  sessions, minimum charge, cap, work report, rounding of new packages;
  a package can set its own), whether email sending works, and the help
  request email options (the other three show while "Send email for new
  help requests" is on). One save bar saves both groups. Loads when it opens. People without billing.manage see the
  options switched off for editing and no save bar. The options show only
  once the stored values loaded, so a save never writes the start values.
  The settings pattern (PATTERN.md rules 1, 5, 6 and 11): a change waits
  in the save bar until Save, the toast names it, each option says what it
  does. That no mail goes out without email sending is said once on the
  group, with its link; nobody to mail is said under the main option.
  Accounts with server.config also pick the notification channels that
  get a message for each new help request (they subscribe to
  help_request.opened); they are saved after the mail options and rules.
-->
<script lang="ts">
	import { tick, untrack } from 'svelte';
	import {
		getBillingRules,
		getEmailConfig,
		saveBillingRules,
		saveEmailConfig,
		smtpConfigured,
		type BillingRules
	} from '#lib/api/billing.ts';
	import ChannelPicker from '#lib/channels/ChannelPicker.svelte';
	import { HELP_REQUEST_OPENED, Subscriptions } from '#lib/channels/subscriptions.svelte.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { currencyOptions } from '#lib/i18n/format.ts';
	import { DEFAULT_CURRENCY, DEFAULT_ROUNDING_MINUTES } from '#lib/serverarea/billing.ts';
	import { can, canWrite } from '#lib/state/session.svelte.ts';
	import Disclosure from '#lib/ui/Disclosure.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import ChangesBar from '#lib/ui/settings/ChangesBar.svelte';
	import SettingRow from '#lib/ui/settings/SettingRow.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import { PartlySaved, SettingsDraft, saveAndConfirm } from '#lib/ui/settings/draft.svelte.ts';
	import { RULE_RANGE, ruleErrors, ruleFormat, ruleLabel, wholeNumber, type RuleKey } from './rules.ts';

	let { open = false, canManage }: { open?: boolean; canManage: boolean } = $props();

	/** The channels for help requests are server settings (server.config), not billing ones */
	const showChannels = can('server.config');
	const canChannels = $derived(showChannels && canWrite('server.config'));
	const subs = new Subscriptions(HELP_REQUEST_OPENED);

	// svelte-ignore state_referenced_locally
	let isOpen = $state(open);
	let loaded = $state(false);
	let loadError = $state(false);
	/** The stored values are in the draft */
	let ready = $state(false);
	let smtp = $state<boolean | null>(null);
	let host = $state<HTMLElement | null>(null);

	type Values = {
		help_requests_enabled: boolean;
		notify_assigned_operators: boolean;
		fallback_alert_email: boolean;
		include_folder_in_subject: boolean;
		/** The channels subscribed to help_request.opened */
		channels: string[];
	} & BillingRules;
	const RULE_KEYS = [
		'idle_exclude',
		'idle_threshold_minutes',
		'idle_bill_threshold',
		'free_seconds',
		'minimum_minutes',
		'cap_minutes',
		'require_work_report',
		'default_rounding_minutes',
		'default_currency'
	] as const satisfies readonly RuleKey[];
	const KEYS = [
		'help_requests_enabled',
		'notify_assigned_operators',
		'fallback_alert_email',
		'include_folder_in_subject'
	] as const;
	const label = (k: (typeof KEYS)[number]) => t(`commercialization.notifications.${k}`);

	const draft = new SettingsDraft<Values>(
		{
			help_requests_enabled: true,
			notify_assigned_operators: true,
			fallback_alert_email: true,
			include_folder_in_subject: true,
			channels: [],
			default_rounding_minutes: DEFAULT_ROUNDING_MINUTES,
			default_currency: DEFAULT_CURRENCY,
			require_work_report: false,
			free_seconds: 0,
			minimum_minutes: 0,
			cap_minutes: 0,
			idle_exclude: false,
			idle_threshold_minutes: 2,
			idle_bill_threshold: false
		},
		{
			...Object.fromEntries(KEYS.map((k) => [k, { label: label(k) }])),
			channels: { label: t('channels.notify.label'), format: (v) => subs.names(v as string[]) },
			...Object.fromEntries(
				RULE_KEYS.map((k) => [k, { label: ruleLabel(k), format: (v: unknown) => ruleFormat(k, v) }])
			)
		}
	);
	$effect(() => draft.track());
	const currencies = currencyOptions();

	async function load() {
		loaded = true;
		smtpConfigured().then(
			(on) => (smtp = on),
			() => (smtp = false)
		);
		loadError = false;
		try {
			const [mail, rules, channels] = await Promise.all([
				getEmailConfig(),
				getBillingRules(),
				showChannels ? subs.load() : Promise.resolve([])
			]);
			draft.load({ ...mail, ...rules, channels });
			ready = true;
		} catch {
			loadError = true;
		}
	}

	$effect(() => {
		if (isOpen && !untrack(() => loaded)) void load();
	});

	// Opened from the URL: scroll it into view once it is drawn
	$effect(() => {
		if (!untrack(() => open)) return;
		void tick().then(() => host?.scrollIntoView({ block: 'start' }));
	});

	const HELP: Record<(typeof KEYS)[number], [string, string]> = {
		help_requests_enabled: [
			'commercialization.notifications.help_requests_hint',
			'A mail goes out when a device asks for help.'
		],
		notify_assigned_operators: [
			'commercialization.notifications.notify_assigned_hint',
			'The mail goes to the operators who have the device’s folder or group.'
		],
		fallback_alert_email: [
			'commercialization.notifications.fallback_hint',
			'When no operator gets the mail, it goes to the alert address in Settings, Integrations & mail, Email.'
		],
		include_folder_in_subject: [
			'commercialization.notifications.folder_subject_hint',
			'The subject names the device’s folder, so mails can be sorted by it.'
		]
	};
	const help = (k: (typeof KEYS)[number]) => tf(HELP[k][0], HELP[k][1]);

	const noRecipient = $derived(
		draft.values.help_requests_enabled &&
			!draft.values.notify_assigned_operators &&
			!draft.values.fallback_alert_email
	);

	const errors = $derived(ruleErrors(draft.values));
	const rulesValid = $derived(Object.keys(errors).length === 0);
	const idleChoices = $derived([
		{ value: 'whole', label: tf('commercialization.rules.idle_whole_option', 'Leave out the whole stretch') },
		{
			value: 'past',
			label: tf(
				'commercialization.rules.idle_past_option',
				'Bill the first {count} min, leave out the rest',
				{
					count: draft.values.idle_threshold_minutes
				}
			)
		}
	]);

	const pick = <K extends keyof Values>(keys: readonly K[]) =>
		Object.fromEntries(keys.map((k) => [k, draft.values[k]])) as Pick<Values, K>;
	const among = (keys: readonly string[], fields: string[]) => fields.some((f) => keys.includes(f));

	/** Saves the mail options, the rules and the channels, each only when one of its fields changed */
	async function save(changes: { field: string }[]) {
		const fields = changes.map((c) => c.field);
		const mail = among(KEYS, fields);
		if (mail) await saveEmailConfig(pick(KEYS));
		const saved = (keys: readonly string[]) => fields.filter((f) => keys.includes(f));
		if (among(RULE_KEYS, fields)) {
			try {
				await saveBillingRules(pick(RULE_KEYS));
			} catch (err) {
				if (!mail) throw err;
				const why = err instanceof Error ? err.message : '';
				throw new PartlySaved(
					`${tf('commercialization.rules.not_saved', 'The mail options are saved, the billing rules are not.')} ${why}`.trim(),
					saved(KEYS)
				);
			}
		}
		if (!fields.includes('channels')) return;
		try {
			await subs.save(draft.values.channels);
		} catch (err) {
			if (fields.length === 1) throw err;
			const why = err instanceof Error ? err.message : '';
			throw new PartlySaved(
				`${t('channels.notify.not_saved')} ${why}`.trim(),
				fields.filter((f) => f !== 'channels')
			);
		}
	}
</script>

{#snippet numberRow(k: keyof typeof RULE_RANGE, help: string)}
	<SettingRow
		id="billing-rule-{k.replaceAll('_', '-')}"
		label={ruleLabel(k)}
		{help}
		disabled={!canManage}
		changed={draft.isChanged(k)}
		error={errors[k]}
	>
		{#snippet control(f)}
			<Input
				id={f.id}
				describedby={f.describedby}
				invalid={f.invalid}
				disabled={!canManage}
				type="number"
				width="short"
				min={String(RULE_RANGE[k][0])}
				max={String(RULE_RANGE[k][1])}
				step="1"
				value={Number.isNaN(draft.values[k]) ? '' : String(draft.values[k])}
				oninput={(e) => draft.set(k, wholeNumber(e.currentTarget.value))}
			/>
		{/snippet}
	</SettingRow>
{/snippet}

{#snippet row(k: (typeof KEYS)[number], noEffect?: string)}
	<SettingRow
		id="billing-notif-{k.replaceAll('_', '-')}"
		label={label(k)}
		help={help(k)}
		checked={draft.values[k]}
		disabled={!canManage}
		changed={draft.isChanged(k)}
		onchange={(on) => draft.set(k, on)}
		{noEffect}
	/>
{/snippet}

<div id="billing-settings-panel" class="settings" bind:this={host}>
	<Disclosure class="section" title={t('commercialization.ui.settings_title')} bind:open={isOpen}>
		<div class="body">
			<p class="section-note">
				{t('commercialization.ui.settings_note')}
				<a href={link('/settings?tab=time')}>{t('commercialization.clock.open_time_settings')}</a>
			</p>
			{#if loadError}
				<States kind="error" message={t('commercialization.ui.error_settings')} onretry={() => void load()} />
			{/if}
			{#if ready}
				<SettingsGroup
					id="billing-rules"
					level={3}
					title={tf('commercialization.rules.title', 'Billed time')}
					description={tf(
						'commercialization.rules.desc',
						'How the time of a session becomes billed minutes. A package can set its own rules in its sheet.'
					)}
					consequence={tf('commercialization.rules.applies', 'Applies to sessions that end after the save.')}
				>
					<SettingRow
						id="billing-rule-idle-exclude"
						label={ruleLabel('idle_exclude')}
						help={tf(
							'commercialization.rules.idle_exclude_hint',
							'Stretches without mouse, keyboard or clipboard input on the device are not billed. The device reports them; devices on older NeoDesk clients are billed in full.'
						)}
						checked={draft.values.idle_exclude}
						disabled={!canManage}
						changed={draft.isChanged('idle_exclude')}
						onchange={(on) => draft.set('idle_exclude', on)}
						controls="billing-rule-idle-more"
					/>
					<div id="billing-rule-idle-more" hidden={!draft.values.idle_exclude}>
						{@render numberRow(
							'idle_threshold_minutes',
							tf(
								'commercialization.rules.idle_threshold_hint',
								'A stretch without input counts as idle once it is this many minutes long.'
							)
						)}
						<SettingRow
							id="billing-rule-idle-bill-threshold"
							label={ruleLabel('idle_bill_threshold')}
							help={tf(
								'commercialization.rules.idle_bill_threshold_hint',
								'What an idle stretch takes off the bill: all of it, or only the time past the threshold.'
							)}
							disabled={!canManage}
							changed={draft.isChanged('idle_bill_threshold')}
						>
							{#snippet control(f)}
								<Select
									id={f.id}
									describedby={f.describedby}
									disabled={!canManage}
									options={idleChoices}
									value={draft.values.idle_bill_threshold ? 'past' : 'whole'}
									onchange={(e) => draft.set('idle_bill_threshold', e.currentTarget.value === 'past')}
								/>
							{/snippet}
						</SettingRow>
					</div>
					{@render numberRow(
						'free_seconds',
						tf(
							'commercialization.rules.free_seconds_hint',
							'Sessions shorter than this many seconds are not billed, such as a wrong device or a quick check. 0 is off.'
						)
					)}
					{@render numberRow(
						'minimum_minutes',
						tf(
							'commercialization.rules.minimum_hint',
							'Every billed session counts at least this many minutes. 0 is off.'
						)
					)}
					{@render numberRow(
						'cap_minutes',
						tf(
							'commercialization.rules.cap_hint',
							'A session never bills more than this many minutes, for one left open by mistake. 0 is off.'
						)
					)}
					<SettingRow
						id="billing-rule-require-report"
						label={ruleLabel('require_work_report')}
						help={tf(
							'commercialization.rules.require_report_hint',
							'A finished session waits for the technician’s work report before it counts as closed.'
						)}
						checked={draft.values.require_work_report}
						disabled={!canManage}
						changed={draft.isChanged('require_work_report')}
						onchange={(on) => draft.set('require_work_report', on)}
					/>
					{@render numberRow(
						'default_rounding_minutes',
						tf(
							'commercialization.rules.default_rounding_hint',
							'The rounding step a new package starts with. Each package keeps its own.'
						)
					)}
					<SettingRow
						id="billing-rule-default-currency"
						label={ruleLabel('default_currency')}
						help={t('commercialization.rules.default_currency_hint')}
						disabled={!canManage}
						changed={draft.isChanged('default_currency')}
					>
						{#snippet control(f)}
							<Select
								id={f.id}
								describedby={f.describedby}
								disabled={!canManage}
								width="medium"
								options={currencies}
								value={draft.values.default_currency}
								onchange={(e) => draft.set('default_currency', e.currentTarget.value)}
							/>
						{/snippet}
					</SettingRow>
				</SettingsGroup>
				<SettingsGroup
					id="billing-notifications"
					level={3}
					title={t('commercialization.notifications.title')}
					description={t('commercialization.notifications.desc')}
					consequence={t('commercialization.ui.applies_now')}
				>
					{#snippet note()}
						<!-- Whether any of these mails can go out holds for the whole group: said once, here, with the way to fix it -->
						<p class={['line', 'smtp', smtp === false && 'is-warning']}>
							{#if smtp === true}{t(
									'commercialization.notifications.smtp_configured'
								)}{:else if smtp === false}{tf(
									'commercialization.notifications.no_smtp_note',
									'Email sending is not set up, so none of these mails go out yet.'
								)}{/if}
							<a href={link('/settings?tab=email')}>{t('commercialization.notifications.smtp_link')}</a>
						</p>
					{/snippet}
					{@render row('help_requests_enabled')}
					{#if draft.values.help_requests_enabled}
						{#if noRecipient}
							<p class="warn" role="status">
								{tf(
									'commercialization.notifications.no_recipient',
									'Has no effect: nobody gets the mail while both options below are off.'
								)}
							</p>
						{/if}
						{@render row('notify_assigned_operators')}
						{@render row('fallback_alert_email')}
						{@render row('include_folder_in_subject')}
					{/if}
					{#if showChannels}
						<SettingRow
							id="billing-notif-channels"
							label={t('channels.notify.label')}
							help={t('channels.notify.help_hint')}
							group
							disabled={!canChannels}
							changed={draft.isChanged('channels')}
						>
							{#snippet control(f)}
								<ChannelPicker
									channels={subs.channels}
									error={subs.error}
									labelledby={f.labelledby}
									describedby={f.describedby}
									disabled={!canChannels}
									testid="help-request-channels"
									value={draft.values.channels}
									onchange={(ids) => draft.set('channels', [...ids])}
								/>
							{/snippet}
						</SettingRow>
					{/if}
				</SettingsGroup>
			{/if}
		</div>
	</Disclosure>
	{#if (canManage || canChannels) && ready}
		<ChangesBar
			{draft}
			saveLabel={t('commercialization.notifications.save')}
			onsave={() => (rulesValid ? saveAndConfirm(draft, save) : undefined)}
		/>
	{/if}
</div>

<style>
	.settings {
		scroll-margin-top: calc(var(--topbar-h, 56px) + var(--space-4));
	}
	.body {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		margin-top: var(--space-2);
	}
	.line {
		margin: 0;
	}
	.smtp.is-warning {
		color: var(--warning);
	}
	.smtp {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-3);
		font-size: var(--text-sm);
	}
	.warn {
		margin: 0;
		padding: var(--space-2) var(--row-pad-x);
		border-bottom: 1px solid var(--rule);
		color: var(--warning);
		font-size: var(--text-sm);
	}
</style>
