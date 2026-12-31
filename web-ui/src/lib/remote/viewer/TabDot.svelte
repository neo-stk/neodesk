<!--
  The state mark of an open session, in the viewer's tabs and the console's
  lists of open sessions: the data-display mark only (Status tones); the
  word stands beside it.
-->
<script lang="ts">
	import type { Tone } from '#lib/util/display.ts';

	let { tone }: { tone: Tone } = $props();
</script>

<span class="tab-dot status is-{tone}" aria-hidden="true"></span>

<style>
	.tab-dot {
		display: inline-flex;
		flex-shrink: 0;
	}
	.tab-dot::before {
		content: '';
		box-sizing: border-box;
		width: 8px;
		height: 8px;
		border: 1.5px solid var(--text-muted);
		border-radius: 50%;
		forced-color-adjust: none;
	}
	.tab-dot.is-good::before {
		border-color: var(--success);
		background: var(--success);
	}
	.tab-dot.is-waiting::before {
		width: 8px;
		height: 10px;
		border: 0;
		border-radius: 0;
		background: var(--accent);
		clip-path: polygon(0 0, 100% 0, 62% 50%, 100% 100%, 0 100%, 38% 50%);
	}
	.tab-dot.is-danger::before {
		border-color: var(--danger);
		border-radius: 1px;
		background: var(--danger);
	}
</style>
