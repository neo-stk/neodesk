<!--
  Settings › Joining (server.config): how a new device gets in and what
  people see of it, as one draft with one save bar (PATTERN.md rule 1).
  The join mode with where it comes from (it is changed in one place,
  Device tokens, under enrollment.manage: BUGS L100), the approval form,
  the default device visibility and the availability history. Save sends
  the parts that changed to their own endpoints, one after the other
  (lib/settings/general.ts saveInParts); the toast after saving offers
  Undo, since visibility decides who sees which devices. Each row says
  where its value comes from (lib/settings/sources.ts).

  Server key: whether devices need the server's key to connect. The
  server turns it on at the first start of a new install and leaves it
  off on an install that had devices before; while it is off, a line
  says how many devices connected without the key, with a button that
  turns it on at once.

  Oldest key exchange: the oldest key exchange version the server, the
  browser viewer and the NeoDesk apps accept (0 every app, 1 one key per
  direction of a session). Under it, the devices that last connected with
  an older version than the one chosen (or than the newest, while every
  app is allowed), so the admin sees who a higher minimum shuts out, and
  how many devices the server has not seen connect with a version yet.

  Element ids are the old page's (the rows and groups carry them), for
  links and the settings search.
-->
<script lang="ts">
	import type { EnrollmentMode } from '#lib/api/enrollment.ts';
	import {
		getAvailabilityHistory,
		getDeviceScope,
		getEnrollment,
		getKeyExchange,
		getServerKeyCheck,
		getSettingSources,
		saveAvailabilityHistory,
		saveDeviceScope,
		saveEnrollment,
		saveKeyExchange,
		saveServerKeyCheck,
		type KeyExchange,
		type ServerKeyCheck,
		type SettingSources
	} from '#lib/api/settings.ts';
	import { formatDateTime, formatNumber } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import ChoiceList from '#lib/ui/ChoiceList.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import ShowWhen from '#lib/ui/ShowWhen.svelte';
	import States from '#lib/ui/States.svelte';
	import ChangesBar from '#lib/ui/settings/ChangesBar.svelte';
	import SettingRow from '#lib/ui/settings/SettingRow.svelte';
	import SettingsBody from '#lib/ui/settings/SettingsBody.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { SettingsDraft, saveAndConfirm, type Change } from '#lib/ui/settings/draft.svelte.ts';
	import { partsWithChanges, saveInParts } from '../general.ts';
	import { sourceInfo, sourceRow } from '../sources.ts';
	import { errorText } from '#lib/util/error-text.ts';
	import { wholeInRange } from '#lib/util/numbers.ts';

	const canConfig = can('server.config');
	/** The join mode is changed on Device tokens, under the permission that page asks */
	const canChangeMode = can('enrollment.manage');

	interface Values {
		join_mode: EnrollmentMode;
		rich_approve: boolean;
		tag_picker: boolean;
		scope: 'open' | 'restricted';
		tickets_for_all: boolean;
		availability_enabled: boolean;
		availability_days: number | null;
		key_check: boolean;
		min_kx: string;
		[key: string]: unknown;
	}

	type Part = 'approvals' | 'keycheck' | 'kx' | 'scope' | 'availability';
	const ORDER: readonly Part[] = ['approvals', 'keycheck', 'kx', 'scope', 'availability'];
	const PARTS: Record<Part, readonly string[]> = {
		approvals: ['rich_approve', 'tag_picker'],
		keycheck: ['key_check'],
		kx: ['min_kx'],
		scope: ['scope', 'tickets_for_all'],
		availability: ['availability_enabled', 'availability_days']
	};
	const TITLES: Record<Part, [string, string]> = {
		approvals: ['settings.joining.approval_title', 'Approving a device'],
		keycheck: ['settings.server_key.title', 'Server key'],
		kx: ['settings.key_exchange.title', 'Oldest key exchange'],
		scope: ['settings.device_scope_title', 'Device visibility default'],
		availability: ['settings.availability_history_title', 'Availability history']
	};

	const onOff = (v: unknown) => (v ? t('settings.side.on') : t('settings.side.off'));
	const modeName = (v: unknown) => t(`tokens.mode_${String(v)}`);
	const kxName = (v: unknown) =>
		String(v) === '0'
			? tf('settings.key_exchange.v0_title', 'Version 0, every app')
			: tf('settings.key_exchange.version_title', 'Version {version}', { version: String(v) });
	const scopeName = (v: unknown) =>
		v === 'restricted' ? t('settings.general.scope_restricted') : t('settings.general.scope_open');

	const draft = new SettingsDraft<Values>(
		{
			join_mode: 'open',
			rich_approve: true,
			tag_picker: true,
			scope: 'open',
			tickets_for_all: true,
			availability_enabled: false,
			availability_days: 30,
			key_check: false,
			min_kx: '0'
		},
		{
			join_mode: { label: t('tokens.enrollment_mode'), format: modeName },
			rich_approve: { label: t('settings.enrollment_rich_approve'), format: onOff },
			tag_picker: { label: t('settings.enrollment_tag_picker'), format: onOff },
			scope: { label: t('settings.device_scope_title'), format: scopeName },
			tickets_for_all: { label: t('settings.general.tickets_for_all'), format: onOff },
			availability_enabled: { label: t('settings.availability_history_enable'), format: onOff },
			availability_days: { label: t('settings.general.retention_label') },
			key_check: { label: tf('settings.server_key.require_label', 'Require the server key'), format: onOff },
			min_kx: { label: tf('settings.key_exchange.min_label', 'Oldest version allowed'), format: kxName }
		}
	);
	$effect(() => draft.track());

	let loaded = $state(false);
	let loadError = $state('');
	let pendingCount = $state(0);
	let sources = $state.raw<SettingSources>({});
	/** The check as the server has it: the hint shows while it is off */
	let keyCheck = $state.raw<ServerKeyCheck | null>(null);
	/** The minimum as the server has it, with the devices on older versions */
	let kx = $state.raw<KeyExchange | null>(null);
	let turningOn = $state(false);

	const v = $derived(draft.values);
	const daysProblem = $derived(
		wholeInRange(v.availability_days, 1, 3650) === null ? t('settings.general.retention_error') : ''
	);

	async function loadForm() {
		try {
			const [enrollment, scope, availability, check, kxNow] = await Promise.all([
				getEnrollment(),
				getDeviceScope(),
				getAvailabilityHistory(),
				getServerKeyCheck(),
				getKeyExchange(),
				getSettingSources()
					.then((s) => (sources = s))
					.catch(() => (sources = {}))
			]);
			pendingCount = Number(enrollment.pending_count) || 0;
			const mode = enrollment.mode;
			draft.load({
				join_mode: mode === 'managed' || mode === 'locked' ? mode : 'open',
				rich_approve: enrollment.rich_approve !== false,
				tag_picker: enrollment.tag_picker !== false,
				scope: scope.mode,
				tickets_for_all: scope.tickets_without_device === 'all',
				availability_enabled: availability.enabled === true,
				availability_days: Number(availability.retention_days) || 30,
				key_check: check.enforced,
				min_kx: String(kxNow.min_version)
			});
			keyCheck = check;
			kx = kxNow;
			loadError = '';
			loaded = true;
		} catch (err) {
			// Without the saved values the form would overwrite them with defaults
			loadError = errorText(err, t('errors.server_error'));
		}
	}

	async function savePart(part: Part, values: Values) {
		if (part === 'approvals')
			await saveEnrollment({ rich_approve: values.rich_approve, tag_picker: values.tag_picker });
		else if (part === 'keycheck') keyCheck = await saveServerKeyCheck(values.key_check);
		else if (part === 'kx') kx = await saveKeyExchange(Number(values.min_kx));
		else if (part === 'scope')
			await saveDeviceScope({
				mode: values.scope,
				tickets_without_device: values.tickets_for_all ? 'all' : 'own'
			});
		else await saveAvailabilityHistory(values.availability_enabled, Number(values.availability_days));
	}

	const title = (p: Part) => tf(TITLES[p][0], TITLES[p][1]);

	async function save() {
		if (draft.busy) return;
		// The days are hidden while the history is off: a wrong value there goes back to the saved one
		if (!v.availability_enabled && daysProblem) draft.reset('availability_days');
		const parts = partsWithChanges(draft.changes, PARTS, ORDER);
		if (parts.includes('availability') && daysProblem) {
			draft.error = tf(
				'settings_ui.fix_marked',
				'Some values are not right yet. They are marked on the page.'
			);
			document.getElementById('availability-history-retention-control')?.focus();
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

	/** The hint's button: turns the check on at once */
	async function requireKey() {
		if (turningOn) return;
		turningOn = true;
		try {
			keyCheck = await saveServerKeyCheck(true);
			draft.set('key_check', keyCheck.enforced);
			draft.commit(['key_check']);
			toast.success(tf('settings.server_key.turned_on', 'Devices now need the server key to connect.'));
		} catch (err) {
			toast.error(errorText(err, t('errors.server_error')));
		} finally {
			turningOn = false;
		}
	}

	const modeInfo = $derived(sourceInfo(sources['enrollment.mode']));

	/** The versions to choose from: 0 up to the newest the server speaks */
	const kxVersions = $derived(Array.from({ length: (kx?.newest_version ?? 1) + 1 }, (_, i) => i));
	/** The version the list compares with: the one chosen, or 1 while every app is allowed */
	const kxTarget = $derived(Math.max(Number(v.min_kx), 1));
	/** The devices the target shuts out */
	const kxShutOut = $derived((kx?.old_devices ?? []).filter((d) => d.kx_version < kxTarget));

	const sections = $derived([
		{ id: 'joining-mode-section', label: t('tokens.enrollment_mode') },
		{ id: 'enrollment-settings-section', label: title('approvals') },
		{ id: 'server-key-check-section', label: title('keycheck') },
		{ id: 'key-exchange-section', label: title('kx') },
		{ id: 'device-scope-settings-panel', label: t('settings.device_scope_title') },
		{ id: 'availability-history-settings-panel', label: t('settings.availability_history_title') }
	]);
</script>

{#snippet bar()}<ChangesBar {draft} onsave={save} />{/snippet}

{#if !canConfig}
	<States message={t('settings.page.admin_only')} />
{:else}
	<SettingsBody {sections} {bar}>
		{#if loadError && !loaded}
			<States kind="error" message={loadError} onretry={() => void loadForm()} />
		{:else if !loaded}
			<States kind="loading" />
		{:else}
			<SettingsGroup
				id="joining-mode-section"
				title={t('tokens.enrollment_mode')}
				description={tf('settings.joining.mode_note', 'Which new devices may join this server, and how.')}
				consequence={tf(
					'settings.joining.mode_effect',
					'Applies to the next device that asks to join. Devices that already joined stay.'
				)}
			>
				<SettingRow
					id="enrollment-mode"
					label={t('tokens.enrollment_mode')}
					help={t(`tokens.mode_${v.join_mode}_desc`)}
					group
					keyName="ENROLLMENT_MODE"
					source={modeInfo.source}
				>
					{#snippet control(f)}
						<div id={f.id} role="group" aria-labelledby={f.labelledby} aria-describedby={f.describedby}>
							<p class="mode-now"><strong>{t(`tokens.mode_${v.join_mode}`)}</strong></p>
							{#if canChangeMode && !modeInfo.lockedBy}
								<a href={link('/devices/add?tab=tokens')}>{t('settings.enrollment_mode_link')}</a>
							{:else if !canChangeMode}
								<p class="mode-note">
									{tf('settings.joining.mode_needs', 'Changing it needs the permission {permission}.', {
										permission: t('permissions.perm_enrollment_manage')
									})}
								</p>
							{/if}
						</div>
					{/snippet}
				</SettingRow>
			</SettingsGroup>

			<SettingsGroup
				id="enrollment-settings-section"
				title={title('approvals')}
				description={t('settings.enrollment_desc')}
				consequence={t('settings.signin.enrollment_effect')}
			>
				{#snippet note()}
					<p class="group-line">
						{#if pendingCount > 0}<span id="enrollment-pending-hint"
								>{t('settings.enrollment_pending_count', { count: formatNumber(pendingCount) })}</span
							>{/if}
						<a href={link('/registrations')}>{t('settings.enrollment_open_requests')}</a>
					</p>
				{/snippet}
				<SettingRow
					id="enrollment-rich-approve"
					label={t('settings.enrollment_rich_approve')}
					help={t('settings.enrollment_rich_approve_hint')}
					checked={v.rich_approve}
					onchange={(on) => draft.set('rich_approve', on)}
					changed={draft.isChanged('rich_approve')}
					noEffect={v.join_mode === 'open'
						? tf(
								'settings.joining.approve_open',
								'Applies only to Mesh agents while the join mode is Open: RustDesk clients join without approval.'
							)
						: undefined}
				/>
				<SettingRow
					id="enrollment-tag-picker"
					label={t('settings.enrollment_tag_picker')}
					help={t('settings.enrollment_tag_picker_hint')}
					checked={v.tag_picker}
					onchange={(on) => draft.set('tag_picker', on)}
					changed={draft.isChanged('tag_picker')}
					noEffect={v.rich_approve
						? undefined
						: tf(
								'settings.joining.tags_needs_form',
								'Has no effect while the full approval form is off: Approve then asks for no tags.'
							)}
				/>
			</SettingsGroup>

			<SettingsGroup
				id="server-key-check-section"
				title={title('keycheck')}
				description={tf(
					'settings.server_key.note',
					"Whether devices need this server's key to connect, as on a RustDesk server."
				)}
				consequence={tf(
					'settings.server_key.effect',
					'Applies to the next connection. Sessions that are open stay.'
				)}
			>
				{#snippet note()}
					{#if keyCheck && !keyCheck.enforced}
						<Notice id="server-key-check-hint">
							<p class="key-hint">
								<span
									>{tf(
										'settings.server_key.off_hint',
										"Devices without this server's key can still connect."
									)}
									{#if keyCheck.counting_since}{tf(
											'settings.server_key.off_count',
											'Devices that connected without it since {since}: {count}.',
											{
												since: formatDateTime(keyCheck.counting_since),
												count: keyCheck.devices_without_key
											}
										)}{/if}</span
								>
								<Button size="sm" busy={turningOn} onclick={requireKey}
									>{tf('settings.server_key.turn_on', 'Require the key')}</Button
								>
							</p>
						</Notice>
					{/if}
				{/snippet}
				<SettingRow
					id="server-key-check"
					label={tf('settings.server_key.require_label', 'Require the server key')}
					help={tf(
						'settings.server_key.require_help',
						"Devices without this server's key can't connect. Devices set up with an invite link or under Add devices, Manual setup have the key."
					)}
					checked={v.key_check}
					onchange={(on) => draft.set('key_check', on)}
					changed={draft.isChanged('key_check')}
				/>
			</SettingsGroup>

			<SettingsGroup
				id="key-exchange-section"
				title={title('kx')}
				description={tf(
					'settings.key_exchange.note',
					"The oldest way of setting up a session's encryption that apps may still use. From version 1 on, each direction of a session has its own key."
				)}
				consequence={tf(
					'settings.key_exchange.effect',
					'Applies to the next connection. Sessions that are open stay.'
				)}
			>
				<SettingRow
					id="key-exchange-min"
					label={tf('settings.key_exchange.min_label', 'Oldest version allowed')}
					help={tf(
						'settings.key_exchange.min_help',
						'The browser and the NeoDesk apps refuse sessions with apps that know only older versions. The server turns such apps away on its encrypted connection, but not on one without encryption.'
					)}
					group
					changed={draft.isChanged('min_kx')}
				>
					{#snippet control(f)}
						<div id={f.id}>
							<ChoiceList
								name="key-exchange-min"
								labelledby={f.labelledby}
								describedby={f.describedby}
								bind:value={() => v.min_kx, (m) => draft.set('min_kx', m)}
								choices={kxVersions.map((n) => ({
									id: `key-exchange-v${n}`,
									value: String(n),
									title: kxName(n),
									description:
										n === 0
											? tf(
													'settings.key_exchange.v0_desc',
													'Also apps from before version 1, such as NeoDesk Desktop 1.6.0-rc.3 and RustDesk before 1.5.0.'
												)
											: n === 1
												? tf(
														'settings.key_exchange.v1_desc',
														'One key for each direction of a session. Current NeoDesk apps and RustDesk 1.5.0 and newer have it.'
													)
												: n === 2
													? tf(
															'settings.key_exchange.v2_desc',
															"Also protects recorded sessions from future quantum computers. Needs NeoDesk Desktop {desktop} or NeoDesk Companion {companion}, or newer. RustDesk doesn't have it.",
															{
																desktop: kx?.version_2_apps?.desktop ?? '',
																companion: kx?.version_2_apps?.companion ?? ''
															}
														)
													: ''
								}))}
							/>
						</div>
					{/snippet}
				</SettingRow>
				{#if Number(v.min_kx) >= 2}
					<p class="kx-line" id="key-exchange-back">
						{tf(
							'settings.key_exchange.v2_back',
							"Before you go back to an older server version, set this to version 1 and wait until your computers have checked in. Otherwise they refuse the older server's sessions."
						)}
					</p>
				{/if}
				{#if kx}
					<div class="kx-devices" id="key-exchange-devices">
						<p class="kx-line" id="key-exchange-shut-out">
							{tf(
								'settings.key_exchange.old_count',
								'Devices that last connected with a version older than {version}: {count}.',
								{ version: formatNumber(kxTarget), count: formatNumber(kxShutOut.length) }
							)}
						</p>
						{#if kxShutOut.length}
							<div class="table-scroll">
								<table class="data-table" aria-labelledby="key-exchange-shut-out">
									<thead>
										<tr>
											<th scope="col">{tf('settings.key_exchange.col_device', 'Device')}</th>
											<th scope="col">{tf('settings.key_exchange.col_app', 'App version')}</th>
											<th scope="col" class="is-num"
												>{tf('settings.key_exchange.col_version', 'Key exchange')}</th
											>
											<th scope="col">{tf('settings.key_exchange.col_seen', 'Last seen')}</th>
										</tr>
									</thead>
									<tbody>
										{#each kxShutOut as d (d.id)}
											<tr>
												<td
													><a href={link(`/devices?open=${encodeURIComponent(d.id)}`)}>{d.name || d.id}</a>
													{#if d.name}<span class="mono kx-id">{d.id}</span>{/if}</td
												>
												<td>{d.app_version || '–'}</td>
												<td class="is-num">{formatNumber(d.kx_version)}</td>
												<td>{formatDateTime(d.seen_at)}</td>
											</tr>
										{/each}
									</tbody>
								</table>
							</div>
						{/if}
						{#if kx.unseen_devices_count}
							<p class="kx-line" id="key-exchange-unseen">
								{tf(
									'settings.key_exchange.unseen_count',
									"Devices the server hasn't seen connect with a version yet: {count}. Older apps that only check in and never start a session through this server stay here, so check their app version before you raise the minimum.",
									{ count: formatNumber(kx.unseen_devices_count) }
								)}
							</p>
						{/if}
					</div>
				{/if}
			</SettingsGroup>

			<SettingsGroup
				id="device-scope-settings-panel"
				title={t('settings.device_scope_title')}
				description={t('settings.general.scope_note')}
				consequence={t('settings.general.scope_effect')}
			>
				<SettingRow
					id="device-scope"
					label={tf('settings.joining.scope_label', 'What people see without access')}
					help={tf(
						'settings.joining.scope_help',
						'Administrators always see every device. Access to folders, groups and devices is given on their pages.'
					)}
					group
					keyName="DEVICE_SCOPE_DEFAULT"
					{...sourceRow(draft, 'scope', sourceInfo(sources['device_scope.mode']))}
				>
					{#snippet control(f)}
						<div id={f.id}>
							<ChoiceList
								name="device_scope_mode"
								labelledby={f.labelledby}
								describedby={f.describedby}
								bind:value={() => v.scope, (s) => draft.set('scope', s)}
								choices={[
									{
										id: 'device-scope-open',
										value: 'open',
										title: t('settings.general.scope_open'),
										description: t('settings.general.scope_open_desc')
									},
									{
										id: 'device-scope-restricted',
										value: 'restricted',
										title: t('settings.general.scope_restricted'),
										description: t('settings.general.scope_restricted_desc')
									}
								]}
							/>
						</div>
						{#if v.scope === 'restricted'}<Notice
								tone="warning"
								id="device-scope-warning"
								message={t('settings.general.scope_restricted_warning')}
							/>{/if}
					{/snippet}
				</SettingRow>
				<SettingRow
					id="tickets-for-all"
					label={t('settings.general.tickets_for_all')}
					help={t('settings.general.tickets_for_all_help')}
					checked={v.tickets_for_all}
					onchange={(on) => draft.set('tickets_for_all', on)}
					changed={draft.isChanged('tickets_for_all')}
				/>
			</SettingsGroup>

			<SettingsGroup
				id="availability-history-settings-panel"
				title={t('settings.availability_history_title')}
				description={t('settings.general.availability_note')}
				consequence={t('settings.general.availability_effect')}
			>
				<SettingRow
					id="availability-history-enabled"
					label={t('settings.availability_history_enable')}
					help={t('settings.general.availability_enable_hint')}
					checked={v.availability_enabled}
					onchange={(on) => draft.set('availability_enabled', on)}
					controls="availability-retention-group"
					{...sourceRow(draft, 'availability_enabled', sourceInfo(sources['availability_history.enabled']))}
				/>
				<!-- How long to keep it counts only while it is recorded -->
				<ShowWhen id="availability-retention-group" class="setting-rows-when" when={v.availability_enabled}>
					<SettingRow
						id="availability-history-retention"
						label={t('settings.general.retention_label')}
						help={tf('settings.joining.retention_help', 'Older entries are deleted automatically.')}
						error={daysProblem}
						{...sourceRow(
							draft,
							'availability_days',
							sourceInfo(sources['availability_history.retention_days'])
						)}
					>
						{#snippet control(f)}
							<Input
								id={f.id}
								describedby={f.describedby}
								invalid={f.invalid}
								type="number"
								min="1"
								max="3650"
								width="short"
								value={v.availability_days}
								oninput={(e) => {
									const raw = (e.currentTarget as HTMLInputElement).value;
									draft.set('availability_days', raw === '' ? null : Number(raw));
								}}
							/>
						{/snippet}
					</SettingRow>
				</ShowWhen>
			</SettingsGroup>
		{/if}
	</SettingsBody>
{/if}

<style>
	.mode-now,
	.mode-note {
		margin: 0;
	}
	.mode-note {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	/* Rows that show for one choice sit in the list like the others */
	:global(.show-when.setting-rows-when) {
		gap: 0;
		margin-bottom: 0;
	}
	.key-hint {
		margin: 0;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2) var(--space-3);
	}
	.group-line {
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-3);
	}
	/* Under the key exchange choice: who the chosen minimum shuts out */
	.kx-devices {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		padding: var(--space-4) var(--row-pad-x) 0;
	}
	.kx-line {
		margin: 0;
		max-width: var(--measure);
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.kx-id {
		display: block;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.table-scroll {
		max-width: var(--measure);
		overflow-x: auto;
	}
	.data-table {
		width: 100%;
		border-collapse: collapse;
	}
	.data-table th,
	.data-table td {
		padding: var(--row-pad-y) var(--row-pad-x);
		border-bottom: 1px solid var(--rule);
		text-align: start;
	}
	.data-table th {
		color: var(--text-muted);
		font-weight: var(--strong);
		font-size: var(--text-sm);
	}
	.data-table .is-num {
		text-align: end;
		font-variant-numeric: tabular-nums;
	}
</style>
