<!--
  The connection's alert import (GET/PATCH …/alert-import): the switch,
  the lowest level, the days kept, the backfill and the reach, each with
  what it does and its limits. Switching the import on asks first. Under
  the form, the reader's state in one sentence with what an admin can do,
  and its numbers. Read now runs one poll and says what that run did; the
  result goes when the block reloads.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import {
		getAlertImport,
		importLimits,
		pollAlertsNow,
		updateAlertImport,
		type AlertImport,
		type AlertPollResult,
		type ImportSetting
	} from '#lib/api/wazuh-alerts.ts';
	import type { Connection } from '#lib/api/wazuh.ts';
	import { formatDateTime, formatDuration, formatNumber } from '#lib/i18n/format.ts';
	import { i18n, t } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { canWrite } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Facts from '#lib/ui/Facts.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import States from '#lib/ui/States.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import Time from '#lib/ui/Time.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import {
		alertsHref,
		importChanges,
		importInputs,
		importValues,
		invalidSettings,
		MAX_STORED_ALERTS,
		pollCounts,
		pollOutcome,
		settingKeys,
		stateView,
		switchesOn,
		type ImportValues
	} from './alerts.ts';

	let { connection, onchange }: { connection: Connection; onchange?: () => void } = $props();

	const uid = $props.id();
	let stored = $state.raw<AlertImport>();
	let values = $state<ImportValues>({
		enabled: false,
		min_level: 7,
		keep_days: 30,
		backfill_hours: 0,
		reach_minutes: 60
	});
	let loadError = $state('');
	let saveError = $state('');
	let invalid = $state.raw<ImportSetting[]>([]);
	let busy = $state(false);
	let polling = $state(false);
	let pollError = $state('');
	let run = $state.raw<AlertPollResult>();
	let retry = $state(0);
	let lifetime: AbortController | undefined;

	const disabled = $derived(
		!canWrite('server.config') || connection.orphaned || connection.setup_running || busy || polling
	);
	const body = $derived(stored ? importChanges(stored, values) : null);
	const current = $derived(stored ? stateView(stored.state) : undefined);
	const messageOf = (error: unknown) =>
		error instanceof Error && error.message ? error.message : t('errors.server_error');

	function take(next: AlertImport) {
		stored = next;
		values = importValues(next);
		invalid = [];
	}

	/** Takes a newer state from the server and keeps what the form has unsaved */
	function refresh(next: AlertImport) {
		if (stored && importChanges(stored, values)) stored = next;
		else take(next);
	}

	async function load(signal: AbortSignal) {
		loadError = '';
		try {
			const next = await getAlertImport(connection.id, signal);
			if (!signal.aborted) refresh(next);
		} catch (error) {
			if (!signal.aborted) loadError = messageOf(error);
		}
	}

	// What the reader's state depends on in the connection: a change made
	// in another block (the agents sync, the group, the indexer) is read
	// again, or the block would go on saying what was true before it
	const readerInputs = $derived(importInputs(connection));

	$effect(() => {
		void retry;
		void readerInputs;
		const request = new AbortController();
		lifetime = request;
		untrack(() => void load(request.signal));
		return () => request.abort();
	});

	async function save(event: SubmitEvent) {
		event.preventDefault();
		if (disabled || !stored) return;
		saveError = '';
		invalid = invalidSettings(values);
		if (invalid.length) {
			document.getElementById(`${uid}-${invalid[0]}`)?.focus();
			return;
		}
		const change = importChanges(stored, values);
		if (!change) return;
		if (
			switchesOn(stored, values) &&
			!(await confirm({
				title: t('wazuh_alerts.switch_on_title'),
				message: t('wazuh_alerts.switch_on_help'),
				confirmLabel: t('wazuh_alerts.switch_on')
			}))
		)
			return;
		busy = true;
		try {
			take(await updateAlertImport(connection.id, change));
			run = undefined;
			// The connection list's link to the imported alerts follows the switch
			if (change.enabled !== undefined) onchange?.();
		} catch (error) {
			saveError = messageOf(error);
		} finally {
			busy = false;
		}
	}

	async function pollNow() {
		if (polling || !stored) return;
		polling = true;
		pollError = '';
		run = undefined;
		const signal = lifetime?.signal;
		try {
			const result = await pollAlertsNow(connection.id, signal);
			if (signal?.aborted) return;
			run = result;
			const next = await getAlertImport(connection.id, signal);
			if (!signal?.aborted) refresh(next);
		} catch (error) {
			if (!signal?.aborted) pollError = messageOf(error);
		} finally {
			polling = false;
		}
	}

	function reload() {
		run = undefined;
		pollError = '';
		retry += 1;
	}

	const hints: Record<ImportSetting, string> = {
		min_level: 'wazuh_alerts.min_level_hint',
		keep_days: 'wazuh_alerts.keep_days_hint',
		backfill_hours: 'wazuh_alerts.backfill_hint',
		reach_minutes: 'wazuh_alerts.reach_hint'
	};
	const labels: Record<ImportSetting, string> = {
		min_level: 'wazuh_alerts.min_level',
		keep_days: 'wazuh_alerts.keep_days',
		backfill_hours: 'wazuh_alerts.backfill',
		reach_minutes: 'wazuh_alerts.reach'
	};
	const seconds = (n: number) => formatDuration(Math.round(n));
