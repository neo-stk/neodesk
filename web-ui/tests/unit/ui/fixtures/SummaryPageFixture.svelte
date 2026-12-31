<script lang="ts">
	import SettingsBody from '#lib/ui/settings/SettingsBody.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';

	let { withScope = false }: { withScope?: boolean } = $props();
</script>

{#snippet scopeSnippet()}<label for="fx-org">Organization</label><select id="fx-org"
		><option>A</option></select
	>{/snippet}

<SettingsBody scope={withScope ? scopeSnippet : undefined}>
	{#snippet summary()}<p>What a backup holds</p>{/snippet}
	<SettingsGroup id="g-sched" title="Scheduled backups"><p>rows</p></SettingsGroup>
</SettingsBody>
