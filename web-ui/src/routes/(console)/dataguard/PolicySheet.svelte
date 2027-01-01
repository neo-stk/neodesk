<!--
  Create or edit a data loss prevention policy: name and description, what
  it covers (transfer type, all devices or a list of device IDs, and the rules JSON under Advanced
  options, open by itself when the policy has rules or the JSON is
  refused), the action (block, log) and whether devices get it.
  Editing also offers Delete; its confirm sits on top of the sheet, so
  cancelling keeps unsaved edits.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { createDlpPolicy, deleteDlpPolicy, updateDlpPolicy, type DlpPolicy } from '#lib/api/dataguard.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import {
		DLP_ACTIONS,
		DLP_TYPES,
		parseRules,
		rulesText,
		scopeText,
		typeLabel
	} from '#lib/rules/dataguard.ts';
	import Button from '#lib/ui/Button.svelte';
	import ChoiceList from '#lib/ui/ChoiceList.svelte';
	import Disclosure from '#lib/ui/Disclosure.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import ChoiceSegments from '#lib/ui/settings/ChoiceSegments.svelte';
	import ListEditor from '#lib/ui/settings/ListEditor.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import ShowWhen from '#lib/ui/ShowWhen.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import { createForm, FormError } from '#lib/ui/form.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import { splitCommas } from '#lib/util/lists.ts';

	let {
		policy,
		onclose,
		onsaved,
		ondeleted
	}: { policy: DlpPolicy | null; onclose: () => void; onsaved: () => void; ondeleted: () => void } = $props();

	const uid = $props.id();

	const initial = untrack(() => {
		const type = policy ? policy.policy_type : 'usb';
		return {
			name: policy?.name ?? '',
			description: policy?.description ?? '',
			policy_type: (DLP_TYPES as readonly string[]).includes(type) ? type : 'usb',
			scope: policy?.scope ?? '',
			rules: rulesText(policy?.rules),
			// A stored "allow" has no choice any more: somebody has to pick one
			action:
				policy?.action === 'allow'
					? ''
					: policy && (DLP_ACTIONS as readonly string[]).includes(policy.action)
						? policy.action
						: 'log',
			enabled: policy ? policy.enabled : true,
			show_file_names: policy?.show_file_names ?? false
		};
	});
	let advancedOpen = $state(untrack(() => !!initial.rules));
	/** "Only these devices": the policy covers the listed device IDs; else every device */
	let someDevices = $state(untrack(() => splitCommas(initial.scope).length > 0));

	/** File policies are the only ones whose events can carry file names (#1464) */
	const isFileType = (type: string) => type === 'file_transfer' || type === 'file_type';

	const form = createForm({
		initial,
		validate: (v) => {
			const rules = parseRules(v.rules);
			if (rules === null) advancedOpen = true;
			return {
				name: v.name.trim() ? undefined : t('dataguard.name_required'),
				rules: rules === null ? t('dataguard.invalid_rules') : undefined,
				action: v.action ? undefined : t('dataguard.action_required'),
				scope:
					someDevices && !splitCommas(v.scope).length
						? tf('dataguard.devices_required', 'Add a device ID, or choose All devices.')
						: undefined
			};
		},
		submit: async (v) => {
			const body = {
				name: v.name.trim(),
				description: v.description.trim(),
				policy_type: v.policy_type,
				action: v.action,
				scope: (someDevices && scopeText(splitCommas(v.scope))) || null,
				rules: parseRules(v.rules) ?? [],
				enabled: v.enabled,
				show_file_names: isFileType(v.policy_type) && v.show_file_names
			};
			try {
				if (policy) await updateDlpPolicy(policy.id, body);
				else await createDlpPolicy(body);
			} catch (err) {
				throw new FormError(
					`${t('dataguard.save_failed')} ${err instanceof Error ? err.message : ''}`.trim()
				);
			}
			toast.success(
				policy
					? t('dataguard.policy_saved', { name: body.name })
					: t('dataguard.policy_created', { name: body.name })
			);
			onsaved();
		}
	});

	let deleting = $state(false);
	let deleteError = $state('');

	async function remove() {
		if (!policy) return;
		const ok = await confirm({
			title: t('dataguard.delete_policy'),
			message: t('dataguard.delete_confirm_message', { name: policy.name }),
			confirmLabel: t('dataguard.delete_policy'),
			confirmIcon: ICONS.delete,
			danger: true
		});
		if (!ok) return;
		deleting = true;
		deleteError = '';
		try {
			await deleteDlpPolicy(policy.id);
			toast.success(t('dataguard.policy_deleted', { name: policy.name }));
			ondeleted();
		} catch (err) {
			deleteError = `${t('dataguard.delete_failed')} ${err instanceof Error ? err.message : ''}`.trim();
		} finally {
			deleting = false;
		}
	}

	const typeOptions = $derived(DLP_TYPES.map((x) => ({ value: x, label: typeLabel(t, x) })));
	const actionChoices = $derived(
		DLP_ACTIONS.map((a) => ({
			value: a,
			title: t(`dataguard.action_${a}`),
			description: t(`dataguard.action_${a}_desc`)
		}))
	);
	/** Saving without an action: the choice may be out of view, so the footer says it */
	const actionError = $derived(form.values.action ? '' : (form.errors.action ?? ''));
	const statusText = $derived(deleteError || actionError || form.status.message);
	const scopeOptions = $derived([
		{ value: 'all', label: t('dataguard.scope_all') },
		{ value: 'some', label: tf('dataguard.scope_some', 'Only these devices') }
	]);
