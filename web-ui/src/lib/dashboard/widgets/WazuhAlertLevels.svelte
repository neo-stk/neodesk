<!--
  Wazuh alerts by level: the imported alerts of the devices the account
  may see, by level band, for the last 24 hours and 7 days
  (GET /api/integrations/wazuh/alert-levels, device.security_view).
-->
<script lang="ts">
	import { getAlertLevels, type AlertLevels } from '#lib/api/wazuh-alerts.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { bandCount, bands } from '#lib/integrations/wazuh/alerts.ts';
	import { poll } from '#lib/state/live.ts';
	import States from '#lib/ui/States.svelte';
	import type { WidgetProps } from './types.ts';

	let { widget }: WidgetProps = $props();
	const uid = $props.id();

	let levels = $state.raw<AlertLevels>();
	let failed = $state(false);
	let retry = $state(0);
	$effect(() => {
		void retry;
		const request = new AbortController();
		failed = false;
		const stop = poll(
			async () => {
				try {
					const answer = await getAlertLevels(request.signal);
					if (request.signal.aborted) return;
					levels = answer;
					failed = false;
				} catch (error) {
					if (request.signal.aborted) return;
					failed = true;
					throw error;
				}
			},
			{ every: 60_000 }
		);
		return () => {
			request.abort();
			stop();
		};
	});
	const empty = $derived(
		!!levels && bands.every((band) => levels && bandCount(levels.last_week, band) === 0)
	);
</script>

<section class="section" aria-labelledby={uid}>
	<div class="section-head"><h2 id={uid}>{widget.title || t('wazuh_alerts.widget')}</h2></div>
	{#if failed}
		<States kind="error" message={t('errors.server_error')} onretry={() => retry++} />
	{:else if !levels}
		<States kind="loading" />
	{:else if empty}
		<States message={t('wazuh_alerts.widget_empty')} />
	{:else}
		<table>
			<caption class="sr-only">{t('wazuh_alerts.by_level')}</caption>
			<thead>
				<tr>
					<th scope="col">{t('wazuh_alerts.level')}</th>
					<th scope="col">{t('wazuh_alerts.last_day')}</th>
					<th scope="col">{t('wazuh_alerts.last_week')}</th>
				</tr>
			</thead>
			<tbody>
				{#each bands as band (band)}
					<tr>
						<th scope="row">{t(`wazuh_alerts.band_${band}`)}</th>
						<td>{formatNumber(bandCount(levels.last_day, band))}</td>
						<td>{formatNumber(bandCount(levels.last_week, band))}</td>
					</tr>
				{/each}
			</tbody>
		</table>
		<p class="bands">{t('wazuh_alerts.bands_help')}</p>
	{/if}
</section>

<style>
	table {
		border-collapse: collapse;
		inline-size: 100%;
	}
	th,
	td {
		padding: var(--space-1) var(--space-2) var(--space-1) 0;
		text-align: start;
		font-variant-numeric: tabular-nums;
		border-block-end: 1px solid var(--border);
	}
	thead th,
	tbody th {
		color: var(--text-secondary);
		font-weight: 400;
	}
	td,
	thead th:not(:first-child) {
		text-align: end;
	}
	.bands {
		margin: 0;
		color: var(--text-secondary);
		font-size: var(--text-sm);
	}
</style>
