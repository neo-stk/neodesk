<script lang="ts">
	import { tick } from 'svelte';
	import type { StateListTarget } from '#lib/api/wazuh-state.ts';
	import AgentAlerts from '#lib/integrations/wazuh/AgentAlerts.svelte';
	import AgentDeviceState from '#lib/integrations/wazuh/AgentDeviceState.svelte';
	import AgentJobs from '#lib/integrations/wazuh/AgentJobs.svelte';
	import DeviceAlertsList from '#lib/integrations/wazuh/DeviceAlertsList.svelte';
	import DeviceStateList from '#lib/integrations/wazuh/DeviceStateList.svelte';
	import { earlierClientPolicy, stillLinked } from '#lib/integrations/wazuh/device-state.ts';
	import type { DeviceAgents } from '#lib/api/wazuh.ts';
	import { i18n, t, tn } from '#lib/i18n/i18n.svelte.ts';
	import AgentStatus from '#lib/integrations/wazuh/AgentStatus.svelte';
	import Time from '#lib/ui/Time.svelte';
	import { agentsHref, wazuhDashboardHref } from '#lib/integrations/wazuh/agents.ts';
	import { link } from '#lib/nav.ts';
	import { can, canWrite } from '#lib/state/session.svelte.ts';
	import Facts from '#lib/ui/Facts.svelte';
	import Button from '#lib/ui/Button.svelte';
	import ActiveResponseDialog from '#lib/integrations/wazuh/ActiveResponseDialog.svelte';

	let {
		id,
		agents,
		states = [],
		onreview,
		onreload
	}: {
		id: string;
		agents: DeviceAgents['agents'];
		/** The device's agent per connection: its jobs and rollout state */
		states?: DeviceAgents['agent_states'];
		onreview: (href: string) => void;
		onreload: () => void;
	} = $props();
	type Agent = DeviceAgents['agents'][number];
	let list = $state.raw<{ target: StateListTarget; label?: string; opener: HTMLElement }>();
	/** The open list of a linked agent's imported alerts */
	let alertList = $state.raw<{ connection: string; opener: HTMLElement }>();
	let source = $state.raw<Agent>();
	let summary = $state<HTMLElement>();
	const admin = $derived(canWrite('server.config'));
	/** Wazuh's active response needs device.isolate (routes/wazuh/active_response.go) */
	const canRespond = $derived(canWrite('device.isolate'));
	let responding = $state.raw<Agent>();
	const connections = $derived(
		agents.map((agent) => ({ value: agent.connection_id, label: agent.connection_name }))
	);
	// The summary reloads every minute; an open list notices when its agent is gone
	const changed = $derived(!!source && !stillLinked(agents, source));

	function openList(agent: Agent, target: StateListTarget, opener: HTMLElement, label?: string) {
		source = agent;
		list = { target, opener, label };
	}

	async function closeList() {
		const opener = list?.opener ?? alertList?.opener;
		list = undefined;
		alertList = undefined;
		source = undefined;
		await tick();
		if (opener?.isConnected) opener.focus();
		else summary?.focus();
	}
	// The list of an earlier version's results says so in its title
	function scaListLabel(agent: Agent, policyID: string, label?: string) {
		const name =
			agent.state?.sca?.policies.find((policy) => policy.id === policyID)?.name || label || policyID;
		return agent.state && earlierClientPolicy(agent.state, policyID)
			? t('wazuh_state.client_policy_earlier_label', { name })
			: name;
	}
	const reviewHref = $derived(link(agentsHref('', { view: 'suggestions', device: id })));
</script>

