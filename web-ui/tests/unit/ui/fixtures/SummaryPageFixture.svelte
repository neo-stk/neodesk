<script lang="ts">
	import SettingsPage from '#lib/settings/SettingsPage.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';

	let { withScope = false }: { withScope?: boolean } = $props();
</script>

{#snippet scopeSnippet()}<label for="fx-org">Organization</label><select id="fx-org"
		><option>A</option></select
	>{/snippet}

<SettingsPage
	id="fx-summary"
	allowed
	title="Backups"
	description="Copies of the server."
	scope={withScope ? scopeSnippet : undefined}
>
	{#snippet summary()}<p>What a backup holds</p>{/snippet}
	<SettingsGroup id="g-sched" title="Scheduled backups"><p>rows</p></SettingsGroup>
</SettingsPage>
