<!--
  What a page shows when it could not start: one sentence and Try again.
  Pages without a shell give a text width: the block then stands in the
  middle of the page, as its main part.
-->
<script lang="ts">
	import { tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';

	interface Props {
		message: string;
		busy: boolean;
		onretry: () => void;
		width?: string;
	}

	let { message, busy, onretry, width }: Props = $props();
</script>

<svelte:element
	this={width ? 'main' : 'div'}
	class={['start-error', width && 'is-centred']}
	style:--start-error-w={width}
	role="alert"
>
	<p>{message}</p>
	<Button onclick={onretry} {busy}>{tf('errors.try_again', 'Try again')}</Button>
</svelte:element>

<style>
	.start-error {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: var(--space-3);
		max-width: var(--measure);
		padding: var(--space-7) var(--page-pad);
	}
	.start-error.is-centred {
		max-width: calc(var(--start-error-w) + 2 * var(--space-4));
		margin: 0 auto;
		padding: 12vh var(--space-4) var(--space-6);
	}
	p {
		color: var(--danger);
	}
</style>
