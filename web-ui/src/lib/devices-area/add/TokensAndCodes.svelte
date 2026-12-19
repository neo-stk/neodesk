<!--
  Devices › Add devices › Tokens & codes (/devices/add?tab=tokens):
  combines enrollment tokens (enrollment.manage) and short pairing codes
  (enrollment.approve) behind a SegmentedFilter so the tab row stays compact.
  ?pair=1 (or legacy ?tab=pairing) opens directly on Pairing codes.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import SegmentedFilter from '#lib/ui/SegmentedFilter.svelte';
	import DeviceTokens from './DeviceTokens.svelte';
	import PairingCodes from './PairingCodes.svelte';

	interface Props {
		/** Open on Pairing codes (from legacy ?tab=pairing or ?pair=1) */
		initialView?: 'tokens' | 'pairing';
		/** Open the "Pair with code" dialog immediately */
		pair?: boolean;
	}

	let { initialView = 'tokens', pair = false }: Props = $props();

	const canManage = can('enrollment.manage');
	const canApprove = can('enrollment.approve');

	function pickView(requested: 'tokens' | 'pairing'): 'tokens' | 'pairing' {
		if (requested === 'pairing' && canApprove) return 'pairing';
		if (canManage) return 'tokens';
		return 'pairing';
	}

	let view = $state<'tokens' | 'pairing'>(untrack(() => pickView(initialView)));
	$effect(() => {
		const next = pickView(pair ? 'pairing' : initialView);
		if (initialView === 'pairing' || pair) view = next;
	});

	const options = $derived([
		...(canManage ? [{ value: 'tokens' as const, label: t('devices_add.tab_tokens') }] : []),
		...(canApprove ? [{ value: 'pairing' as const, label: t('devices_add.tab_pairing') }] : [])
	]);
</script>

<div class="add-tab tokens-and-codes">
	{#if options.length > 1}
		<div class="view-switch">
			<SegmentedFilter label={t('devices_add.tokens_view_label')} {options} bind:value={view} />
		</div>
	{/if}

	{#if view === 'tokens' && canManage}
		<DeviceTokens />
	{:else if canApprove}
		<PairingCodes {pair} />
	{/if}
</div>

<style>
	.view-switch {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
	}
</style>
