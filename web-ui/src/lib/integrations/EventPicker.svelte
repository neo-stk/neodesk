<!--
  The events a webhook or channel gets: checkboxes in groups by the part
  before the dot, in the server's order; a group's box ticks all of it.
  Events stored that this server doesn't list any more (a downgrade) show
  at the end so they can be unticked. The channel sheet puts its quick
  picks above it (the `top` snippet).
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { tf } from '#lib/i18n/i18n.svelte.ts';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import { groupEvents, groupState, setGroup, toggleEvent } from './webhooks.ts';
	import { eventGroupLabel, eventLabel } from './words.ts';
	import './integrations.css';

	let {
		id,
		events,
		selected = $bindable(),
		error,
		hint,
		top
	}: {
		/** Element id of the list (the settings search and tests find it) */
		id: string;
		/** The events the server lists, in its order */
		events: readonly string[];
		selected: string[];
		error?: string | undefined;
		hint: string;
		top?: Snippet;
	} = $props();

	const uid = $props.id();
	const groups = $derived(groupEvents(events));
	const unknown = $derived(selected.filter((e) => !events.includes(e)));
</script>

<FormSection title={tf('webhooks.events', 'Events')} id="{uid}-events">
	<p class="integration-hint">{hint}</p>
	{@render top?.()}
	{#if error}<p class="integration-error" role="alert">{error}</p>{/if}
	<div class="event-groups" {id}>
		{#each groups as g (g.id)}
			{@const gs = groupState(selected, g)}
			<fieldset class="event-group">
				<legend class="sr-only">{eventGroupLabel(g.id)}</legend>
				<Checkbox
					class="event-group-box"
					label={eventGroupLabel(g.id)}
					checked={gs === 'all'}
					indeterminate={gs === 'some'}
					aria-invalid={error ? 'true' : undefined}
					onchange={(e) => (selected = setGroup(selected, g, e.currentTarget.checked, events))}
				/>
				<div class="event-list">
					{#each g.events as ev (ev)}
						<Checkbox
							inline
							label={eventLabel(ev)}
							title={ev}
							value={ev}
							checked={selected.includes(ev)}
							onchange={(e) => (selected = toggleEvent(selected, ev, e.currentTarget.checked, events))}
						/>
					{/each}
				</div>
			</fieldset>
		{/each}
		{#if unknown.length}
			<fieldset class="event-group">
				<legend class="sr-only">{tf('webhooks.group_other', 'Other')}</legend>
				<div class="event-list">
					{#each unknown as ev (ev)}
						<Checkbox
							inline
							label={ev}
							value={ev}
							checked
							onchange={() => (selected = selected.filter((x) => x !== ev))}
						/>
					{/each}
				</div>
			</fieldset>
		{/if}
	</div>
</FormSection>

<style>
	.event-groups {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(16rem, 1fr));
		gap: var(--space-3) var(--space-5);
	}
	.event-group {
		margin: 0;
		padding: 0;
		border: 0;
		min-width: 0;
	}
	.event-list {
		display: flex;
		flex-direction: column;
		padding-inline-start: var(--space-5);
	}
</style>