</script>

<Sheet
	title={policy ? t('dataguard.edit_policy') : t('dataguard.create_policy')}
	subtitle={t('dataguard.policy_sheet_desc')}
	status={statusText}
	statusTone={deleteError || actionError || form.status.state === 'error' ? 'error' : 'neutral'}
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<Field label={t('dataguard.policy_name')} error={form.errors.name} width="host">
			{#snippet children(f)}
				<Input {...f} required autocomplete="off" bind:value={form.values.name} />
			{/snippet}
		</Field>
		<Field label={t('dataguard.policy_desc')} hint={t('dataguard.desc_hint')}>
			{#snippet children(f)}<Textarea {...f} rows={2} bind:value={form.values.description} />{/snippet}
		</Field>
		<FormSection title={t('dataguard.section_covers')}>
			<Field label={t('dataguard.transfer_type')} hint={t('dataguard.type_hint')} width="host">
				{#snippet children(f)}<Select
						{...f}
						options={typeOptions}
						bind:value={form.values.policy_type}
					/>{/snippet}
			</Field>
			<!-- The apps apply file transfer and file types; USB, clipboard and screen sharing have no app yet -->
			{#if !isFileType(form.values.policy_type)}
				<Notice tone="warning" message={t('dataguard.type_not_applied')} />
			{:else if form.values.policy_type === 'file_transfer'}
				<Notice tone="info" message={t('dataguard.transfer_not_covered')} />
			{/if}
			<div class="scope">
				<p class="scope-label" id="{uid}-scope-label">{t('dataguard.scope')}</p>
				<ChoiceSegments
					id="{uid}-scope"
					labelledby="{uid}-scope-label"
					options={scopeOptions}
					value={someDevices ? 'some' : 'all'}
					onchange={(v) => (someDevices = v === 'some')}
				/>
			</div>
			<ShowWhen id="{uid}-devices-block" when={someDevices}>
				<div class="scope">
					<p class="scope-label" id="{uid}-devices-label">{tf('dataguard.devices', 'Devices')}</p>
					<p class="scope-hint" id="{uid}-devices-hint">
						{tf('dataguard.devices_hint', 'One device ID per row, as NeoDesk on the device shows it.')}
					</p>
					<ListEditor
						id="{uid}-devices"
						items={splitCommas(form.values.scope)}
						onchange={(list) => (form.values.scope = scopeText(list))}
						itemLabel={(n) => tf('dataguard.device_n', 'Device {n}', { n: formatNumber(n) })}
						addLabel={tf('dataguard.add_device', 'Add a device')}
						describedby={[
							`${uid}-devices-label`,
							`${uid}-devices-hint`,
							form.errors.scope ? `${uid}-devices-error` : ''
						]
							.filter(Boolean)
							.join(' ')}
					/>
					{#if form.errors.scope}
						<p class="scope-error" id="{uid}-devices-error">{form.errors.scope}</p>
					{/if}
				</div>
			</ShowWhen>
			<!-- Matching rules are rarely needed: closed unless the policy has some -->
			<Disclosure title={t('dataguard.advanced')} level={4} bind:open={advancedOpen}>
				<Field label={t('dataguard.rules')} hint={t('dataguard.rules_hint')} error={form.errors.rules}>
					{#snippet children(f)}
						<Textarea
							{...f}
							class="mono"
							rows={4}
							spellcheck={false}
							dir="ltr"
							bind:value={form.values.rules}
						/>
					{/snippet}
				</Field>
			</Disclosure>
		</FormSection>
		<FormSection title={t('dataguard.action')} id="{uid}-action">
			{#if policy?.action === 'allow' && !form.values.action}
				<p class="scope-error" id="{uid}-action-error">{t('dataguard.action_required')}</p>
			{/if}
			<ChoiceList
				labelledby="{uid}-action-title"
				describedby={policy?.action === 'allow' && !form.values.action ? `${uid}-action-error` : undefined}
				name="{uid}-action"
				choices={actionChoices}
				bind:value={form.values.action}
			/>
		</FormSection>
		{#if isFileType(form.values.policy_type)}
			<div class="enabled">
				<Switch
					label={t('dataguard.show_file_names')}
					effect={t('dataguard.show_file_names_effect')}
					bind:checked={form.values.show_file_names}
				/>
			</div>
		{/if}
		<div class="enabled">
			<Switch
				label={t('dataguard.enabled')}
				effect={t('dataguard.enabled_effect')}
				bind:checked={form.values.enabled}
			/>
		</div>
	</form>
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('actions.cancel')}</Button>
		{#if policy}
			<Button variant="danger-quiet" icon={ICONS.delete} busy={deleting} onclick={() => void remove()}
				>{t('dataguard.delete_policy')}…</Button
			>
		{/if}
		<Button variant="primary" type="submit" form={form.id} busy={form.busy}
			>{policy ? t('dataguard.save_policy') : t('dataguard.create_policy')}</Button
		>
	{/snippet}
</Sheet>

<style>
	/* Addresses, IDs, lists and JSON in the monospace font */
	form :global(.form-input.mono) {
		font-family: var(--mono);
	}
	.scope {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
		margin: 0;
	}
	.scope-label {
		margin: 0;
		font-weight: var(--strong);
	}
	.scope-hint {
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.scope-error {
		margin: 0;
		color: var(--danger);
		font-size: var(--text-sm);
	}
	.enabled {
		margin-top: var(--space-5);
		padding-top: var(--space-5);
		border-top: 1px solid var(--rule);
	}
</style>
