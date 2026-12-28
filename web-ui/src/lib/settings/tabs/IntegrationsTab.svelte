<!--
  Settings › Integrations (server.config): what this server sends to other
  systems. The targets of every kind load once for the tab
  (lib/integrations/targets.svelte.ts); a notice at the top names each one
  the server switched off (it kept failing, or the receiver answered 410
  Gone). Each part of the outgoing integrations is one section, its own
  component, one line below:

    1. Webhooks                     lib/integrations/WebhooksSection.svelte
    2. Notification channels        lib/integrations/ChannelsSection.svelte
    3. Wazuh                        lib/integrations/wazuh/WazuhSection.svelte
    NeoPBX (a phone system)         lib/integrations/neopbx/NeoPBXSection.svelte
    4. Ticket sync and mail intake  (part 3)
    5. Inventory sync               (part 4)

  A section gets `targets` and reads its own kinds with targets.ofKind();
  after a change it calls targets.put() or targets.drop(), so the notice
  follows. Nothing is drawn for a part that isn't there. The organizations
  and device groups the sheets scope to load once here too. Wazuh loads
  its connections from its own list route.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import ChannelsSection from '#lib/integrations/ChannelsSection.svelte';
	import { IntegrationTargets } from '#lib/integrations/targets.svelte.ts';
	import { switchedOff } from '#lib/integrations/webhooks.ts';
	import NeoPBXSection from '#lib/integrations/neopbx/NeoPBXSection.svelte';
	import TicketSyncSection from '#lib/integrations/ticketsync/TicketSyncSection.svelte';
	import WazuhSection from '#lib/integrations/wazuh/WazuhSection.svelte';
	import WebhooksSection from '#lib/integrations/WebhooksSection.svelte';
	import { can } from '#lib/state/session.svelte.ts';
	import Notice from '#lib/ui/Notice.svelte';
	import States from '#lib/ui/States.svelte';
	import SettingsBody from '#lib/ui/settings/SettingsBody.svelte';

	const canConfig = can('server.config');
	// An organization's admin with wazuh.manage gets the Wazuh section only
	const wazuhOnly = !canConfig && can('wazuh.manage');
	const targets = new IntegrationTargets();

	$effect(() => {
		if (!canConfig) return;
		untrack(() => {
			void targets.load();
			targets.loadScopes();
		});
	});

	const off = $derived(switchedOff(targets.targets));

	const sections = $derived(
		wazuhOnly
			? [{ id: 'wazuh-section', label: t('wazuh.title') }]
			: [
					{ id: 'webhooks-section', label: tf('webhooks.title', 'Webhooks') },
					{ id: 'channels-section', label: tf('channels.ui.title', 'Notification channels') },
					{ id: 'ticketsync-section', label: t('ticketsync.title') },
					{ id: 'wazuh-section', label: t('wazuh.title') },
					{ id: 'neopbx-section', label: t('neopbx.title') }
					// part 4 adds its section's link here
				]
	);
</script>

{#if wazuhOnly}
	<SettingsBody saveModel="none" {sections}>
		<WazuhSection />
	</SettingsBody>
{:else if !canConfig}
	<States message={t('settings.page.admin_only')} />
{:else}
	<SettingsBody saveModel="none" {sections}>
		{#snippet top()}
			{#if off.length}
				<Notice
					id="integrations-notice"
					tone="danger"
					title={tf('integrations.off_title', 'The server switched off an integration')}
				>
					<ul class="off-list">
						{#each off as x (x.id)}
							<li>
								{x.notice === 'gone' || x.disabled_reason === 'gone'
									? tf(
											'integrations.off_gone',
											'{name}: the address answered 410 Gone. Check it, then switch it on again.',
											{ name: x.name }
										)
									: tf(
											'integrations.off_failures',
											'{name}: deliveries kept failing for more than 6 hours. See its delivery log, fix the receiving system, then switch it on again.',
											{ name: x.name }
										)}
							</li>
						{/each}
					</ul>
				</Notice>
			{/if}
		{/snippet}
		{#if targets.error && !targets.loaded}
			<States kind="error" message={targets.error} onretry={() => void targets.load()} />
		{:else if !targets.loaded}
			<States kind="loading" />
		{:else}
			<WebhooksSection {targets} />
			<ChannelsSection {targets} />
			<TicketSyncSection orgs={targets.orgs} groups={targets.groups} />
			<!-- part 4: <InventorySyncSection /> -->
		{/if}
		<WazuhSection />
		<NeoPBXSection />
	</SettingsBody>
{/if}

<style>
	.off-list {
		margin: 0;
		padding-left: var(--space-5);
		display: grid;
		gap: var(--space-1);
	}
</style>
