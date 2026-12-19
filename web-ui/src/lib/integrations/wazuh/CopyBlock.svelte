<script lang="ts">
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import { Copier } from '#lib/ui/clipboard.svelte.ts';

	let { value, label }: { value: string; label: string } = $props();
	const copier = new Copier();
	$effect(() => () => copier.dispose());
</script>

<div class="copy-block">
	<pre translate="no"><code>{value}</code></pre>
	<Button size="sm" flush onclick={() => void copier.copy(value)}
		>{t('common.copy_value', { value: label })}</Button
	>
</div>

<style>
	.copy-block {
		--flush-start-gutter: calc(var(--control-pad-x-sm) + 1px);
	}
	pre {
		margin: 0 0 var(--space-2);
		padding: var(--space-3);
		border: 1px solid var(--rule);
		border-radius: var(--radius);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
</style>
