<script lang="ts">
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { AUDIT_EVENT, SIGNIN_EVENTS, eventLabel, otherEvents } from '#lib/people/forwarding.ts';
	import Checkbox from '#lib/ui/Checkbox.svelte';

	let {
		events,
		selected = $bindable(),
		error
	}: {
		events: string[];
		selected: string[];
		error?: string;
	} = $props();

	const groups = $derived([
		{
			id: 'audit',
			title: t('auditforward.group_audit'),
			types: events.filter((type) => type === AUDIT_EVENT)
		},
		{
			id: 'signins',
			title: t('auditforward.group_signins'),
			types: SIGNIN_EVENTS.filter((type) => events.includes(type))
		},
		{
			id: 'other',
			title: t('auditforward.group_other'),
			types: otherEvents([...events, ...selected.filter((type) => !events.includes(type))])
		}
	]);

	function toggle(type: string, on: boolean) {
		selected = on ? [...selected, type] : selected.filter((item) => item !== type);
	}
</script>

{#each groups as group (group.id)}
	{#if group.types.length}
		<fieldset class="group">
			<legend>{group.title}</legend>
			<ul class="pick">
				{#each group.types as type (type)}
					<li>
						<Checkbox
							label={eventLabel(type, t)}
							hint={type === AUDIT_EVENT ? t('auditforward.event_audit_entry_hint') : undefined}
							checked={selected.includes(type)}
							aria-invalid={error ? 'true' : undefined}
							onchange={(event) => toggle(type, event.currentTarget.checked)}
						/>
					</li>
				{/each}
			</ul>
		</fieldset>
	{/if}
{/each}
{#if error}<p class="field-error" role="alert">{error}</p>{/if}

<style>
	.group {
		min-width: 0;
		margin: 0 0 var(--space-4);
		padding: 0;
		border: 0;
	}
	.group legend {
		margin-bottom: var(--space-1);
		padding: 0;
		font-weight: var(--strong);
	}
	.pick {
		margin: 0;
		padding: 0;
		list-style: none;
		border-top: 1px solid var(--rule);
	}
	.pick > li {
		border-bottom: 1px solid var(--rule);
	}
	.pick > li > :global(.check-field) {
		padding-block: var(--row-pad-y);
	}
	.field-error {
		margin: 0;
		color: var(--danger);
	}
</style>
