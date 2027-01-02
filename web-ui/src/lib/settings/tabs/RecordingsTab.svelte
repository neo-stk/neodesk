<!--
  Settings › Recordings: the rules (recording.manage) and the storage
  (server.config) of the recordings kept on the server.

  Rules: off, on request or always, for the whole server, an organization,
  a device group or a device (GET/PUT/DELETE /api/recordings/rules). A
  device's rule wins over its groups' (the strictest group wins), then its
  organization's, then the server's. The server and organizations also
  set the retention in days (0 keeps recordings until someone deletes
  them). Each rule also sets the watermark (on, off or the wider rule's),
  resolved the same way, where on wins over off among groups. Each rule
  saves on its own.

  Storage: a folder beside the database or an S3-compatible bucket,
  encryption with the recordings key, the size cap and its warning, the
  usage and a check of the storage. One draft with one save bar.
-->
<script lang="ts">
	import { listDeviceGroups, type DeviceGroup } from '#lib/api/devices.ts';
	import { listOrgs, type Organization } from '#lib/api/orgs.ts';
	import {
		checkStorage,
		deleteRule,
		getStorage,
		listRules,
		saveRule,
		saveStorage,
		type RuleInput,
		type RuleRow,
		type WatermarkSetting,
		type StorageChange,
		type StorageSettings,
		type Usage
	} from '#lib/api/recordings.ts';
	import { formatBytes, formatPercent } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { modeLabel, scopeLabel, watermarkLabel } from '#lib/recordings/words.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import IconButton from '#lib/ui/IconButton.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Meter from '#lib/ui/Meter.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import ChangesBar from '#lib/ui/settings/ChangesBar.svelte';
	import SettingRow from '#lib/ui/settings/SettingRow.svelte';
	import SettingsBody from '#lib/ui/settings/SettingsBody.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import { SettingsDraft, saveAndConfirm } from '#lib/ui/settings/draft.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import { DOCS_URL } from '#lib/util/links.ts';
	import { errorText } from '#lib/util/error-text.ts';
	import { wholeInRange } from '#lib/util/numbers.ts';

	const canManage = can('recording.manage');
	const canConfig = can('server.config');
	const errText = (err: unknown) => errorText(err, t('errors.server_error'));

	/* ── Rules ── */

	let rules = $state.raw<RuleRow[]>([]);
	let defaultMode = $state('on_request');
	let defaultDays = $state(90);
	let rulesError = $state('');
	let rulesLoaded = $state(false);
	let orgs = $state.raw<Organization[]>([]);
	let groups = $state.raw<DeviceGroup[]>([]);
	/** Why the organizations or the device groups can't be picked */
	let placeErrors = $state.raw({ org: '', group: '' });

	let newScope = $state<RuleInput['scope']>('org');
	const placeError = $derived(newScope === 'org' || newScope === 'group' ? placeErrors[newScope] : '');
	let newId = $state('');
	let newMode = $state<string>('always');
	let newWatermark = $state<WatermarkSetting>('');
	let newDays = $state('');
	let ruleBusy = $state(false);

	async function loadRules() {
		try {
			const out = await listRules();
			rules = out.rules;
			defaultMode = out.default_mode || 'on_request';
			defaultDays = out.default_retention_days;
			rulesError = '';
		} catch (err) {
			rulesError = errText(err);
		} finally {
			rulesLoaded = true;
		}
	}

	$effect(() => {
		if (!canManage) return;
		void loadRules();
		void loadPlaces();
	});

	async function loadPlaces() {
		const [o, g] = await Promise.allSettled([listOrgs(), listDeviceGroups()]);
		if (o.status === 'fulfilled') orgs = o.value;
		if (g.status === 'fulfilled') groups = g.value;
		const why = (x: PromiseSettledResult<unknown>) => (x.status === 'rejected' ? errText(x.reason) : '');
		placeErrors = { org: why(o), group: why(g) };
	}

	function targetName(r: Pick<RuleRow, 'scope' | 'scope_id'>): string {
		if (r.scope === 'server') return scopeLabel('server');
		if (r.scope === 'org') return orgs.find((o) => o.id === r.scope_id)?.name || r.scope_id;
		if (r.scope === 'group') return groups.find((g) => g.guid === r.scope_id)?.name || r.scope_id;
		return r.scope_id;
	}

	async function addRule() {
		if (ruleBusy) return;
		const days = newDays.trim() === '' ? null : Number(newDays);
		if (days !== null && (!Number.isInteger(days) || days < 0)) {
			toast.error(tf('recordings.days_invalid', 'Enter the days as a whole number, 0 or more.'));
			return;
		}
		ruleBusy = true;
		try {
			const out = await saveRule({
				scope: newScope,
				scope_id: newScope === 'server' ? '' : newId.trim(),
				mode: newMode as RuleInput['mode'],
				watermark: newWatermark,
				retention_days: newScope === 'server' || newScope === 'org' ? days : null
			});
			rules = out.rules;
			newId = '';
			newDays = '';
			newWatermark = '';
			toast.success(
				tf('recordings.rule_saved', 'The rule is saved. It applies to sessions that start from now on.')
			);
		} catch (err) {
			toast.error(errText(err));
		} finally {
			ruleBusy = false;
		}
	}

	async function removeRule(r: RuleRow) {
		try {
			const out = await deleteRule(r.scope as RuleInput['scope'], r.scope_id);
			rules = out.rules;
			toast.success(tf('recordings.rule_removed', 'The rule is removed; the wider rule applies.'));
		} catch (err) {
			toast.error(errText(err));
		}
	}

	const scopeOptions = $derived([
		{ value: 'server' as const, label: scopeLabel('server') },
		{ value: 'org' as const, label: scopeLabel('org') },
		{ value: 'group' as const, label: scopeLabel('group') },
		{ value: 'device' as const, label: scopeLabel('device') }
	]);
	const modeOptions = $derived([
		{ value: 'off', label: modeLabel('off') },
		{ value: 'on_request', label: modeLabel('on_request') },
		{ value: 'always', label: modeLabel('always') },
		{ value: '', label: modeLabel('') }
	]);
	const watermarkOptions = $derived([
		{ value: '' as const, label: watermarkLabel('') },
		{ value: 'on' as const, label: watermarkLabel('on') },
		{ value: 'off' as const, label: watermarkLabel('off') }
	]);
	/** A rule that sets nothing would only remove the one there */
	const ruleEmpty = $derived(
		newMode === '' &&
			newWatermark === '' &&
			(newDays.trim() === '' || (newScope !== 'server' && newScope !== 'org'))
	);
	const idOptions = $derived<{ value: string; label: string }[]>(
		newScope === 'org'
			? orgs.map((o) => ({ value: String(o.id), label: String(o.name || o.id) }))
			: newScope === 'group'
				? groups.map((g) => ({ value: String(g.guid ?? ''), label: String(g.name || g.guid || '') }))
				: []
	);

	/* ── Storage ── */

	interface Values {
		storage: string;
		folder: string;
		endpoint: string;
		region: string;
		bucket: string;
		prefix: string;
		pathStyle: boolean;
		accessKey: string;
		secret: string;
		encrypt: boolean;
		capGb: string;
		warn: string;
		[key: string]: unknown;
	}
	const onOff = (v: unknown) => (v ? t('settings.side.on') : t('settings.side.off'));
	const draft = new SettingsDraft<Values>(
		{
			storage: 'folder',
			folder: '',
			endpoint: '',
			region: '',
			bucket: '',
			prefix: '',
			pathStyle: true,
			accessKey: '',
			secret: '',
			encrypt: true,
			capGb: '0',
			warn: '90'
		},
		{
			storage: { label: tf('recordings.storage', 'Where recordings are kept') },
			folder: { label: tf('recordings.folder', 'Folder') },
			endpoint: { label: tf('recordings.s3_endpoint', 'S3 address') },
			region: { label: tf('recordings.s3_region', 'Region') },
			bucket: { label: tf('recordings.s3_bucket', 'Bucket') },
			prefix: { label: tf('recordings.s3_prefix', 'Prefix') },
			pathStyle: { label: tf('recordings.s3_path_style', 'Bucket in the path'), format: onOff },
			accessKey: { label: tf('recordings.s3_access_key', 'Access key') },
			secret: { label: tf('recordings.s3_secret', 'Secret key'), format: () => '••••' },
			encrypt: { label: tf('recordings.encrypt', 'Encrypt recordings'), format: onOff },
			capGb: { label: tf('recordings.cap', 'Size cap') },
			warn: { label: tf('recordings.warn', 'Warn at') }
		}
	);
	$effect(() => draft.track());
	const v = $derived(draft.values);

	let settings = $state.raw<StorageSettings | null>(null);
	let usage = $state.raw<Usage | null>(null);
	let storageError = $state('');
	let checking = $state(false);
	let checkLine = $state('');

	// a cap typed in GB is decimal: 10 GB is 10,000,000,000 bytes
	const GB = 1_000_000_000;

	function fill(out: { settings: StorageSettings; usage: Usage }) {
		settings = out.settings;
		usage = out.usage;
		const s = out.settings;
		draft.load({
			storage: s.storage || 'folder',
			folder: s.folder,
			endpoint: s.s3.endpoint ?? '',
			region: s.s3.region ?? '',
			bucket: s.s3.bucket ?? '',
			prefix: s.s3.prefix ?? '',
			pathStyle: s.s3.path_style ?? true,
			accessKey: s.s3.access_key ?? '',
			secret: '',
			encrypt: s.encrypt,
			capGb: s.cap_bytes ? String(Math.round((s.cap_bytes / GB) * 100) / 100) : '0',
			warn: String(s.warn_percent || 90)
		});
	}

	async function loadStorage() {
		try {
			fill(await getStorage());
			storageError = '';
		} catch (err) {
			storageError = errText(err);
		}
	}

	$effect(() => {
		if (canConfig) void loadStorage();
	});

	const capProblem = $derived(
		Number.isFinite(Number(v.capGb)) && Number(v.capGb) >= 0
			? ''
			: tf('recordings.cap_invalid', 'Enter 0 or a larger number.')
	);
	const warnProblem = $derived(
		wholeInRange(v.warn, 1, 99) === null
			? tf('recordings.warn_invalid', 'Enter a whole number from 1 to 99.')
			: ''
	);

	async function save() {
		const values = $state.snapshot(draft.values) as Values;
		const cap = Number(values.capGb);
		const warn = Number(values.warn);
		if (capProblem || warnProblem) {
			draft.error = tf(
				'settings_ui.fix_marked',
				'Some values are not right yet. They are marked on the page.'
			);
			document.getElementById(capProblem ? 'rec-cap-control' : 'rec-warn-control')?.focus();
			return;
		}
		const body: StorageChange = {};
		if (draft.isChanged('storage')) body.storage = values.storage as 'folder' | 's3';
		if (draft.isChanged('folder')) body.folder = values.folder.trim();
		if (['endpoint', 'region', 'bucket', 'prefix', 'pathStyle', 'accessKey'].some((k) => draft.isChanged(k)))
			body.s3 = {
				endpoint: values.endpoint.trim(),
				region: values.region.trim(),
				bucket: values.bucket.trim(),
				prefix: values.prefix.trim(),
				path_style: values.pathStyle,
				access_key: values.accessKey.trim()
			};
		if (values.secret) body.s3_secret = values.secret;
		if (draft.isChanged('encrypt')) body.encrypt = values.encrypt;
		if (draft.isChanged('capGb')) body.cap_bytes = Math.round(cap * GB);
		if (draft.isChanged('warn')) body.warn_percent = warn;
		await saveAndConfirm(draft, async () => fill(await saveStorage(body)));
	}

	async function check() {
		checking = true;
		checkLine = '';
		try {
			const out = await checkStorage();
			checkLine = out.ok
				? tf('recordings.check_ok', 'The storage takes recordings.')
				: tf('recordings.check_failed', 'The storage does not take recordings: {error}', {
						error: out.error
					});
		} catch (err) {
			checkLine = errText(err);
		} finally {
			checking = false;
		}
	}

	const sections = $derived([
		...(canManage
			? [{ id: 'rec-rules-section', label: tf('recordings.rules_title', 'Who is recorded') }]
			: []),
		...(canConfig ? [{ id: 'rec-storage-section', label: tf('recordings.storage_title', 'Storage') }] : [])
	]);
</script>

{#snippet bar()}{#if canConfig}<ChangesBar {draft} onsave={save} />{/if}{/snippet}

{#if !canManage && !canConfig}
	<States message={t('settings.page.admin_only')} />
{:else}
	<SettingsBody {sections} {bar}>
		{#if canManage}
			<SettingsGroup
				id="rec-rules-section"
				title={tf('recordings.rules_title', 'Who is recorded')}
				description={tf(
					'recordings.rules_desc',
					'On request: the person who connects may record. Always: sessions in the browser and screen sessions from the app are recorded, and a session does not start when its recording cannot.'
				)}
				consequence={tf('recordings.rules_effect', 'Applies to sessions that start from now on.')}
			>
				{#snippet note()}
					<p class="rules-docs">
						<a
							href={`${DOCS_URL}/console/settings/recordings#who-is-recorded`}
							target="_blank"
							rel="noopener noreferrer">{tf('recordings.rules_docs', 'How recording rules work')}</a
						>
					</p>
				{/snippet}
				<SettingRow
					id="rec-rules-list"
					label={tf('recordings.rules_list', 'Rules')}
					help={tf('recordings.rules_default', 'Without a rule: {mode}, kept {days} days.', {
						mode: modeLabel(defaultMode),
						days: defaultDays
					})}
					group
				>
					{#snippet control(f)}
						<div id={f.id} role="group" aria-labelledby={f.labelledby}>
							{#if rulesError}
								<States kind="error" message={rulesError} onretry={() => void loadRules()} />
							{:else if !rulesLoaded}
								<States kind="loading" />
							{:else if !rules.length}
								<p class="muted">{tf('recordings.no_rules', 'No rules yet.')}</p>
							{:else}
								<ul class="rules">
									{#each rules as r (r.scope + ':' + r.scope_id)}
										<li class="rule">
											<span class="rule-target"
												><span class="rule-scope">{scopeLabel(r.scope)}</span>
												{#if r.scope !== 'server'}<span>{targetName(r)}</span>{/if}</span
											>
											<span class="rule-mode"
												>{modeLabel(r.mode)}{#if r.watermark}<span class="rule-watermark"
														>{watermarkLabel(r.watermark)}</span
													>{/if}</span
											>
											<span class="rule-days"
												>{r.retention_days === null
													? ''
													: r.retention_days === 0
														? tf('recordings.keep_forever', 'Kept until deleted')
														: tf('recordings.keep_days', 'Kept {days} days', {
																days: r.retention_days
															})}</span
											>
											<IconButton
												icon={ICONS.delete}
												label={tf('recordings.remove_rule', 'Remove the rule for {target}', {
													target: targetName(r)
												})}
												onclick={() => void removeRule(r)}
											/>
										</li>
									{/each}
								</ul>
							{/if}
						</div>
					{/snippet}
				</SettingRow>
				<SettingRow
					id="rec-rule-add"
					label={tf('recordings.add_rule', 'Add or change a rule')}
					help={tf(
						'recordings.watermark_help',
						"With the watermark on, NeoDesk Viewer in the browser shows the person's name, the time and the device ID over the picture."
					)}
					group
				>
					{#snippet control(f)}
						<div id={f.id} class="rule-form" role="group" aria-labelledby={f.labelledby}>
							<Select
								small
								aria-label={tf('recordings.rule_scope', 'For')}
								options={scopeOptions}
								bind:value={() => newScope, (s) => ((newScope = s ?? 'org'), (newId = ''))}
							/>
							{#if newScope === 'org' || newScope === 'group'}
								<Select
									small
									aria-label={scopeLabel(newScope)}
									options={[{ value: '', label: tf('recordings.pick', 'Choose…') }, ...idOptions]}
									bind:value={() => newId, (s) => (newId = s ?? '')}
								/>
							{:else if newScope === 'device'}
								<Input
									small
									class="mono"
									aria-label={tf('recordings.device_id', 'Device ID')}
									placeholder={tf('recordings.device_id', 'Device ID')}
									value={newId}
									oninput={(e) => (newId = (e.currentTarget as HTMLInputElement).value)}
								/>
							{/if}
							<Select
								small
								aria-label={tf('recordings.rule_mode', 'Recording')}
								options={modeOptions}
								bind:value={() => newMode, (s) => (newMode = s ?? 'always')}
							/>
							<Select
								small
								aria-label={tf('recordings.watermark', 'Watermark')}
								options={watermarkOptions}
								bind:value={() => newWatermark, (s) => (newWatermark = s ?? '')}
							/>
							{#if newScope === 'server' || newScope === 'org'}
								<Input
									small
									type="number"
									min="0"
									aria-label={tf('recordings.retention', 'Keep for (days)')}
									placeholder={tf('recordings.retention', 'Keep for (days)')}
									value={newDays}
									oninput={(e) => (newDays = (e.currentTarget as HTMLInputElement).value)}
								/>
							{/if}
							<Button
								size="sm"
								busy={ruleBusy}
								disabled={(newScope !== 'server' && !newId.trim()) || ruleEmpty}
								onclick={() => void addRule()}>{tf('recordings.save_rule', 'Save rule')}</Button
							>
						</div>
						{#if placeError}
							<States kind="error" message={placeError} onretry={() => void loadPlaces()} />
						{/if}
					{/snippet}
				</SettingRow>
			</SettingsGroup>
		{/if}

		{#if canConfig}
			<SettingsGroup
				id="rec-storage-section"
				title={tf('recordings.storage_title', 'Storage')}
				description={tf(
					'recordings.storage_desc',
					'New recordings go here; recordings that exist stay where they were written. Backups leave recordings and the recordings key out.'
				)}
			>
				{#snippet note()}
					{#if usage?.full}
						<Notice
							tone="danger"
							message={tf(
								'recordings.full_notice',
								'The recording storage is full. New recordings are refused, and sessions that must be recorded do not start.'
							)}
						/>
					{:else if usage?.warning}
						<Notice
							tone="warning"
							message={tf('recordings.warning_notice', 'The recording storage is {percent} full.', {
								percent: formatPercent(usage.percent)
							})}
						/>
					{/if}
					{#if usage && usage.storage_ok === false}
						<Notice
							tone="danger"
							message={tf('recordings.check_failed', 'The storage does not take recordings: {error}', {
								error: usage.storage_error
							})}
						/>
					{/if}
				{/snippet}
				{#if storageError && !settings}
					<States kind="error" message={storageError} onretry={() => void loadStorage()} />
				{:else if !settings}
					<States kind="loading" />
				{:else}
					<SettingRow
						id="rec-usage"
						label={tf('recordings.usage', 'In use')}
						help={tf('recordings.usage_line', '{count} recordings, {size}', {
							count: usage?.count ?? 0,
							size: formatBytes(usage?.bytes ?? 0)
						})}
					>
						{#snippet control()}
							{#if usage && usage.cap_bytes > 0}
								<Meter
									value={usage.bytes}
									max={usage.cap_bytes}
									text={formatPercent(usage.percent)}
									high={usage.warn_percent}
									full={100}
								/>
							{/if}
						{/snippet}
					</SettingRow>
					{#each usage?.full_for ?? [] as computer (computer.device_id)}
						<SettingRow
							id="rec-usage-{computer.device_id}"
							label={computer.device_name || computer.device_id}
							help={tf('recordings.usage_line', '{count} recordings, {size}', {
								count: computer.count,
								size: formatBytes(computer.bytes)
							})}
						>
							{#snippet control()}
								<Status
									tone="danger"
									label={tf('recordings.full_short', 'Full: new recordings are refused')}
								/>
							{/snippet}
						</SettingRow>
					{/each}
					<SettingRow
						id="rec-storage-kind"
						label={tf('recordings.storage', 'Where recordings are kept')}
						group
						changed={draft.isChanged('storage')}
					>
						{#snippet control(f)}
							<Select
								id={f.id}
								describedby={f.describedby}
								options={[
									{ value: 'folder', label: tf('recordings.storage_folder', 'A folder on this server') },
									{ value: 's3', label: tf('recordings.storage_s3', 'S3-compatible storage') }
								]}
								bind:value={() => v.storage, (s) => draft.set('storage', s ?? 'folder')}
							/>
						{/snippet}
					</SettingRow>
					{#if v.storage === 'folder'}
						<SettingRow
							id="rec-folder"
							label={tf('recordings.folder', 'Folder')}
							help={tf('recordings.folder_help', 'An absolute path. Empty: {folder}', {
								folder: settings.default_folder
							})}
							changed={draft.isChanged('folder')}
						>
							{#snippet control(f)}
								<Input
									id={f.id}
									describedby={f.describedby}
									class="mono"
									spellcheck={false}
									placeholder={settings?.default_folder}
									value={v.folder}
									oninput={(e) => draft.set('folder', (e.currentTarget as HTMLInputElement).value)}
								/>
							{/snippet}
						</SettingRow>
					{:else}
						<div id="rec-s3">
							<SettingRow
								id="rec-s3-endpoint"
								label={tf('recordings.s3_endpoint', 'S3 address')}
								help={tf(
									'recordings.s3_endpoint_help',
									'With http:// or https://, for example https://s3.eu-central-1.amazonaws.com or http://minio:9000'
								)}
								changed={draft.isChanged('endpoint')}
							>
								{#snippet control(f)}<Input
										id={f.id}
										describedby={f.describedby}
										class="mono"
										spellcheck={false}
										value={v.endpoint}
										oninput={(e) => draft.set('endpoint', (e.currentTarget as HTMLInputElement).value)}
									/>{/snippet}
							</SettingRow>
							<SettingRow
								id="rec-s3-region"
								label={tf('recordings.s3_region', 'Region')}
								help={tf('recordings.s3_region_help', 'Empty: us-east-1')}
								changed={draft.isChanged('region')}
							>
								{#snippet control(f)}<Input
										id={f.id}
										describedby={f.describedby}
										class="mono"
										spellcheck={false}
										value={v.region}
										oninput={(e) => draft.set('region', (e.currentTarget as HTMLInputElement).value)}
									/>{/snippet}
							</SettingRow>
							<SettingRow
								id="rec-s3-bucket"
								label={tf('recordings.s3_bucket', 'Bucket')}
								changed={draft.isChanged('bucket')}
							>
								{#snippet control(f)}<Input
										id={f.id}
										describedby={f.describedby}
										class="mono"
										spellcheck={false}
										value={v.bucket}
										oninput={(e) => draft.set('bucket', (e.currentTarget as HTMLInputElement).value)}
									/>{/snippet}
							</SettingRow>
							<SettingRow
								id="rec-s3-prefix"
								label={tf('recordings.s3_prefix', 'Prefix')}
								help={tf('recordings.s3_prefix_help', 'A folder in the bucket, empty for none')}
								changed={draft.isChanged('prefix')}
							>
								{#snippet control(f)}<Input
										id={f.id}
										describedby={f.describedby}
										class="mono"
										spellcheck={false}
										value={v.prefix}
										oninput={(e) => draft.set('prefix', (e.currentTarget as HTMLInputElement).value)}
									/>{/snippet}
							</SettingRow>
							<SettingRow
								id="rec-s3-path-style"
								label={tf('recordings.s3_path_style', 'Bucket in the path')}
								help={tf(
									'recordings.s3_path_style_help',
									'On for MinIO and most other services; off for AWS, which puts the bucket in the host name.'
								)}
								checked={v.pathStyle}
								onchange={(on) => draft.set('pathStyle', on)}
								changed={draft.isChanged('pathStyle')}
							/>
							<SettingRow
								id="rec-s3-access-key"
								label={tf('recordings.s3_access_key', 'Access key')}
								changed={draft.isChanged('accessKey')}
							>
								{#snippet control(f)}<Input
										id={f.id}
										describedby={f.describedby}
										class="mono"
										spellcheck={false}
										autocomplete="off"
										value={v.accessKey}
										oninput={(e) => draft.set('accessKey', (e.currentTarget as HTMLInputElement).value)}
									/>{/snippet}
							</SettingRow>
							<SettingRow
								id="rec-s3-secret"
								label={tf('recordings.s3_secret', 'Secret key')}
								help={settings.s3_secret_set
									? tf('recordings.s3_secret_set', 'Saved. Leave empty to keep it.')
									: tf('recordings.s3_secret_help', 'Stored encrypted with the recordings key.')}
								changed={draft.isChanged('secret')}
							>
								{#snippet control(f)}<Input
										id={f.id}
										describedby={f.describedby}
										type="password"
										autocomplete="new-password"
										value={v.secret}
										oninput={(e) => draft.set('secret', (e.currentTarget as HTMLInputElement).value)}
									/>{/snippet}
							</SettingRow>
						</div>
					{/if}
					<SettingRow
						id="rec-encrypt"
						label={tf('recordings.encrypt', 'Encrypt recordings')}
						help={tf(
							'recordings.encrypt_help',
							'Each piece is encrypted with the recordings key in {file} (key {id}). Another server needs this file to play them; it is not in backups.',
							{ file: settings.key_file, id: settings.key_id || '-' }
						)}
						checked={v.encrypt}
						onchange={(on) => draft.set('encrypt', on)}
						changed={draft.isChanged('encrypt')}
					/>
					<SettingRow
						id="rec-cap"
						label={tf('recordings.cap', 'Size cap')}
						help={tf('recordings.cap_help', 'In GB; 0 for none. At the cap new recordings are refused.')}
						changed={draft.isChanged('capGb')}
						error={capProblem}
					>
						{#snippet control(f)}
							<Input
								id={f.id}
								describedby={f.describedby}
								invalid={f.invalid}
								width="short"
								type="number"
								min="0"
								step="0.1"
								value={v.capGb}
								oninput={(e) => draft.set('capGb', (e.currentTarget as HTMLInputElement).value)}
							/>
						{/snippet}
					</SettingRow>
					<SettingRow
						id="rec-warn"
						label={tf('recordings.warn', 'Warn at')}
						help={tf(
							'recordings.warn_help',
							'Percent of the cap at which the console warns: here, under Sessions, Recordings and under Settings, Server, Status.'
						)}
						changed={draft.isChanged('warn')}
						error={warnProblem}
					>
						{#snippet control(f)}
							<Input
								id={f.id}
								describedby={f.describedby}
								invalid={f.invalid}
								width="short"
								type="number"
								min="1"
								max="99"
								value={v.warn}
								oninput={(e) => draft.set('warn', (e.currentTarget as HTMLInputElement).value)}
							/>
						{/snippet}
					</SettingRow>
					<SettingRow
						id="rec-check"
						label={tf('recordings.check', 'Check the storage')}
						help={tf(
							'recordings.check_help',
							'Writes, reads and removes a small file with the saved settings.'
						)}
					>
						{#snippet control()}
							<div class="check">
								<Button size="sm" busy={checking} onclick={() => void check()}
									>{tf('recordings.check_now', 'Check now')}</Button
								>
								{#if checkLine}<span role="status">{checkLine}</span>{/if}
							</div>
						{/snippet}
					</SettingRow>
				{/if}
			</SettingsGroup>
		{/if}
	</SettingsBody>
{/if}

<style>
	.rules-docs {
		margin: 0;
		font-size: var(--text-sm);
	}
	.rules {
		list-style: none;
		margin: 0;
		padding: 0;
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
	}
	.rule {
		display: grid;
		grid-template-columns: minmax(0, 2fr) minmax(0, 1fr) minmax(0, 1fr) auto;
		align-items: center;
		gap: var(--space-2);
	}
	.rule-target {
		display: flex;
		flex-direction: column;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.rule-mode {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}
	.rule-scope,
	.rule-watermark,
	.rule-days,
	.muted {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.rule-form,
	.check {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
</style>
