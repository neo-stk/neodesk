<!-- The one-line install commands of an invite, folded, for Windows or for Linux and macOS -->
<script lang="ts">
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import CodeBlock from '#lib/ui/CodeBlock.svelte';
	import Disclosure from '#lib/ui/Disclosure.svelte';
	import SegmentedFilter from '#lib/ui/SegmentedFilter.svelte';

	interface Props {
		windows: string;
		unix: string;
		os?: 'windows' | 'unix';
	}

	let { windows, unix, os = $bindable('windows') }: Props = $props();

	const options = $derived([
		{ value: 'windows' as const, label: t('onboard.result.cmd_windows') },
		{ value: 'unix' as const, label: t('onboard.result.cmd_unix') }
	]);
</script>

<Disclosure title={t('onboard.result.commands_title')} level={3}>
	<div class="commands">
		<SegmentedFilter label={t('onboard.result.commands_title')} {options} bind:value={os} />
		<CodeBlock
			code={os === 'windows' ? windows : unix}
			title={t(os === 'windows' ? 'onboard.result.cmd_windows' : 'onboard.result.cmd_unix')}
		/>
	</div>
</Disclosure>

<style>
	.commands {
		display: flex;
		flex-direction: column;
		gap: var(--space-2);
		min-width: 0;
	}
	.commands :global(.code-block) {
		white-space: pre-wrap;
		word-break: break-all;
	}
</style>
