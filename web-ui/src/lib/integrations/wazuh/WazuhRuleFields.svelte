<!--
  What an alert rule of the type "Wazuh alert" matches: the lowest level,
  Wazuh rule groups, rule ids and MITRE technique ids (any of each, empty
  for all), the three switches and the brake. Each says what it does.
  Then the response actions the rule takes on the alert's device, each
  with its dry run, and the account they run as.
-->
<script lang="ts">
	import { formatDuration, formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import { can } from '#lib/state/session.svelte.ts';
	import {
		ISOLATE_HOURS_MAX,
		MAX_BRAKE,
		MAX_LIST,
		RULE_ACTIONS,
		RULE_ACTION_PERMISSION,
		type WazuhRuleField,
		type WazuhRuleValues
	} from './alerts.ts';

	let {
		values = $bindable(),
		error,
		importing,
		cooldownSeconds,
		actionsBy = ''
	}: {
		values: WazuhRuleValues;
		/** The field the last check refused, with the value it refused */
		error?: { field: WazuhRuleField; value?: string } | null;
		/** Whether a connection imports alerts now; null until the server said */
		importing: boolean | null;
		/** The rule's cooldown */
		cooldownSeconds: number;
		/** The account the stored actions run as; '' for none yet */
		actionsBy?: string;
	} = $props();

	/** The permissions of the rule's actions the account lacks: the server then takes no
	 * change but a new name, description or switching it off (routes/automation/wazuh.go) */
	const lacking = $derived([
		...new Set(
			RULE_ACTIONS.filter((name) => values.actions[name].on && !can(RULE_ACTION_PERMISSION[name])).map(
				(name) => RULE_ACTION_PERMISSION[name]
			)
		)
	]);

	function errorOf(field: WazuhRuleField): string | undefined {
		if (error?.field !== field) return undefined;
		if (field === 'min_level') return t('wazuh_alerts.rule_level_invalid');
		if (field === 'brake_per_hour_count')
			return t('wazuh_alerts.rule_brake_invalid', { max: formatNumber(MAX_BRAKE) });
		if (field === 'isolate_hours' || field === 'block_hours')
			return t('auto_response.rule_isolate_hours_invalid', { max: formatNumber(ISOLATE_HOURS_MAX) });
		if (error.value !== undefined) return t('wazuh_alerts.rule_value_invalid', { value: error.value });
		return t('wazuh_alerts.rule_list_too_long', { max: formatNumber(MAX_LIST) });
	}
</script>

{#if importing === false}<Notice tone="warning" message={t('wazuh_alerts.rule_import_off')} />{/if}
<p class="hint">{t('wazuh_alerts.rule_cooldown', { duration: formatDuration(cooldownSeconds) })}</p>
<Field
	label={t('wazuh_alerts.min_level')}
	hint={t('wazuh_alerts.rule_level_hint')}
	error={errorOf('min_level')}
	width="short"
>
	{#snippet children(f)}
		<Input {...f} type="number" min={0} max={16} step={1} bind:value={values.min_level} />
	{/snippet}
</Field>
<Field
	label={t('wazuh_alerts.groups')}
	hint={t('wazuh_alerts.rule_groups_hint')}
	error={errorOf('groups')}
	width="host"
>
	{#snippet children(f)}
		<Input {...f} class="mono" autocomplete="off" spellcheck={false} bind:value={values.groups} />
	{/snippet}
</Field>
<Field
	label={t('wazuh_alerts.rule_ids')}
	hint={t('wazuh_alerts.rule_ids_hint')}
	error={errorOf('rule_ids')}
	width="host"
>
	{#snippet children(f)}
		<Input {...f} class="mono" autocomplete="off" spellcheck={false} bind:value={values.rule_ids} />
	{/snippet}
</Field>
<Field
	label={t('wazuh_alerts.mitre')}
	hint={t('wazuh_alerts.rule_mitre_hint')}
	error={errorOf('mitre_ids')}
	width="host"
>
	{#snippet children(f)}
		<Input {...f} class="mono" autocomplete="off" spellcheck={false} bind:value={values.mitre_ids} />
	{/snippet}
</Field>
<Checkbox
	label={t('wazuh_alerts.rule_unlinked')}
	hint={t('wazuh_alerts.rule_unlinked_hint')}
	bind:checked={values.unlinked}
/>
<Checkbox
	label={t('wazuh_alerts.rule_neodesk_events')}
	hint={t('wazuh_alerts.rule_neodesk_events_hint')}
	bind:checked={values.neodesk_events}
/>
<Checkbox
	label={t('wazuh_alerts.rule_open_ticket')}
	hint={t('wazuh_alerts.rule_open_ticket_hint')}
	bind:checked={values.open_ticket}
/>
<Field
	label={t('wazuh_alerts.rule_brake')}
	hint={t('wazuh_alerts.rule_brake_hint')}
	error={errorOf('brake_per_hour_count')}
	width="short"
>
	{#snippet children(f)}
		<Input {...f} type="number" min={1} max={MAX_BRAKE} step={1} bind:value={values.brake_per_hour_count} />
	{/snippet}
</Field>

<fieldset class="actions">
	<legend>{t('auto_response.rule_actions')}</legend>
	<p class="hint">{t('auto_response.rule_actions_hint')}</p>
	{#if actionsBy}<p class="hint">{t('auto_response.rule_actions_by', { name: actionsBy })}</p>{/if}
	{#if lacking.length > 0}
		<Notice
			tone="warning"
			message={t('auto_response.rule_actions_locked', { permissions: lacking.join(', ') })}
		/>
	{/if}
	{#each RULE_ACTIONS as name (name)}
		{@const may = can(RULE_ACTION_PERMISSION[name])}
		<div class="action">
			<Checkbox
				label={t(`auto_response.action_${name}`)}
				hint={may
					? undefined
					: t('auto_response.needs_permission', { permission: RULE_ACTION_PERMISSION[name] })}
				disabled={!may}
				bind:checked={values.actions[name].on}
			/>
			{#if values.actions[name].on}
				<Checkbox
					label={t('auto_response.dry_run')}
					hint={t('auto_response.dry_run_hint')}
					disabled={!may}
					bind:checked={values.actions[name].dry_run}
				/>
				{#if name === 'isolate' || name === 'block_sessions'}
					{@const field = name === 'isolate' ? 'isolate_hours' : 'block_hours'}
					<Field label={t('auto_response.ends_after_hours')} error={errorOf(field)} width="short">
						{#snippet children(f)}
							<Input
								{...f}
								type="number"
								min={1}
								max={ISOLATE_HOURS_MAX}
								step={1}
								disabled={!may}
								bind:value={values[field]}
							/>
						{/snippet}
					</Field>
				{/if}
			{/if}
		</div>
	{/each}
</fieldset>

<style>
	.actions {
		border: 0;
		margin: 0;
		padding: 0;
		display: grid;
		gap: 8px;
	}
	.actions legend {
		font-weight: var(--strong);
		padding: 0;
		margin-bottom: 4px;
	}
	.action {
		display: grid;
		gap: 4px;
	}
	.action > :global(:not(:first-child)) {
		margin-inline-start: 24px;
	}
	.hint {
		margin: 0;
		color: var(--text-secondary);
	}
</style>
