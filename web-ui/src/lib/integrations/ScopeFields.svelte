<!--
  Which devices' events a webhook or channel gets: every device, one
  organization or one device group, picked from the lists the console
  has. A stored scope the lists don't have (gone, or not visible here)
  stays pickable. Changing the kind of scope clears the pick.
-->
<script module lang="ts">
	export interface ScopeChoice {
		id: string;
		name: string;
	}
	/** Why a list couldn't be read, by the kind of scope that picks from it ('' when it could) */
	export type ScopeErrors = Record<'organization' | 'device_group', string>;
</script>

<script lang="ts">
	import { tf } from '#lib/i18n/i18n.svelte.ts';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import ChoiceSegments from '#lib/ui/settings/ChoiceSegments.svelte';
	import type { ScopeType } from './webhooks.ts';

	let {
		idPrefix,
		scopeType = $bindable(),
		scopeId = $bindable(),
		orgs,
		groups,
		listErrors,
		onretry,
		error
	}: {
		/** "webhook" or "channel": the ids are <prefix>-scope and <prefix>-scope-id */
		idPrefix: string;
		scopeType: ScopeType;
		scopeId: string;
		orgs: readonly ScopeChoice[];
		groups: readonly ScopeChoice[];
		listErrors: ScopeErrors;
		onretry: () => void;
		error?: string | undefined;
	} = $props();

	const uid = $props.id();

	const options = $derived([
		{ value: '', label: tf('webhooks.scope_all', 'All devices') },
		{
			value: 'organization',
			label: tf('webhooks.scope_org', 'One organization'),
			controls: `${uid}-scope-pick`
		},
		{
			value: 'device_group',
			label: tf('webhooks.scope_group', 'One device group'),
			controls: `${uid}-scope-pick`
		}
	]);
	const list = $derived(scopeType === 'organization' ? orgs : scopeType === 'device_group' ? groups : []);
	const choices = $derived.by(() => {
		const out = list.map((x) => ({ value: x.id, label: x.name }));
		if (scopeId && !out.some((x) => x.value === scopeId))
			out.unshift({
				value: scopeId,
				label: tf('webhooks.scope_unknown', '{id} (not found)', { id: scopeId })
			});
		return [{ value: '', label: tf('webhooks.scope_pick', 'Pick one') }, ...out];
	});

	function setType(type: string) {
		scopeType = type as ScopeType;
		scopeId = '';
	}
</script>

<FormSection title={tf('webhooks.scope', 'Which devices')}>
	<div class="scope">
		<p class="scope-label" id="{uid}-scope-label">{tf('webhooks.scope_label', 'Send the events of')}</p>
		<ChoiceSegments
			id="{idPrefix}-scope"
			labelledby="{uid}-scope-label"
			describedby="{uid}-scope-hint"
			{options}
			value={scopeType}
			onchange={setType}
		/>
		<p class="section-hint" id="{uid}-scope-hint">
			{tf(
				'webhooks.scope_hint',
				'With a scope, events that belong to no device or organization (such as a new ticket without a device) are not sent.'
			)}
		</p>
	</div>
	{#if scopeType}
		<div id="{uid}-scope-pick">
			<Field
				id="{idPrefix}-scope-id"
				label={scopeType === 'organization'
					? tf('webhooks.scope_org_pick', 'Organization')
					: tf('webhooks.scope_group_pick', 'Device group')}
				{error}
				width="host"
			>
				{#snippet children(f)}
					<Select {...f} options={choices} bind:value={scopeId} />
				{/snippet}
			</Field>
			{#if listErrors[scopeType]}<States kind="error" message={listErrors[scopeType]} {onretry} />{/if}
		</div>
	{/if}
</FormSection>

<style>
	.scope {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
	}
	.scope-label {
		margin: 0;
		font-weight: var(--strong);
	}
	.section-hint {
		margin: 0;
		max-width: var(--measure);
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
</style>
