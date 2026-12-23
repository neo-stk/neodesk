<!--
  A page of imported alerts: per row the time of its last alert, the
  level with its band, the Wazuh rule, the description, groups and MITRE
  ids, how often it repeated, and whether NeoDesk raised an alert from it.
  With `wide`, also the connection, the agent and the device (a button
  that opens the device's Security tab; "no device" for an unlinked agent).
  A row opens its details, with the alert's data as text and a link to the
  alert in the Wazuh dashboard when the connection has its address. Everything from
  Wazuh is shown as text; long values wrap, or are cut with the full value
  in the title.
-->
<script lang="ts">
	import type { ImportedAlert } from '#lib/api/wazuh-alerts.ts';
	import { openDeviceAt } from '#lib/devices/panel.svelte.ts';
	import { formatDuration, formatNumber } from '#lib/i18n/format.ts';
	import { t, tn } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Time from '#lib/ui/Time.svelte';
	import { wazuhAlertHref } from './agents.ts';
	import { dataText, levelBand, raiseText, ruleNameText } from './alerts.ts';

	let { alerts, wide = false }: { alerts: ImportedAlert[]; wide?: boolean } = $props();
</script>

<ul class="alerts">
	{#each alerts as alert (alert.id)}
		{@const band = levelBand(alert.level)}
		{@const data = dataText(alert.data)}
		{@const dashboard = wazuhAlertHref(alert)}
		<li>
			<details>
				<summary>
					<span class="level level-{band}"
						>{t('wazuh_alerts.level_value', { level: formatNumber(alert.level) })}
						<span class="band">{t(`wazuh_alerts.band_${band}`)}</span></span
					>
					<span class="description" title={alert.description}
						>{alert.description || alert.rule_id || '—'}</span
					>
					{#if alert.alert_count > 1}
						<span class="count">{tn('wazuh_alerts.times_one', 'wazuh_alerts.times', alert.alert_count)}</span>
					{/if}
					<span class="when"><Time value={alert.last_at || null} /></span>
				</summary>
				<dl>
					<div>
						<dt>{t('wazuh_alerts.rule')}</dt>
						<dd title={alert.rule_id}>{alert.rule_id || '—'}</dd>
					</div>
					<div>
						<dt>{t('wazuh_alerts.repeated')}</dt>
						<dd>
							{tn('wazuh_alerts.times_one', 'wazuh_alerts.times', alert.alert_count)}
							{#if alert.alert_count > 1}
								<span class="range"
									><Time value={alert.first_at || null} relative={false} seconds /><span aria-hidden="true"
										>–</span
									><span class="sr-only">{t('wazuh_alerts.until')}</span><Time
										value={alert.last_at || null}
										relative={false}
										seconds
									/></span
								>
							{/if}
						</dd>
					</div>
					<div>
						<dt>{t('wazuh_alerts.raise')}</dt>
						<dd>
							{#if alert.raised_by}
								{t('wazuh_alerts.raised_by', { rule: ruleNameText(alert.raised_by) })}
							{:else if alert.held_back}
								{t('wazuh_alerts.held_back', {
									rule: ruleNameText(alert.held_back.rule_name),
									duration: formatDuration(Math.max(1, Math.round(alert.held_back.after_ms / 1000)))
								})}
							{:else}
								{t(raiseText(alert))}
							{/if}
						</dd>
					</div>
					{#if alert.groups.length}
						<div>
							<dt>{t('wazuh_alerts.groups')}</dt>
							<dd class="clip" title={alert.groups.join(', ')}>{alert.groups.join(', ')}</dd>
						</div>
					{/if}
					{#if alert.mitre_ids.length}
						<div>
							<dt>{t('wazuh_alerts.mitre')}</dt>
							<dd class="clip" title={alert.mitre_ids.join(', ')}>{alert.mitre_ids.join(', ')}</dd>
						</div>
					{/if}
					{#if alert.about_neodesk}
						<div>
							<dt>{t('wazuh_alerts.about_neodesk')}</dt>
							<dd>{t(alert.own_event ? 'wazuh_alerts.own_event' : 'wazuh_alerts.other_neodesk')}</dd>
						</div>
					{/if}
					{#if wide}
						<div>
							<dt>{t('wazuh_agents.connection')}</dt>
							<dd class="clip" title={alert.connection_name}>
								{alert.connection_name || alert.connection_id}
							</dd>
						</div>
						<div>
							<dt>{t('wazuh_agents.agent')}</dt>
							<dd class="clip" title={alert.agent_name || alert.agent_id}>
								{alert.agent_name || alert.agent_id || '—'}
							</dd>
						</div>
						<div>
							<dt>{t('wazuh_alerts.device')}</dt>
							<dd>
								{#if alert.device_id}
									<Button
										size="sm"
										variant="ghost"
										title={alert.device_id}
										onclick={(e) => openDeviceAt(alert.device_id, 'security', { opener: e.currentTarget })}
										>{alert.device_id}</Button
									>
								{:else}
									{t('wazuh_alerts.no_device')}
								{/if}
							</dd>
						</div>
					{/if}
					<div>
						<dt>{t('wazuh_alerts.alert_id')}</dt>
						<dd class="clip" title={alert.alert_id}>{alert.alert_id || '—'}</dd>
					</div>
				</dl>
				{#if dashboard}<a class="dashboard" href={dashboard} target="_blank" rel="noopener noreferrer"
						>{t('wazuh_agents.open_dashboard')}</a
					>{/if}
				{#if data}
					<h5>{t('wazuh_alerts.data')}</h5>
					<pre>{data}</pre>
				{/if}
			</details>
		</li>
	{/each}
</ul>

<style>
	.alerts {
		list-style: none;
		padding: 0;
		margin: 0;
		display: grid;
		gap: var(--space-2);
		min-width: 0;
	}
	li {
		border-block-start: 1px solid var(--border);
		padding-block-start: var(--space-2);
		min-width: 0;
	}
	summary {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-1) var(--space-3);
		cursor: pointer;
		min-width: 0;
	}
	.description {
		flex: 1 1 12rem;
		min-width: 0;
		overflow-wrap: anywhere;
		font-weight: 600;
	}
	.when,
	.count,
	.band,
	dt,
	.range {
		color: var(--text-secondary);
	}
	.level {
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
	}
	.level-critical,
	.level-high {
		color: var(--danger);
	}
	.level-medium {
		color: var(--warning);
	}
	dl {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2) var(--space-4);
		margin: var(--space-2) 0 0;
	}
	dl > div {
		min-width: 0;
		max-inline-size: 100%;
	}
	dd {
		margin: 0;
	}
	.clip {
		max-inline-size: 24rem;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.range {
		display: block;
	}
	.dashboard {
		display: inline-block;
		margin-block-start: var(--space-2);
	}
	h5 {
		margin: var(--space-2) 0 var(--space-1);
		font-size: var(--text-sm);
	}
	pre {
		margin: 0;
		padding: var(--space-2);
		max-block-size: 20rem;
		overflow: auto;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		background: var(--bg-subtle);
		border-radius: var(--radius);
		font-family: var(--mono);
		font-size: var(--text-sm);
	}
</style>
