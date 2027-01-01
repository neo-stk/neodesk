<script lang="ts">
	import { untrack } from 'svelte';
	import type { Delivery as TargetDelivery } from '#lib/api/integrations.ts';
	import { formatDateTime } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { eventLabel } from '#lib/people/forwarding.ts';
	import Empty from '#lib/ui/Empty.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Table from '#lib/ui/Table.svelte';
	import type { Column } from '#lib/ui/table.ts';
	import { deliveryTone } from './webhooks.ts';

	type Delivery = Pick<
		TargetDelivery,
		'id' | 'event_type' | 'status' | 'attempts' | 'last_error' | 'created_at'
	>;

	let {
		name,
		loadDeliveries,
		eventName = (type) => eventLabel(type, t),
		skipReason = () => '',
		loading = $bindable(false)
	}: {
		name: string;
		loadDeliveries: (signal: AbortSignal) => Promise<Delivery[]>;
		loading?: boolean;
		eventName?: (type: string) => string;
		/** Why a delivery was skipped on purpose, in the reader's words; '' to name no reason */
		skipReason?: (d: Delivery) => string;
	} = $props();
	let pending: AbortController | null = null;

	let rows = $state.raw<Delivery[] | null>(null);
	let failed = $state<string | null>(null);

	export async function load() {
		pending?.abort();
		const request = new AbortController();
		pending = request;
		loading = true;
		failed = null;
		try {
			const next = await loadDeliveries(request.signal);
			if (!request.signal.aborted) rows = next;
		} catch (err) {
			if (request.signal.aborted) return;
			failed = err instanceof Error && err.message ? err.message : t('auditforward.request_failed');
		} finally {
			if (!request.signal.aborted) loading = false;
		}
	}
	$effect(() => {
		untrack(() => void load());
		return () => pending?.abort();
	});

	const statusLabel = (s: string) => {
		const key = `auditforward.status_${s}`;
		const said = t(key);
		return said && said !== key ? said : s;
	};

	const columns = $derived<Column<Delivery>[]>([
		{ id: 'time', label: t('auditforward.col_time'), cell: timeCell, class: 'col-time' },
		{ id: 'event', label: t('auditforward.col_event'), cell: eventCell },
		{ id: 'status', label: t('auditforward.col_result'), cell: statusCell },
		{ id: 'attempts', label: t('auditforward.col_attempts'), cell: attemptsCell, align: 'num' },
		{ id: 'error', label: t('auditforward.col_error'), cell: errorCell, class: 'col-error' }
	]);
</script>

{#snippet timeCell(d: Delivery)}{#if d.created_at}<time datetime={new Date(d.created_at).toISOString()}
			>{formatDateTime(d.created_at, { seconds: true })}</time
		>{:else}<Empty />{/if}{/snippet}
{#snippet eventCell(d: Delivery)}{eventName(d.event_type)}{/snippet}
{#snippet statusCell(d: Delivery)}{@const reason = d.status === 'skipped' ? skipReason(d) : ''}<Status
		tone={deliveryTone(d.status)}
		label={statusLabel(d.status)}
	/>{#if reason}<span class="reason">{reason}</span>{/if}{/snippet}
{#snippet attemptsCell(d: Delivery)}{d.attempts}{/snippet}
<!-- A skip on purpose is no error: its reason goes with the result -->
{#snippet errorCell(d: Delivery)}{#if d.last_error && d.status !== 'skipped'}{d.last_error}{:else}<Empty
		/>{/if}{/snippet}

<div class="log">
	{#if failed !== null}
		<States
			kind="error"
			message={`${t('auditforward.deliveries_failed')} ${failed}`}
			onretry={() => void load()}
		/>
	{:else if rows === null}
		<States kind="loading" />
	{:else if !rows.length}
		<States message={t('auditforward.deliveries_empty')} />
	{:else}
		<Table {rows} {columns} key={(d) => d.id} label={t('auditforward.deliveries_title', { name: name })} />
	{/if}
</div>

<style>
	.log :global(td.col-time) {
		white-space: nowrap;
	}
	.reason {
		display: block;
		color: var(--text-secondary);
	}
	.log :global(td.col-error) {
		overflow-wrap: anywhere;
	}
</style>
