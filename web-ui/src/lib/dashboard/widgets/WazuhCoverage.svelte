<!--
  Wazuh coverage. An account with the server settings sees one connection
  (the widget's setting) with links to its agents; any other account that
  sees security data the devices it may see, over all connections it reads.
-->
<script lang="ts">
	import { getAgentCoverage, getDeviceCoverage, type Connection } from '#lib/api/wazuh.ts';
	import { poll } from '#lib/state/live.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t, tn } from '#lib/i18n/i18n.svelte.ts';
	import {
		activeAgentConnections,
		agentsHref,
		coverageConnection,
		coverageHref,
		coverageItems,
		countParts,
		deviceCounts,
		type CoverageItem
	} from '#lib/integrations/wazuh/agents.ts';
	import { link } from '#lib/nav.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import States from '#lib/ui/States.svelte';
	import type { WidgetProps } from './types.ts';

	let { widget }: WidgetProps = $props();
	const uid = $props.id();
	const metrics: CoverageItem[] = ['linked', 'without_agent', 'disconnected', 'outdated'];
	let connection = $state.raw<Connection>();
	let counts = $state.raw<Partial<Record<CoverageItem, number>>>();
	let failed = $state(false);
	let loaded = $state(false);
	let retry = $state(0);
	const selected = $derived(widget.config?.connection);
	const byConnection = $derived(can('server.config'));

	$effect(() => {
		void retry;
		const id = selected;
		const whole = byConnection;
		const request = new AbortController();
		connection = undefined;
		counts = undefined;
		failed = false;
		loaded = false;
		const stop = poll(
			async () => {
				try {
					if (!whole) {
						const devices = await getDeviceCoverage(request.signal);
						if (request.signal.aborted) return;
						counts = deviceCounts(devices);
						failed = false;
						return;
					}
					const next = coverageConnection(await activeAgentConnections(request.signal), id);
					const answer = next && coverageItems(await getAgentCoverage(next.id, request.signal));
					if (request.signal.aborted) return;
					connection = next;
					counts = answer;
					failed = false;
				} catch (error) {
					if (request.signal.aborted) return;
					failed = true;
					throw error;
				} finally {
					if (!request.signal.aborted) loaded = true;
				}
			},
			{ every: 60_000 }
		);
		return () => {
			request.abort();
			stop();
		};
	});
</script>

{#snippet sentence(parts: ReturnType<typeof countParts>)}{parts.before}<strong class:lead={parts.lead}
		>{parts.number}</strong
	>{parts.after}{/snippet}

<section class="section" aria-labelledby={uid}>
	<div class="section-head">
		<h2 id={uid}>
			{widget.title || t('wazuh_agents.coverage_widget')}{connection ? ` · ${connection.name}` : ''}
		</h2>
		{#if connection}<a href={link(agentsHref(connection.id))}>{t('wazuh_agents.agents')}</a>{/if}
	</div>
	{#if counts}
		<ul>
			{#each metrics as metric (metric)}
				{@const n = counts[metric] ?? 0}
				{@const parts = countParts(
					tn(`wazuh_agents.count_${metric}_one`, `wazuh_agents.count_${metric}_many`, n),
					formatNumber(n)
				)}
				<li>
					{#if connection && (metric !== 'without_agent' || can('device.view'))}
						<a href={link(coverageHref(connection.id, metric))}>{@render sentence(parts)}</a>
					{:else}{@render sentence(parts)}{/if}
				</li>
			{/each}
		</ul>
	{:else if failed}
		<States kind="error" message={t('errors.server_error')} onretry={() => (retry += 1)} />
	{:else if loaded}
		<p>{t('wazuh_agents.connection_unavailable')}</p>
	{:else}
		<States kind="loading" />
	{/if}
</section>

<style>
	ul {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: var(--space-3);
		padding: 0;
		margin: 0;
		list-style: none;
	}
	li strong {
		font-variant-numeric: tabular-nums;
	}
	li strong.lead {
		display: block;
		font-size: var(--text-xl);
	}
</style>
