<!--
  Output of a workflow run, in a wide details sheet: the text in a code
  block (copy, scrolls with the keyboard).
-->
<script lang="ts">
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import CodeBlock from '#lib/ui/CodeBlock.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';

	interface Props {
		title: string;
		subtitle: string;
		text: string;
		onclose: () => void;
	}

	let { title, subtitle, text, onclose }: Props = $props();
</script>

<Sheet {title} {subtitle} wide {onclose}>
	<CodeBlock code={text} title={t('fleet.task_output')} />
	{#snippet footer()}
		<Button onclick={onclose}>{t('fleet.close')}</Button>
	{/snippet}
</Sheet>
