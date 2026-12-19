<!--
  Devices › Add devices (/devices/add): 5 simplified tabs
  (lib/devices-area/add-computers.ts):
  - invites ("Quick setup"): install links + silent Windows rollout
  - tokens ("Tokens & codes"): device/rollout tokens + pairing codes
  - companion: release import, auto-import, versions, staged rollout
  - server: headless Linux / Windows Server
  - manual: manual RustDesk setup, QR, diagram, API key
  Legacy query parameters (?tab=silent-install, ?tab=receiver,
  ?tab=pairing, ?tab=agents, ?pair=1) map to the right card or sub-view.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { page } from '$app/state';
	import { replaceState } from '$app/navigation';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { ADD_TAB_DESC, addTabs, pickAddTab, type AddTab } from '#lib/devices-area/add-computers.ts';
	import Invites from '#lib/devices-area/add/Invites.svelte';
	import ManualSetup from '#lib/devices-area/add/ManualSetup.svelte';
	import TokensAndCodes from '#lib/devices-area/add/TokensAndCodes.svelte';
	import Companion from '#lib/devices-area/add/Companion.svelte';
	import HeadlessServer from '#lib/devices-area/add/HeadlessServer.svelte';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import { can, session } from '#lib/state/session.svelte.ts';

	const tabs = $derived(addTabs({ can, role: session.user?.role }));
	const initialRaw = untrack(() => (page.url.searchParams.get('tab') ?? '').toLowerCase());
	let tab = $state<AddTab>(untrack(() => pickAddTab(initialRaw, tabs)));
	/** ?pair=1: Pair with code opens once on Tokens & codes */
	const pair = untrack(() => page.url.searchParams.get('pair') === '1');
	const initialPairing = initialRaw === 'pairing' || pair;
	const focusSilent = initialRaw === 'silent-install' || initialRaw === 'receiver';
	const title = $derived(t('nav.devices_add'));

	function writeUrl() {
		const url = new URL(location.href);
		url.searchParams.set('tab', tab);
		url.searchParams.delete('pair');
		// This page's own address with another tab
		// eslint-disable-next-line svelte/no-navigation-without-resolve
		replaceState(url, page.state);
	}

	// The address names the tab that shows, also when it asked for one the account doesn't have
	$effect(() => {
		if (!tabs.length) return;
		const raw = page.url.searchParams.get('tab');
		untrack(() => {
			const wanted = pickAddTab(raw, tabs);
			if (wanted !== tab) tab = wanted;
			if (raw !== tab) writeUrl();
		});
	});
</script>

{#if !tabs.length}
	<NoAccess />
{:else}
	<div class="page page-wide devices-add-page" data-tab={tab}>
		<div class="page-head">
			<h1>{title}</h1>
			<p class="page-description">{t(ADD_TAB_DESC[tab])}</p>
		</div>

		{#key tab}
			{#if tab === 'invites'}
				<Invites {focusSilent} />
			{:else if tab === 'tokens'}
				<TokensAndCodes initialView={initialPairing ? 'pairing' : 'tokens'} {pair} />
			{:else if tab === 'companion'}
				<Companion />
			{:else if tab === 'server'}
				<HeadlessServer />
			{:else}
				<ManualSetup />
			{/if}
		{/key}
	</div>
{/if}

<style>
	.devices-add-page :global(.add-tab) {
		display: flex;
		flex-direction: column;
		gap: var(--space-6);
		min-width: 0;
	}
	/* What a tab offers to do, above its content */
	.devices-add-page :global(.add-tab-actions) {
		justify-content: flex-end;
	}
</style>
