<!--
  Activity and outgoing delivery log for a ticket sync connection:
  - Activity tab: inbound/outbound sync events (time, source, action, ticket, outcome, detail).
  - Outgoing deliveries tab: integration queue deliveries with DeliveryFacts and redeliver.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import {
		getDelivery,
		redeliver,
		type Delivery,
		type DeliveryDetail
	} from '#lib/api/integrations.ts';
	import {
		listTicketSyncDeliveries,
		listTicketSyncLog,
		type LogEntry,
		type TicketSyncConnection
	} from '#lib/api/ticket-sync.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import CodeBlock from '#lib/ui/CodeBlock.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Tabs from '#lib/ui/Tabs.svelte';
	import Time from '#lib/ui/Time.svelte';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import DeliveryFacts from '../DeliveryFacts.svelte';
	import { DELIVERY_LIMIT, deliveryTone, durationText, mayRedeliver, prettyJson } from '../webhooks.ts';
	import { deliveryStatusLabel, eventLabel } from '../words.ts';

	let {
		connection,
		onclose
	}: {
		connection: TicketSyncConnection;
		onclose: () => void;
	} = $props();

	let tab = $state('activity');
	let entries = $state.raw<LogEntry[] | null>(null);
	let deliveries = $state.raw<Delivery[] | null>(null);
	let loadError = $state('');
	let loading = $state(false);
	let openId = $state('');
	let detail = $state.raw<DeliveryDetail | null>(null);
	let detailError = $state('');
	let busy = $state(false);

	const errText = (err: unknown) =>
		err instanceof Error && err.message ? err.message : t('errors.server_error');

	async function load() {
		loading = true;
		try {
			const [logRows, delRows] = await Promise.all([
				listTicketSyncLog(connection.id, 100),
				listTicketSyncDeliveries(connection.id, DELIVERY_LIMIT)
			]);
			entries = logRows;
			deliveries = delRows;
			loadError = '';
		} catch (err) {
			loadError = errText(err);
		} finally {
			loading = false;
		}
	}

	$effect(() => untrack(() => void load()));

	async function showDelivery(d: Delivery) {
		openId = d.id;
		detail = null;
		detailError = '';
		try {
			const got = await getDelivery(d.id);
			if (openId === d.id) detail = got;
		} catch (err) {
			if (openId === d.id) detailError = errText(err);
		}
	}

	async function again(d: Delivery) {
		if (busy) return;
		busy = true;
		try {
			const queued = await redeliver(d.id);
			toast.success(tf('webhooks.redelivered', 'Queued again. It goes out within a few seconds.'));
			deliveries = (deliveries ?? []).map((r) => (r.id === queued.id ? queued : r));
			if (detail?.delivery.id === queued.id) detail = { ...detail, delivery: queued };
		} catch (err) {
			toast.error(errText(err));
		} finally {
			busy = false;
		}
	}

	function sourceLabel(src: string): string {
		if (src === 'event') return t('ticketsync.source_event');
		if (src === 'webhook') return t('ticketsync.source_webhook');
		if (src === 'poll') return t('ticketsync.source_poll');
		if (src === 'manual') return t('ticketsync.source_manual');
		return src;
	}

	function outcomeLabel(outcome: string): string {
		if (outcome === 'ok') return t('ticketsync.outcome_ok');
		if (outcome === 'skipped') return t('ticketsync.outcome_skipped');
		if (outcome === 'failed') return t('ticketsync.outcome_failed');
		return outcome;
	}

	function outcomeTone(outcome: string): 'good' | 'neutral' | 'danger' {
		if (outcome === 'ok') return 'good';
		if (outcome === 'failed') return 'danger';
		return 'neutral';
	}

	const tabs = $derived([
		{ id: 'activity', label: t('ticketsync.log_tab_activity') },
		{ id: 'deliveries', label: t('ticketsync.log_tab_deliveries') }
	]);

	const activityColumns = $derived<Column<LogEntry>[]>([
		{ id: 'at', label: tf('mailintake.col_time', 'Time'), cell: timeCell },
		{ id: 'source', label: t('ticketsync.col_source'), cell: sourceCell },
		{ id: 'action', label: t('ticketsync.col_action'), cell: actionCell, primary: true },
		{ id: 'ticket', label: t('ticketsync.col_ticket'), cell: ticketCell },
		{ id: 'outcome', label: tf('mailintake.col_outcome', 'Outcome'), cell: outcomeCell },
		{ id: 'detail', label: t('ticketsync.col_detail'), cell: detailCell }
	]);

	const deliveryColumns = $derived<Column<Delivery>[]>([
		{ id: 'status', label: tf('webhooks.delivery_status', 'Status'), cell: statusCell, primary: true },
		{ id: 'event', label: tf('webhooks.delivery_event', 'Event'), cell: eventCell },
		{ id: 'attempts', label: tf('webhooks.delivery_attempts', 'Attempts'), cell: attemptsCell, align: 'num' },
		{ id: 'http', label: tf('webhooks.delivery_http', 'HTTP status'), cell: httpCell, align: 'num' },
		{ id: 'when', label: tf('webhooks.delivery_when', 'Last attempt'), cell: whenCell },
		{ id: 'duration', label: tf('webhooks.delivery_duration', 'Duration'), cell: durationCell, align: 'num' }
	]);
