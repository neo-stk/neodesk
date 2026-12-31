<!--
  One device's USB and drive rules, in a wide sheet: the device's facts,
  then each kind of rule under its own heading (USB drives, optical
  drives, monitors, disks, usage limits), so every kind is one scroll
  away. Where the sheet is wide enough each field is one line, name and
  help left, the control right. A limit left empty is no limit (said
  beside the field, never as a 0 to type); lists are one entry per row. One Save sends every kind that changed, each to its own
  endpoint, and names the ones that failed; closing with unsaved changes
  asks first.

  Each kind says on which systems the apps follow it, and for a device
  what the device last reported on it, with the reason it gave (a rule
  its system can't follow, or one it refuses so nobody is locked out).

  The rules shown are the ones the device follows: its own, else the
  server's default, and each kind that comes from the default says so. A
  kind with the device's own rule can be handed back to the default.
  Without any, the fields show the defaults, which allow everything.

  Without a device the sheet edits the server's default rules instead: the
  same fields, saved together in one call that replaces the default.
-->
<script lang="ts">
	import { formatNumber, formatPercent } from '#lib/i18n/format.ts';
	import { untrack } from 'svelte';
	import {
		getDefaultRules,
		getDeviceRules,
		saveDefaultRules,
		saveDeviceRules,
		useDefaultRule,
		type RcDevice,
		type RulesRead
	} from '#lib/api/resourceControl.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { canWrite } from '#lib/state/session.svelte.ts';
	import {
		changedCategories,
		defaultRulesBody,
		isOnline,
		RC_CATEGORIES,
		rcBody,
		rcValuesFrom,
		RULE_STATES,
		type RcCategory,
		type RcValues
	} from '#lib/rules/resourceControl.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Facts from '#lib/ui/Facts.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Platform from '#lib/devices/Platform.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import ShowWhen from '#lib/ui/ShowWhen.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import ListEditor from '#lib/ui/settings/ListEditor.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';

	/** device null: the server's default rules */
	let { device, onclose }: { device: RcDevice | null; onclose: () => void } = $props();

	const uid = $props.id();
	const name = $derived(device ? device.hostname || device.id : '');
	/** Saving rules needs Resource control at write; at read the sheet only shows them */
	const canEdit = $derived(canWrite('server.config'));

	let values = $state<RcValues>(rcValuesFrom(null));
	let loaded = $state.raw<RcValues>(rcValuesFrom(null));
	let phase = $state<'loading' | 'none' | 'ready' | 'error'>('loading');
	let loadError = $state('');
	/** The stored rules as read (the default's kinds decide what its save sends) */
	let stored = $state.raw<Record<string, unknown> | null>(null);
	/** Per kind of a device's rules: "default" when the default's rule applies */
	let sources = $state.raw<Record<string, string>>({});
	/** Per kind: what the device last reported on the rules it follows now */
	let reports = $state.raw<RulesRead['reports']>({});
	const reportText = (c: RcCategory) => {
		const rep = reports[c];
		if (!rep) return '';
		const state = RULE_STATES.includes(rep.state) ? rep.state : 'noncompliant';
		const said = t('resource_control.device_report', { state: t(`resource_control.rule_state_${state}`) });
		return rep.detail ? `${said} ${rep.detail}` : said;
	};

	function take(read: RulesRead) {
		const v = rcValuesFrom(read.rules);
		values = v;
		loaded = $state.snapshot(v) as RcValues;
		stored = read.rules;
		sources = read.sources;
		reports = read.reports;
		phase = read.rules ? 'ready' : 'none';
	}

	$effect(() => {
		const id = device?.id ?? null;
		const ctrl = new AbortController();
		untrack(() => {
			phase = 'loading';
			(id === null ? getDefaultRules(ctrl.signal) : getDeviceRules(id, ctrl.signal)).then(
				take,
				(err: unknown) => {
					if (err instanceof DOMException && err.name === 'AbortError') return;
					loadError = err instanceof Error ? err.message : '';
					phase = 'error';
				}
			);
		});
		return () => ctrl.abort();
	});

	const changed = $derived(changedCategories(values, loaded));
	let saving = $state(false);
	let status = $state('');
	let statusTone = $state<'neutral' | 'ok' | 'error'>('neutral');

	async function save(e?: SubmitEvent) {
		e?.preventDefault();
		if (saving || !canEdit) return;
		const cats = changed;
		if (!cats.length) {
			status = t('policies.no_changes');
			statusTone = 'neutral';
			return;
		}
		saving = true;
		status = t('ui_form.saving');
		statusTone = 'neutral';
		const snapshot = $state.snapshot(values) as RcValues;
		if (!device) {
			try {
				take(await saveDefaultRules(defaultRulesBody(snapshot, stored, cats)));
				status = t('ui_form.saved');
				statusTone = 'ok';
			} catch (err) {
				status = t('resource_control.save_failed', { error: err instanceof Error ? err.message : '' });
				statusTone = 'error';
			} finally {
				saving = false;
			}
			return;
		}
		const targetId = device.id;
		const next = $state.snapshot(loaded) as RcValues;
		const nextSources = { ...sources };
		const failed: { cat: RcCategory; msg: string }[] = [];
		for (const c of cats) {
			try {
				await saveDeviceRules(targetId, c, rcBody(c, snapshot));
				(next as Record<RcCategory, unknown>)[c] = snapshot[c];
				nextSources[c] = 'device';
			} catch (err) {
				const msg = t('resource_control.save_failed', { error: err instanceof Error ? err.message : '' });
				failed.push({ cat: c, msg });
			}
		}
		if (failed.length < cats.length) {
			try {
				const read = await getDeviceRules(targetId);
				if (device?.id !== targetId) {
					saving = false;
					return;
				}
				const fresh = rcValuesFrom(read.rules);
				const failedCats = new Set(failed.map((f) => f.cat));
				for (const c of RC_CATEGORIES) {
					if (!failedCats.has(c)) {
						(values as Record<RcCategory, unknown>)[c] = fresh[c];
						(next as Record<RcCategory, unknown>)[c] = structuredClone(fresh[c]);
					}
				}
				stored = read.rules;
				sources = read.sources;
				reports = read.reports;
				phase = read.rules ? 'ready' : 'none';
			} catch {
				sources = nextSources;
			}
		} else {
			sources = nextSources;
		}
		loaded = next;
		saving = false;
		if (!failed.length) {
			status = t('ui_form.saved');
			statusTone = 'ok';
		} else {
			const names = failed.map((f) => t(`resource_control.cat_${f.cat}`)).join(', ');
			const reasons = [...new Set(failed.map((f) => f.msg))].join(' ');
			status = `${reasons} ${t('policies.save_failed_groups', { groups: names })}`;
			statusTone = 'error';
		}
	}

	/** Drops the device's own rule of a kind; the kind then shows the default's */
	let handing = $state<RcCategory | null>(null);
	async function useDefault(c: RcCategory) {
		if (!device || handing || saving || !canEdit) return;
		handing = c;
		status = t('ui_form.saving');
		statusTone = 'neutral';
		try {
			const read = await useDefaultRule(device.id, c);
			const v = rcValuesFrom(read.rules);
			values[c] = v[c] as never;
			loaded = { ...loaded, [c]: $state.snapshot(v[c]) };
			stored = read.rules;
			sources = read.sources;
			reports = read.reports;
			status = t('ui_form.saved');
			statusTone = 'ok';
		} catch (err) {
			status = t('resource_control.save_failed', { error: err instanceof Error ? err.message : '' });
			statusTone = 'error';
		} finally {
			handing = null;
		}
	}

	async function beforeclose(): Promise<boolean> {
		if (!changed.length) return true;
		return confirm({
			title: t('resource_control.discard_title'),
			message: t(device ? 'resource_control.discard_message' : 'resource_control.default_discard_message'),
			confirmLabel: t('resource_control.discard_confirm'),
			danger: true
		});
	}

	const facts = $derived([
		{ label: t('resource_control.fact_id'), value: idFact },
		{ label: t('resource_control.col_platform'), value: platformFact },
		{ label: t('resource_control.col_status'), value: statusFact }
	]);
	const usbPolicyOptions = $derived([
		{ value: 'allowed', label: t('resource_control.policy_allowed') },
		{ value: 'blocked', label: t('resource_control.policy_blocked') },
		{ value: 'whitelist', label: t('resource_control.policy_listed') }
	]);
	const opticalOptions = $derived([
		{ value: 'allowed', label: t('resource_control.policy_allowed') },
		{ value: 'blocked', label: t('resource_control.policy_blocked') }
	]);
	// Resolutions are written the same in every language
	const noLimit = $derived(tf('resource_control.no_limit', 'No limit'));
	const resolutionOptions = $derived([
		{ value: 'any', label: t('resource_control.policy_any') },
		{ value: '1920x1080', label: '1920 × 1080 (Full HD)' },
		{ value: '2560x1440', label: '2560 × 1440 (QHD)' },
		{ value: '3840x2160', label: '3840 × 2160 (4K UHD)' }
	]);
</script>

{#snippet idFact()}{#if device}<ValueCopy
			value={device.id}
			label={t('resource_control.fact_id')}
		/>{/if}{/snippet}
{#snippet platformFact()}{#if device}<Platform platform={device.platform} />{/if}{/snippet}
{#snippet statusFact()}{#if device}<Status
			tone={isOnline(device) ? 'good' : 'neutral'}
			label={t(isOnline(device) ? 'status.online' : 'status.offline')}
		/>{/if}{/snippet}

{#snippet range(id: string, label: string, hint: string, get: () => number, set: (n: number) => void)}
	<div class="form-group">
		<label class="form-label" for={id}>{label}</label>
		<div class="range">
			<input
				{id}
				type="range"
				min="0"
				max="100"
				value={get()}
				aria-valuetext={get() >= 100 ? noLimit : formatPercent(get())}
				oninput={(e) => set(Number(e.currentTarget.value))}
				aria-describedby="{id}-hint"
			/>
			<output for={id}>{get() >= 100 ? noLimit : formatPercent(get())}</output>
		</div>
		<p class="form-hint" id="{id}-hint">{hint}</p>
	</div>
{/snippet}

<!-- A limit: a number, or empty for no limit, said beside the field -->
{#snippet limitField(
	label: string,
	max: number | undefined,
	get: () => number | null,
	set: (n: number | null) => void
)}
	<Field {label} hint={tf('resource_control.empty_no_limit', 'Leave empty for no limit.')} width="short">
		{#snippet children(f)}
			<span class="value-row">
				<Input
					{...f}
					type="number"
					min={0}
					{max}
					value={get() ?? ''}
					oninput={(e) => {
						const raw = e.currentTarget.value;
						set(raw === '' ? null : Number(raw));
					}}
				/>
				{#if get() === null || get() === 0}<span class="value-note">{noLimit}</span>{/if}
			</span>
		{/snippet}
	</Field>
{/snippet}

<!-- A list: one entry per row -->
{#snippet listField(
	id: string,
	label: string,
	hint: string,
	itemLabel: (n: number) => string,
	addLabel: string,
	get: () => string[],
	set: (list: string[]) => void
)}
	<div class="form-group" role="group" aria-labelledby="{id}-label">
		<p class="form-label" id="{id}-label">{label}</p>
		<ListEditor {id} items={get()} onchange={set} {itemLabel} {addLabel} describedby="{id}-hint" />
		<p class="form-hint" id="{id}-hint">{hint}</p>
	</div>
{/snippet}

<Sheet
	title={device ? t('resource_control.editor_title', { name }) : t('resource_control.default_rules')}
	subtitle={device
		? tf(
				'resource_control.save_all_hint',
				'Save stores every kind of rule you changed. Each kind is saved on its own.'
			)
		: t('resource_control.default_note')}
	wide
	status={status || (changed.length ? t('ui_form.unsaved') : '')}
	statusTone={status ? statusTone : 'neutral'}
	{beforeclose}
	{onclose}
>
	<div class="rc-editor">
		{#if device}<Facts items={facts} />{/if}
		{#if phase === 'loading'}
			<States
				kind="loading"
				message={t(device ? 'resource_control.editor_loading' : 'resource_control.default_loading')}
			/>
		{:else if phase === 'error'}
			<States
				kind="error"
				message={t(device ? 'resource_control.editor_load_failed' : 'resource_control.default_load_failed', {
					error: loadError
				})}
			/>
		{:else}
			{#if phase === 'none'}<p class="note">
					{t(device ? 'resource_control.editor_none' : 'resource_control.default_none')}
				</p>{/if}
			<p class="note">{t('resource_control.support_https')}</p>
			<form id="{uid}-form" onsubmit={save} novalidate>
				<!-- Every kind of rule in one form, each under its own heading -->
				{#each RC_CATEGORIES as id (id)}
					<FormSection title={t(`resource_control.cat_${id}`)}>
						{#if device && sources[id] === 'default'}
							<Notice message={t('resource_control.from_default')} />
						{:else if device && sources[id] === 'device'}
							<div class="own-rule">
								<p class="note">{t('resource_control.own_rule')}</p>
								{#if canEdit}<Button
										size="sm"
										aria-label="{t('resource_control.use_default')}: {t(`resource_control.cat_${id}`)}"
										busy={handing === id}
										disabled={saving || (handing !== null && handing !== id)}
										onclick={() => void useDefault(id)}>{t('resource_control.use_default')}</Button
									>{/if}
							</div>
						{/if}
						{#if device && reports[id]}<p class="note device-report">{reportText(id)}</p>{/if}
						{#if id === 'usb'}
							<p class="note">{t('resource_control.usb_note')}</p>
							<Field
								label={t('resource_control.usb_storage_label')}
								hint={t('resource_control.usb_storage_hint')}
								width="medium"
							>
								{#snippet children(f)}<Select
										{...f}
										aria-controls="{uid}-usb-list"
										options={usbPolicyOptions}
										bind:value={values.usb.storage_policy}
									/>{/snippet}
							</Field>
							<ShowWhen id="{uid}-usb-list" when={values.usb.storage_policy === 'whitelist'}>
								{@render listField(
									`${uid}-usb-devices`,
									t('resource_control.usb_list_label'),
									tf(
										'resource_control.usb_list_hint_rows',
										'One device per row, as vendor and product ID, for example 0781:5583.'
									),
									(n) =>
										tf('resource_control.usb_device_n', 'Allowed USB device {n}', { n: formatNumber(n) }),
									tf('resource_control.add_usb_device', 'Add a USB device'),
									() => values.usb.whitelist,
									(list) => (values.usb.whitelist = list)
								)}
							</ShowWhen>
							<Checkbox
								label={t('resource_control.usb_log_label')}
								hint="{t('resource_control.usb_log_hint')} {t('resource_control.support_log')}"
								bind:checked={values.usb.audit_log}
							/>
						{:else if id === 'optical'}
							<p class="note">{t('resource_control.optical_note')}</p>
							<Field
								label={t('resource_control.cat_optical')}
								hint={t('resource_control.optical_hint_new')}
								width="medium"
							>
								{#snippet children(f)}<Select
										{...f}
										options={opticalOptions}
										bind:value={values.optical.policy}
									/>{/snippet}
							</Field>
							<Checkbox
								label={t('resource_control.optical_log_label')}
								hint="{t('resource_control.optical_log_hint')} {t('resource_control.support_log')}"
								bind:checked={values.optical.audit_log}
							/>
						{:else if id === 'monitors'}
							<p class="note">{t('resource_control.monitors_note')}</p>
							{@render limitField(
								t('resource_control.monitors_count_label'),
								16,
								() => values.monitors.max_count,
								(n) => (values.monitors.max_count = n)
							)}
							<Field
								label={t('resource_control.monitors_resolution_label')}
								hint={t('resource_control.monitors_resolution_hint')}
								width="medium"
							>
								{#snippet children(f)}<Select
										{...f}
										options={resolutionOptions}
										bind:value={values.monitors.resolution}
									/>{/snippet}
							</Field>
							{@render range(
								`${uid}-brightness`,
								t('resource_control.monitors_brightness_label'),
								t('resource_control.monitors_brightness_hint'),
								() => values.monitors.brightness_percent,
								(n) => (values.monitors.brightness_percent = n)
							)}
							<Field
								label={t('resource_control.monitors_power_label')}
								hint={t('resource_control.monitors_power_hint_new')}
								width="medium"
							>
								{#snippet children(f)}<Input
										{...f}
										class="mono"
										bind:value={values.monitors.power_schedule}
									/>{/snippet}
							</Field>
						{:else if id === 'disks'}
							<p class="note">{t('resource_control.disks_note')}</p>
							<Checkbox
								label={t('resource_control.disks_readonly_label')}
								hint={t('resource_control.disks_readonly_hint')}
								bind:checked={values.disks.readonly}
							/>
							<Checkbox
								label={t('resource_control.disks_encryption_label')}
								hint={t('resource_control.disks_encryption_hint')}
								bind:checked={values.disks.encryption_required}
							/>
							<Checkbox
								label={t('resource_control.disks_smart_label')}
								hint={t('resource_control.disks_smart_hint')}
								bind:checked={values.disks.smart_monitoring}
							/>
							{@render listField(
								`${uid}-hidden`,
								t('resource_control.disks_hidden_label'),
								tf(
									'resource_control.disks_hidden_hint_rows',
									'One drive letter or mount point per row, for example D: or /mnt/data. People on the device do not see them.'
								),
								(n) =>
									tf('resource_control.hidden_partition_n', 'Hidden partition {n}', { n: formatNumber(n) }),
								tf('resource_control.add_partition', 'Add a partition'),
								() => values.disks.hidden_partitions,
								(list) => (values.disks.hidden_partitions = list)
							)}
						{:else}
							<p class="note">{t('resource_control.quotas_note')}</p>
							{@render range(
								`${uid}-cpu`,
								t('resource_control.quotas_cpu_label'),
								t('resource_control.quotas_cpu_hint'),
								() => values.quotas.cpu_limit_percent,
								(n) => (values.quotas.cpu_limit_percent = n)
							)}
							{@render range(
								`${uid}-ram`,
								t('resource_control.quotas_ram_label'),
								t('resource_control.quotas_ram_hint'),
								() => values.quotas.ram_limit_percent,
								(n) => (values.quotas.ram_limit_percent = n)
							)}
							{@render limitField(
								t('resource_control.quotas_bandwidth_label'),
								undefined,
								() => values.quotas.bandwidth_limit_mbit,
								(n) => (values.quotas.bandwidth_limit_mbit = n)
							)}
							{@render limitField(
								t('resource_control.quotas_disk_label'),
								undefined,
								() => values.quotas.disk_quota_gb,
								(n) => (values.quotas.disk_quota_gb = n)
							)}
							{@render listField(
								`${uid}-programs`,
								t('resource_control.quotas_programs_label'),
								tf(
									'resource_control.quotas_programs_hint_rows',
									'One program per row, for example chrome.exe.'
								),
								(n) => tf('resource_control.program_n', 'Allowed program {n}', { n: formatNumber(n) }),
								tf('resource_control.add_program', 'Add a program'),
								() => values.quotas.process_whitelist,
								(list) => (values.quotas.process_whitelist = list)
							)}
						{/if}
						<p class="note support">{t(`resource_control.support_${id}`)}</p>
					</FormSection>
				{/each}
				{#if device}<p class="field-effect">{t('resource_control.effect_next_fetch')}</p>{/if}
			</form>
		{/if}
	</div>
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('actions.cancel')}</Button>
		{#if canEdit}
			<Button
				variant="primary"
				type="submit"
				form="{uid}-form"
				busy={saving}
				disabled={phase === 'loading' || phase === 'error'}
				>{tf('resource_control.save_rules', 'Save rules')}</Button
			>
		{/if}
	{/snippet}
</Sheet>

<style>
	/* Addresses, IDs, lists and JSON in the monospace font */
	form :global(.form-input.mono) {
		font-family: var(--mono);
	}
	.rc-editor {
		display: flex;
		flex-direction: column;
		gap: var(--space-5);
		container: rc-editor / inline-size;
	}
	/* Wide enough: each field one line, name and help left, the control
	   right, lined up down the sheet like a form grid */
	@container rc-editor (min-width: 600px) {
		.rc-editor :global(.form-group) {
			display: grid;
			grid-template-columns: minmax(0, 1fr) minmax(14rem, 20rem);
			/* A tall control (a list) grows the last row, not the gap under the name */
			grid-template-rows: auto auto 1fr;
			grid-auto-flow: dense;
			align-items: start;
			gap: 2px var(--space-4);
		}
		.rc-editor :global(.form-group > .form-label),
		.rc-editor :global(.form-group > .form-label-line),
		.rc-editor :global(.form-group > .form-hint),
		.rc-editor :global(.form-group > .field-effect) {
			grid-column: 1;
		}
		.rc-editor :global(.form-group > :not(.form-label, .form-label-line, .form-hint, .field-effect)) {
			grid-column: 2;
			grid-row: 1 / span 3;
		}
	}
	.value-row {
		display: flex;
		align-items: center;
		gap: var(--space-2);
	}
	.value-note {
		color: var(--text-muted);
		font-size: var(--text-sm);
		white-space: nowrap;
	}
	.note {
		max-width: var(--measure);
		margin: 0;
		color: var(--text-muted);
	}
	.own-rule {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2) var(--space-4);
	}
	.field-effect {
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	/* Slider with its value as text beside it */
	.range {
		display: flex;
		align-items: center;
		gap: var(--space-3);
		max-width: 360px;
	}
	.range input {
		flex: 1;
		min-width: 0;
		min-height: var(--control-h);
		accent-color: var(--accent);
	}
	.range output {
		min-width: 8ch;
		font-variant-numeric: tabular-nums;
		text-align: end;
	}
	.form-label {
		display: block;
		margin-bottom: var(--space-1);
		font-weight: var(--strong);
	}
	.form-hint {
		margin: var(--space-1) 0 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
</style>
