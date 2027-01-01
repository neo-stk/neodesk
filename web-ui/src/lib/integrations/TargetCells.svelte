<!-- The cells the tables of webhooks and of notification channels share -->
<script module lang="ts">
	import type { Target } from '#lib/api/integrations.ts';
	import { tf } from '#lib/i18n/i18n.svelte.ts';
	import Status from '#lib/ui/Status.svelte';
	import Time from '#lib/ui/Time.svelte';
	import { stateTone, targetState } from './webhooks.ts';
	import { stateHelp, stateLabel } from './words.ts';

	export { stateCell, successCell, failureCell };
</script>

{#snippet stateCell(x: Target)}{@const s = targetState(x)}<Status
		tone={stateTone(s)}
		label={stateLabel(s)}
		title={stateHelp(s)}
	/>{/snippet}

{#snippet successCell(x: Target)}<Time
		value={x.last_success_at}
		empty={tf('webhooks.never', 'Never')}
	/>{/snippet}

{#snippet failureCell(x: Target)}<Time
		value={x.last_failure_at}
		empty={tf('webhooks.never', 'Never')}
	/>{/snippet}