</script>

{#snippet timeCell(e: LogEntry)}<Time value={e.at} />{/snippet}
{#snippet sourceCell(e: LogEntry)}{sourceLabel(e.source)}{/snippet}
{#snippet actionCell(e: LogEntry)}{e.action}{/snippet}
{#snippet ticketCell(e: LogEntry)}{e.ticket_id > 0
		? e.remote_id
			? `#${e.ticket_id} → #${e.remote_id}`
			: `#${e.ticket_id}`
		: e.remote_id
			? `#${e.remote_id}`
			: '–'}{/snippet}
{#snippet outcomeCell(e: LogEntry)}<Status tone={outcomeTone(e.outcome)} label={outcomeLabel(e.outcome)} />{/snippet}
{#snippet detailCell(e: LogEntry)}{e.detail || '–'}{/snippet}

{#snippet statusCell(d: Delivery)}<Status
		tone={deliveryTone(d.status)}
		label={deliveryStatusLabel(d.status)}
	/>{/snippet}
{#snippet eventCell(d: Delivery)}<span title={d.event_type}>{eventLabel(d.event_type)}</span>{/snippet}
{#snippet attemptsCell(d: Delivery)}{formatNumber(d.attempts)}{/snippet}
{#snippet httpCell(d: Delivery)}{d.last_status ? String(d.last_status) : '–'}{/snippet}
{#snippet whenCell(d: Delivery)}<Time value={d.updated_at || d.created_at} />{/snippet}
{#snippet durationCell(d: Delivery)}{d.attempts ? durationText(d.duration_ms) : '–'}{/snippet}

<Sheet title={t('ticketsync.log_title', { name: connection.name })} wide class="ticketsync-log" {onclose}>
	{#if loadError && !entries}
		<States kind="error" message={loadError} onretry={() => void load()} />
	{:else if !entries || !deliveries}
		<States kind="loading" />
	{:else}
		<div class="log-head">
			<Tabs {tabs} bind:value={tab} label={t('ticketsync.action_log')} />
			<Button size="sm" icon={ICONS.refresh} busy={loading} onclick={() => void load()}
				>{t('common.refresh')}</Button
			>
		</div>
		{#if tab === 'activity'}
			<Table
				rows={entries}
				columns={activityColumns}
				key={(e) => e.id}
				label={t('ticketsync.log_tab_activity')}
				emptyText={t('ticketsync.log_empty')}
			/>
		{:else}
			<Table
				rows={deliveries}
				columns={deliveryColumns}
				key={(d) => d.id}
				label={t('ticketsync.log_tab_deliveries')}
				onrowclick={(d) => void showDelivery(d)}
				rowClass={(d) => d.id === openId && 'is-selected'}
				emptyText={t('ticketsync.log_empty')}
			/>
			{#if openId}
				<section class="log-detail" aria-label={tf('webhooks.delivery', 'Delivery')}>
					{#if detailError}
						<States kind="error" message={detailError} />
					{:else if !detail}
						<States kind="loading" />
					{:else}
						<div class="detail-head">
							<h3>{eventLabel(detail.delivery.event_type)}</h3>
							{#if mayRedeliver(detail.delivery)}
								<Button
									size="sm"
									icon={ICONS.retry}
									{busy}
									onclick={() => detail && void again(detail.delivery)}
									>{tf('webhooks.redeliver', 'Redeliver')}</Button
								>
							{/if}
						</div>
						<DeliveryFacts delivery={detail.delivery} />
						<CodeBlock
							title={detail.payload
								? tf('webhooks.delivery_body', 'Body as sent')
								: tf('webhooks.delivery_event_data', 'The event')}
							code={prettyJson(detail.payload ?? detail.event)}
						/>
					{/if}
				</section>
			{/if}
		{/if}
	{/if}
	{#snippet footer()}
		<Button variant="primary" onclick={onclose}>{t('common.close')}</Button>
	{/snippet}
</Sheet>

<style>
	.log-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2);
		margin-bottom: var(--space-3);
	}
	.log-detail {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		margin-top: var(--space-5);
		padding-top: var(--space-4);
		border-top: 1px solid var(--rule);
	}
	.detail-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2);
	}
	.detail-head h3 {
		margin: 0;
		font-size: var(--text-md);
	}
</style>