{#if alertList}
	<DeviceAlertsList
		{id}
		connection={alertList.connection}
		connections={connections.filter((c) => agents.some((a) => a.connection_id === c.value && a.alerts))}
		onselect={(connection) => alertList && (alertList = { ...alertList, connection })}
		onclose={closeList}
	/>
{/if}
{#if list && source}
	<DeviceStateList
		{id}
		target={list.target}
		label={list.target.kind === 'sca' ? scaListLabel(source, list.target.policy, list.label) : list.label}
		connection={source.connection_id}
		{connections}
		{admin}
		{changed}
		onselect={(id) => {
			source = agents.find((agent) => agent.connection_id === id) ?? source;
		}}
		onclose={closeList}
		onreload={() => {
			void closeList();
			onreload();
		}}
	/>
{/if}
{#if responding}
	<ActiveResponseDialog
		device={id}
		connection={responding.connection_id}
		agentName={responding.name || responding.agent_id}
		onclose={() => (responding = undefined)}
	/>
{/if}
<div class="summary" hidden={!!list || !!alertList} tabindex="-1" bind:this={summary}>
	{#if states.length}
		<AgentJobs {id} {states} onchange={onreload} />
	{/if}
	{#if !agents.length}
		<div class="unlinked">
			<p>{t('wazuh_agents.no_link')}</p>
			{#if can('server.config')}
				<a
					href={reviewHref}
					onclick={(event) => {
						if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey)
							return;
						event.preventDefault();
						onreview(reviewHref);
					}}>{t('wazuh_agents.review_device')}</a
				>
			{/if}
		</div>
	{:else}
		{#each agents as agent (`${agent.connection_id}:${agent.agent_id}`)}
			{@const dashboard = wazuhDashboardHref(agent.dashboard_url, agent.agent_id)}
			{#snippet state()}<AgentStatus status={agent.status} />{/snippet}
			{#snippet version()}
				{agent.version || '—'}
				{#if agent.outdated}<span class="version-note">{t('wazuh_agents.older')}</span>{/if}
			{/snippet}
			{#snippet contact()}<Time
					value={agent.last_keepalive_at || null}
					relativeLocale={i18n.lang}
					seconds
				/>{/snippet}
			{#snippet linked()}
				{t(`wazuh_agents.link_${agent.link_kind}`)}
				{#if agent.linked_by}<span class="version-note"
						>{t('wazuh_agents.by', { name: agent.linked_by })}</span
					>{/if}
			{/snippet}
			{#snippet groups()}
				<span class="truncate" title={agent.groups.join(', ')}>
					{agent.groups.slice(0, 2).join(', ') || '—'}{#if agent.groups.length > 2}
						{tn(
							'customfields.tags_more_values',
							'customfields.tags_more_values',
							agent.groups.length - 2
						)}{/if}
				</span>
			{/snippet}
			<section class="agent-details">
				<h3 class="truncate agent-name" title={agent.name || agent.agent_id}>
					{agent.name || agent.agent_id}
				</h3>
				<Facts
					items={[
						{ label: t('wazuh_agents.agent_id'), value: agent.agent_id },
						{ label: t('wazuh_agents.state'), value: state },
						{ label: t('wazuh.version'), value: version },
						{ label: t('wazuh_agents.groups'), value: groups },
						{ label: t('wazuh_agents.last_contact'), value: contact },
						{ label: t('wazuh_agents.link'), value: linked },
						{ label: t('wazuh_agents.connection'), value: agent.connection_name }
					]}
				/>
				{#if dashboard}<a href={dashboard} target="_blank" rel="noopener noreferrer"
						>{t('wazuh_agents.open_dashboard')}</a
					>{/if}
				{#if canRespond}
					<div class="ar-action">
						<Button flush onclick={() => (responding = agent)}>{t('auto_response.ar_open')}</Button>
					</div>
				{/if}
				{#if agent.alerts}
					<AgentAlerts
						alerts={agent.alerts}
						onopen={(opener) => (alertList = { connection: agent.connection_id, opener })}
					/>
				{/if}
				{#if agent.state}
					<AgentDeviceState
						state={agent.state}
						platform={agent.os.platform}
						{admin}
						onopen={(target, opener, label) => openList(agent, target, opener, label)}
					/>
				{/if}
			</section>
		{/each}
	{/if}
</div>

<style>
	.unlinked {
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.truncate {
		display: block;
		max-inline-size: 100%;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.summary:not([hidden]) {
		display: grid;
		gap: var(--space-4);
	}
	.agent-details {
		display: grid;
		min-width: 0;
		gap: var(--space-3);
	}
	.agent-name {
		margin: 0;
		font-size: var(--text-md);
	}
	p {
		margin: 0 0 var(--space-2);
	}
	.ar-action {
		--flush-start-gutter: calc(var(--control-pad-x) + 1px);
	}
	.version-note {
		display: block;
		color: var(--text-secondary);
	}
</style>
