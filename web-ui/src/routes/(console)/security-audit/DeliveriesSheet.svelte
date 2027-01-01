<!--
  A SIEM target's delivery log: its last 50 messages, newest first, with
  time, event, result, attempts and what went wrong
  (GET /api/integrations/targets/{id}/deliveries?limit=50). A wide details
  sheet with Refresh and Close; opened from the target's row menu.
-->
<script lang="ts">
	import { listDeliveries, type Target } from '#lib/api/integrations.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import ForwardedDeliveryLog from '#lib/integrations/ForwardedDeliveryLog.svelte';
	import Button from '#lib/ui/Button.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import { ICONS } from '#lib/util/icons.ts';

	let { target, onclose }: { target: Target; onclose: () => void } = $props();
	let log = $state<ForwardedDeliveryLog>();
	let loading = $state(false);
</script>

<Sheet
	wide
	title={t('auditforward.deliveries_title', { name: target.name })}
	subtitle={t('auditforward.deliveries_desc', { address: target.url })}
	{onclose}
>
	<ForwardedDeliveryLog
		name={target.name}
		loadDeliveries={(signal) => listDeliveries(target.id, 50, signal)}
		bind:this={log}
		bind:loading
	/>
	{#snippet footer()}
		<Button icon={ICONS.refresh} busy={loading} onclick={() => void log?.load()}
			>{t('actions.refresh')}</Button
		>
		<Button onclick={onclose}>{t('actions.close')}</Button>
	{/snippet}
</Sheet>
