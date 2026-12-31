<!--
  The delivery log of a webhook or notification channel: its newest deliveries (status, event,
  attempts, HTTP status, time, duration), kept 30 days. A row opens the
  delivery below the list: its facts, the receiver's answer and the event
  it carried, with Redeliver, which queues it again at once. Refresh
  loads the list again; a redelivered row comes back as waiting.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import {
		getDelivery,
		listDeliveries,
		redeliver,
		type Delivery,
		type DeliveryDetail,
		type Target
	} from '#lib/api/integrations.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import CodeBlock from '#lib/ui/CodeBlock.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Time from '#lib/ui/Time.svelte';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import DeliveryFacts from './DeliveryFacts.svelte';
	import { DELIVERY_LIMIT, deliveryTone, durationText, mayRedeliver, prettyJson } from './webhooks.ts';
	import { deliveryStatusLabel, eventLabel } from './words.ts';
	import { errorText } from '#lib/util/error-text.ts';

	let {
		target,
		destination,
		onclose
	}: {
		target: Target;
		/** Where the deliveries went: a webhook's host, a channel's service */
		destination: string;
		onclose: () => void;
	} = $props();

	const errText = (err: unknown) => errorText(err, t('errors.server_error'));

	let rows = $state.raw<Delivery[] | null>(null);
	let failed = $state('');
	let loading = $state(false);

	async function load() {
		loading = true;
		try {
			rows = await listDeliveries(target.id, DELIVERY_LIMIT);
			failed = '';
		} catch (err) {
			failed = errText(err);
		} finally {
			loading = false;
		}
	}
	$effect(() => untrack(() => void load()));

	let openId = $state('');
	let detail = $state.raw<DeliveryDetail | null>(null);
	let detailError = $state('');
	let busy = $state(false);

	async function show(d: Delivery) {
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
			rows = (rows ?? []).map((r) => (r.id === queued.id ? queued : r));
			if (detail?.delivery.id === queued.id) detail = { ...detail, delivery: queued };
		} catch (err) {
			toast.error(errText(err));
		} finally {
			busy = false;
		}
	}

	const body = $derived(detail ? prettyJson(detail.payload ?? detail.event) : '');

	const columns = $derived<Column<Delivery>[]>([
		{ id: 'status', label: tf('webhooks.delivery_status', 'Status'), cell: statusCell, primary: true },
		{ id: 'event', label: tf('webhooks.delivery_event', 'Event'), cell: eventCell },
		{ id: 'attempts', label: tf('webhooks.delivery_attempts', 'Attempts'), cell: attemptsCell, align: 'num' },
		{ id: 'http', label: tf('webhooks.delivery_http', 'HTTP status'), cell: httpCell, align: 'num' },
		{ id: 'when', label: tf('webhooks.delivery_when', 'Last attempt'), cell: whenCell },
		{ id: 'duration', label: tf('webhooks.delivery_duration', 'Duration'), cell: durationCell, align: 'num' }
	]);
</script>

{#snippet statusCell(d: Delivery)}<Status
		tone={deliveryTone(d.status)}
		label={deliveryStatusLabel(d.status)}
	/>{/snippet}
{#snippet eventCell(d: Delivery)}<span title={d.event_type}>{eventLabel(d.event_type)}</span>{/snippet}
{#snippet attemptsCell(d: Delivery)}{formatNumber(d.attempts)}{/snippet}
{#snippet httpCell(d: Delivery)}{d.last_status ? String(d.last_status) : '–'}{/snippet}
{#snippet whenCell(d: Delivery)}<Time value={d.updated_at || d.created_at} />{/snippet}
{#snippet durationCell(d: Delivery)}{d.attempts ? durationText(d.duration_ms) : '–'}{/snippet}

<Sheet
	title={tf('webhooks.log_title', 'Delivery log of {name}', { name: target.name })}
	subtitle={tf('webhooks.log_desc', 'The newest {count} deliveries to {host}. The log keeps 30 days.', {
		count: formatNumber(DELIVERY_LIMIT),
		host: destination
	})}
	wide
	class="webhook-log"
	{onclose}
>
	{#if failed && !rows}
		<States kind="error" message={failed} onretry={() => void load()} />
	{:else if !rows}
		<States kind="loading" />
	{:else}
		<div class="log-tools">
			<Button size="sm" icon={ICONS.refresh} busy={loading} onclick={() => void load()}
				>{tf('webhooks.log_refresh', 'Refresh')}</Button
			>
		</div>
		<Table
			{rows}
			{columns}
			key={(d) => d.id}
			label={tf('webhooks.deliveries', 'Delivery log')}
			onrowclick={(d) => void show(d)}
			rowClass={(d) => d.id === openId && 'is-selected'}
			emptyText={tf('webhooks.log_empty', 'Nothing sent yet. Send a test, or wait for the first event.')}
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
								class="act-redeliver"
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
						code={body}
					/>
				{/if}
			</section>
		{/if}
	{/if}
	{#snippet footer()}
		<Button variant="primary" onclick={onclose}>{t('common.close')}</Button>
	{/snippet}
</Sheet>

<style>
	.log-tools {
		display: flex;
		justify-content: flex-end;
		margin-bottom: var(--space-2);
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