</script>

<FormSection title={t('wazuh_alerts.title')} id="wazuh-alert-import">
	{#if loadError}
		<States kind="error" message={loadError} onretry={reload} />
	{:else if !stored}
		<States kind="loading" />
	{:else}
		<form onsubmit={save} novalidate>
			<Switch
				label={t('wazuh_alerts.enabled')}
				hint={t('wazuh_alerts.enabled_hint')}
				{disabled}
				bind:checked={values.enabled}
			/>
			<div class="settings">
				{#each settingKeys as key (key)}
					{@const [min, max] = importLimits[key]}
					<Field
						id="{uid}-{key}"
						label={t(labels[key])}
						hint={t(hints[key], {
							min: formatNumber(min),
							max: formatNumber(max),
							cap: formatNumber(MAX_STORED_ALERTS)
						})}
						error={invalid.includes(key)
							? t('wazuh_alerts.out_of_range', { min: formatNumber(min), max: formatNumber(max) })
							: undefined}
						width="short"
					>
						{#snippet children(f)}
							<Input {...f} type="number" step={1} {min} {max} {disabled} bind:value={values[key]} />
						{/snippet}
					</Field>
				{/each}
			</div>
			<div class="buttons">
				{#if body}<Button type="submit" variant="primary" {disabled} {busy}>{t('actions.save')}</Button>{/if}
			</div>
		</form>
		{#if saveError}<Notice tone="danger" message={saveError} />{/if}

		<div class="state" aria-live="polite">
			{#if current}
				<Notice tone={current.tone} message={t(current.key)} />
				{#if current.since && stored.stalled_since_at}
					<p>
						{t('wazuh_alerts.stalled_since')}
						<Time value={stored.stalled_since_at} relativeLocale={i18n.lang} />
					</p>
				{/if}
				{#if current.reason && (stored.reason || stored.last_error)}
					<p class="reason" lang="en" title={stored.reason || stored.last_error}>
						{stored.reason || stored.last_error}
					</p>
				{/if}
			{/if}
		</div>

		{#if stored.state !== 'off' || stored.row_count > 0}
			<Facts
				items={[
					{ label: t('wazuh_alerts.last_run'), value: lastRun },
					{ label: t('wazuh_alerts.read_up_to'), value: readUpTo },
					...(stored.lag_seconds >= 1
						? [{ label: t('wazuh_alerts.lag'), value: seconds(stored.lag_seconds) }]
						: []),
					...(stored.reread_lag_seconds >= 1
						? [{ label: t('wazuh_alerts.reread_lag'), value: seconds(stored.reread_lag_seconds) }]
						: []),
					{ label: t('wazuh_alerts.stored'), value: formatNumber(stored.row_count) },
					{ label: t('wazuh_alerts.imported'), value: formatNumber(stored.imported_count) },
					{ label: t('wazuh_alerts.about_neodesk'), value: formatNumber(stored.about_neodesk_count) },
					{ label: t('wazuh_alerts.run_raised'), value: formatNumber(stored.raised_count) },
					...(stored.pending_count > 0
						? [{ label: t('wazuh_alerts.pending'), value: formatNumber(stored.pending_count) }]
						: []),
					...(stored.work_failed_count > 0
						? [{ label: t('wazuh_alerts.work_failed'), value: formatNumber(stored.work_failed_count) }]
						: [])
				]}
			/>
		{/if}

		{#if stored.capped_at}
			<p class="capped">
				{t('wazuh_alerts.capped', {
					time: formatDateTime(stored.capped_at),
					max: formatNumber(MAX_STORED_ALERTS)
				})}
			</p>
		{/if}

		<div class="buttons">
			{#if current?.poll && stored.enabled}
				<Button flush busy={polling} disabled={disabled || polling} onclick={pollNow}
					>{t('wazuh_alerts.read_now')}</Button
				>
			{/if}
			<Button onclick={reload} disabled={polling}>{t('actions.refresh')}</Button>
			{#if stored.row_count > 0}
				<a href={link(alertsHref({ connection_id: connection.id }))}>{t('wazuh_alerts.show_imported')}</a>
			{/if}
		</div>
		<div aria-live="polite" id="{uid}-run">
			{#if pollError}
				<Notice tone="danger" message={pollError} />
			{:else if run}
				{@const counts = pollCounts(run)}
				<div class="run">
					<p>{t(pollOutcome(run))}</p>
					{#if counts.length}
						<dl>
							{#each counts as [key, n] (key)}
								<div>
									<dt>{t(key)}</dt>
									<dd>{formatNumber(n)}</dd>
								</div>
							{/each}
						</dl>
					{:else}
						<p>{t('wazuh_alerts.poll_nothing')}</p>
					{/if}
					{#if run.error || run.stalled || run.not_reading}
						<p class="reason" lang="en">{run.error || run.stalled || run.not_reading}</p>
					{/if}
				</div>
			{/if}
		</div>
	{/if}
</FormSection>

{#snippet lastRun()}<Time
		value={stored?.last_run_at || null}
		relativeLocale={i18n.lang}
		seconds
		empty={t('wazuh_agents.sync_never')}
	/>{/snippet}
<!-- Caught up, the position is the newest alert there is: the time
     since it isn't a delay, so it doesn't read like one next to the lag -->
{#snippet readUpTo()}{#if stored?.state === 'ok' && stored.read_up_to_at}{t('wazuh_alerts.nothing_newer', {
			time: formatDateTime(stored.read_up_to_at)
		})}{:else}<Time value={stored?.read_up_to_at || null} empty={t('wazuh_alerts.not_yet')} />{/if}{/snippet}

<style>
	form,
	.state,
	.run {
		display: grid;
		gap: var(--space-2);
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.settings,
	.buttons {
		--flush-start-gutter: calc(var(--control-pad-x) + 1px);
		display: flex;
		flex-wrap: wrap;
		align-items: start;
		gap: var(--space-2) var(--space-4);
	}
	.settings > :global(.form-group) {
		flex: 1 1 14rem;
		min-width: 0;
		margin: 0;
	}
	.buttons {
		align-items: center;
	}
	p,
	dl,
	dd {
		margin: 0;
	}
	dl {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-4);
	}
	dt {
		color: var(--text-secondary);
	}
	.reason {
		color: var(--text-secondary);
		overflow-wrap: anywhere;
	}
	.capped {
		margin: 0;
		color: var(--text-secondary);
	}
</style>
