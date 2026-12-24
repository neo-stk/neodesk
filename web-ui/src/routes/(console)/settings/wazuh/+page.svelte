<script lang="ts">
	import { untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { listConnections, type ConnectionListEntry } from '#lib/api/wazuh.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import AgentsList from '#lib/integrations/wazuh/AgentsList.svelte';
	import DevicesWithoutAgent from '#lib/integrations/wazuh/DevicesWithoutAgent.svelte';
	import SuggestionsReview from '#lib/integrations/wazuh/SuggestionsReview.svelte';
	import { agentFilters, agentsHref, agentSyncOn } from '#lib/integrations/wazuh/agents.ts';
	import { link } from '#lib/nav.ts';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import { setPageTitle } from '#lib/shell/page.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';

	let connections = $state.raw<ConnectionListEntry[]>();
	let error = $state('');
	let reload = $state(0);
	// server.config, or wazuh.manage for the connections of the account's organizations
	const allowed = $derived(can('server.config') || can('wazuh.manage'));
	const params = $derived(page.url.searchParams);
	const wanted = $derived(params.get('connection'));
	const view = $derived(
		params.get('view') === 'suggestions'
			? 'suggestions'
			: params.get('view') === 'devices'
				? 'devices'
				: 'agents'
	);
	const device = $derived(params.get('device') ?? '');
	const choices = $derived(
		wanted
			? connections
			: connections?.filter((item) => agentSyncOn(item) && (view !== 'devices' || can('device.view')))
	);
	const connection = $derived(wanted ? choices?.find((item) => item.id === wanted) : choices?.[0]);
	const pageTitle = $derived(t('wazuh_agents.agents'));

	$effect(() => {
		setPageTitle(pageTitle);
		return () => setPageTitle(null);
	});
	$effect(() => {
		void reload;
		if (!allowed) return;
		const request = new AbortController();
		untrack(() => {
			error = '';
			void listConnections(request.signal).then(
				(result) => {
					if (!request.signal.aborted) connections = result.connections;
				},
				(err) => {
					if (!request.signal.aborted) error = err instanceof Error ? err.message : t('errors.server_error');
				}
			);
		});
		return () => request.abort();
	});

	function choose(id: string) {
		const next = Object.fromEntries([...params].filter(([key]) => key !== 'connection'));
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- agentsHref builds this console page's URL
		void goto(link(agentsHref(id, next)));
	}
</script>

{#if !allowed}
	<NoAccess />
{:else}
	<section class="section wazuh-list">
		<header>
			<a href={link('/settings?tab=integrations#wazuh-section')}>{t('wazuh.title')}</a>
			<h2>{t(`wazuh_agents.${view === 'devices' ? 'coverage_without_agent' : view}`)}</h2>
		</header>
		{#if error}<States kind="error" message={error} onretry={() => (reload += 1)} />
		{:else if !connections}<States kind="loading" />
		{:else if !connection}
			<!-- The connection is set up in the Wazuh section of Integrations & mail, Notification channels -->
			<div class="wazuh-empty">
				<p>
					{t(connections.length ? 'wazuh_agents.connection_unavailable' : 'wazuh_agents.no_connection')}
				</p>
				<Button flush href={link('/settings?tab=integrations#wazuh-section')}
					>{t('wazuh_agents.set_up_connection')}</Button
				>
			</div>
		{:else}
			<Field label={t('wazuh_agents.connection')} width="medium">
				{#snippet children(f)}<Select
						{...f}
						value={connection.id}
						options={(choices ?? []).map((item) => ({ value: item.id, label: item.name }))}
						onchange={(event) => choose(event.currentTarget.value)}
					/>{/snippet}
			</Field>
			<nav aria-label={t('wazuh.title')}>
				<a href={link(agentsHref(connection.id))} aria-current={view === 'agents' ? 'page' : undefined}
					>{t('wazuh_agents.agents')}</a
				>
				<a
					href={link(agentsHref(connection.id, { view: 'suggestions' }))}
					aria-current={view === 'suggestions' && !device ? 'page' : undefined}
					>{t('wazuh_agents.suggestions')}</a
				>
				{#if can('device.view')}<a
						href={link(agentsHref(connection.id, { view: 'devices' }))}
						aria-current={view === 'devices' ? 'page' : undefined}
						>{t('wazuh_agents.coverage_without_agent')}</a
					>{/if}
			</nav>
			{#if view === 'suggestions' && device}<p>{t('wazuh_agents.reviewing_device', { id: device })}</p>{/if}
			{#key page.url.search}
				{#if view === 'suggestions'}<SuggestionsReview {connection} {device} />
				{:else if view === 'devices'}
					{#if can('device.view')}<DevicesWithoutAgent {connection} />{:else}<States
							message={t('errors.forbidden')}
						/>{/if}
				{:else}<AgentsList {connection} filters={agentFilters(params)} />{/if}
			{/key}
		{/if}
	</section>
{/if}

<style>
	.wazuh-list {
		display: grid;
		gap: var(--space-3);
		min-width: 0;
	}
	h2,
	p {
		margin: 0;
	}
	.wazuh-empty {
		display: grid;
		justify-items: start;
		gap: var(--space-3);
		padding-block: var(--space-4);
	}
	nav {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2) var(--space-4);
	}
	nav [aria-current] {
		color: var(--text);
		font-weight: 600;
	}
</style>
