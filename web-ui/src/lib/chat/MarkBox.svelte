<!-- The square box in front of a row of the chat lists: the row's icon in it -->
<script lang="ts">
	import type { Snippet } from 'svelte';

	let { children }: { children: Snippet } = $props();
</script>

<span class="mark-box" aria-hidden="true">{@render children()}</span>

<style>
	.mark-box {
		display: inline-flex;
		flex: none;
		align-items: center;
		justify-content: center;
		width: 32px;
		height: 32px;
		border-radius: var(--radius);
		background: var(--tag-bg);
		color: var(--text-muted);
	}
	.mark-box > :global(.material-icons) {
		font-size: 20px;
	}
</style>
