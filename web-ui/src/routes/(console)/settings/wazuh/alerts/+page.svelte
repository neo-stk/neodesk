<!--
  Every alert NeoDesk imported from Wazuh (GET /api/integrations/wazuh/alerts,
  server.config or wazuh.manage: the connections the account may use), newest first, with the route's filters in the address:
  connection, device, lowest level, Wazuh rule id, rule group, time range,
  about NeoDesk and linked. Also the alerts of agents linked to no device.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { listAlerts, type AlertFilters, type AlertList } from '#lib/api/wazuh-alerts.ts';
	import { listConnections, type ConnectionListEntry } from '#lib/api/wazuh.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import AlertEntries from '#lib/integrations/wazuh/AlertEntries.svelte';
	import {
		alertFilters,
		alertPageSize,
		alertsHref,
		localInput,
		pageOffset,
		rfc3339
	} from '#lib/integrations/wazuh/alerts.ts';
	import { link } from '#lib/nav.ts';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import { setPageTitle } from '#lib/shell/page.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';

	// server.config, or wazuh.manage for the alerts of the account's own connections
	const allowed = $derived(can('server.config') || can('wazuh.manage'));
	const filters = $derived(alertFilters(page.url.searchParams));
	let connections = $state.raw<ConnectionListEntry[]>([]);
	let list = $state.raw<AlertList>();
	let error = $state('');
	let loading = $state(true);
	let offset = $state(0);
	let retry = $state(0);

	/* The form, filled from the address */
	let form = $state({
		connection: '',
		device: '',
		level: null as number | null,
		rule: '',
		group: '',
		from: '',
		to: '',
		about: '',
		linked: ''
	});

	$effect(() => {
		const f = filters;
		untrack(() => {
			form = {
				connection: f.connection_id ?? '',
				device: f.device_id ?? '',
				level: f.min_level ?? null,
				rule: f.rule_id ?? '',
				group: f.group ?? '',
				from: localInput(f.from),
				to: localInput(f.to),
				about: f.about_neodesk ?? '',
				linked: f.linked ?? ''
			};
			offset = 0;
		});
	});

	$effect(() => {
		setPageTitle(t('wazuh_alerts.all_title'));
		return () => setPageTitle(null);
	});

	$effect(() => {
		if (!allowed) return;
		const request = new AbortController();
		void listConnections(request.signal).then(
			(answer) => {
				if (!request.signal.aborted) connections = answer.connections;
			},
			() => {}
		);
		return () => request.abort();
	});

	$effect(() => {
		void retry;
		if (!allowed) return;
		const query = { ...filters, offset, limit: alertPageSize };
		const request = new AbortController();
		loading = true;
		error = '';
		void listAlerts(query, request.signal).then(
			(answer) => {
				if (request.signal.aborted) return;
				list = answer;
				loading = false;
			},
			(err) => {
				if (request.signal.aborted) return;
				list = undefined;
				loading = false;
				error = err instanceof Error && err.message ? err.message : t('errors.server_error');
			}
		);
		return () => request.abort();
	});

	function apply(event: SubmitEvent) {
		event.preventDefault();
		const yesNo = (s: string) => (s === 'yes' || s === 'no' ? s : undefined);
		const next: AlertFilters = {
			connection_id: form.connection || undefined,
			device_id: form.device.trim() || undefined,
			min_level: typeof form.level === 'number' && form.level > 0 ? form.level : undefined,
			rule_id: form.rule.trim() || undefined,
			group: form.group.trim() || undefined,
			from: rfc3339(form.from),
			to: rfc3339(form.to),
			about_neodesk: yesNo(form.about),
			linked: yesNo(form.linked)
		};
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- alertsHref builds this console page's URL
		void goto(link(alertsHref(next)));
	}

	const connectionOptions = $derived([
		{ value: '', label: t('wazuh_agents.all') },
		...connections.map((c) => ({ value: c.id, label: c.name })),
		...(filters.connection_id && !connections.some((c) => c.id === filters.connection_id)
			? [{ value: filters.connection_id, label: filters.connection_id }]
			: [])
	]);
	const aboutOptions = $derived([
		{ value: '', label: t('wazuh_agents.all') },
		{ value: 'yes', label: t('wazuh_alerts.about_yes') },
		{ value: 'no', label: t('wazuh_alerts.about_no') }
	]);
	const linkedOptions = $derived([
		{ value: '', label: t('wazuh_agents.all') },
		{ value: 'yes', label: t('wazuh_alerts.linked_yes') },
		{ value: 'no', label: t('wazuh_alerts.linked_no') }
	]);
</script>

{#if !allowed}
	<NoAccess />
{:else}
	<section class="section wazuh-alerts">
		<header>
			<a href={link('/settings?tab=integrations#wazuh-section')}>{t('wazuh.title')}</a>
			<h1>{t('wazuh_alerts.all_title')}</h1>
			<p>{t('wazuh_alerts.all_help')}</p>
		</header>
		<form onsubmit={apply} class="filters">
			<Field label={t('wazuh_agents.connection')} width="medium">
				{#snippet children(f)}<Select
						{...f}
						options={connectionOptions}
						bind:value={form.connection}
					/>{/snippet}
			</Field>
			<Field label={t('wazuh_alerts.device_id')} width="medium">
				{#snippet children(f)}<Input
						{...f}
						maxlength={100}
						spellcheck={false}
						bind:value={form.device}
					/>{/snippet}
			</Field>
			<Field label={t('wazuh_alerts.min_level')} width="short">
				{#snippet children(f)}<Input
						{...f}
						type="number"
						min={1}
						max={16}
						step={1}
						bind:value={form.level}
					/>{/snippet}
			</Field>
			<Field label={t('wazuh_alerts.rule_id')} width="short">
				{#snippet children(f)}<Input
						{...f}
						inputmode="numeric"
						maxlength={9}
						bind:value={form.rule}
					/>{/snippet}
			</Field>
			<Field label={t('wazuh_alerts.group')} width="medium">
				{#snippet children(f)}<Input
						{...f}
						maxlength={128}
						spellcheck={false}
						bind:value={form.group}
					/>{/snippet}
			</Field>
			<Field label={t('wazuh_alerts.from')}>
				{#snippet children(f)}<Input {...f} type="datetime-local" bind:value={form.from} />{/snippet}
			</Field>
			<Field label={t('wazuh_alerts.to')}>
				{#snippet children(f)}<Input {...f} type="datetime-local" bind:value={form.to} />{/snippet}
			</Field>
			<Field label={t('wazuh_alerts.about_neodesk')} width="medium">
				{#snippet children(f)}<Select {...f} options={aboutOptions} bind:value={form.about} />{/snippet}
			</Field>
			<Field label={t('wazuh_alerts.linked')} width="medium">
				{#snippet children(f)}<Select {...f} options={linkedOptions} bind:value={form.linked} />{/snippet}
			</Field>
			<div class="apply"><Button type="submit">{t('wazuh_state.apply_filters')}</Button></div>
		</form>
		{#if loading && !list}
			<States kind="loading" />
		{:else if error}
			<States kind="error" message={error} onretry={() => retry++} />
		{:else if list}
			<p aria-live="polite">{t('wazuh_state.row_count', { count: formatNumber(list.total_count) })}</p>
			{#if !list.alerts.length}
				<States message={t('wazuh_alerts.no_rows')} />
			{:else}
				<AlertEntries alerts={list.alerts} wide />
			{/if}
			{#if list.offset > 0 || list.offset + list.limit < list.total_count}
				<nav aria-label={t('wazuh_agents.pagination')}>
					<Button
						size="sm"
						disabled={list.offset === 0 || loading}
						onclick={() => list && (offset = pageOffset(list, -1))}>{t('wazuh_agents.previous')}</Button
					>
					<Button
						size="sm"
						disabled={list.offset + list.limit >= list.total_count || loading}
						onclick={() => list && (offset = pageOffset(list, 1))}>{t('wazuh_agents.next')}</Button
					>
				</nav>
			{/if}
		{/if}
	</section>
{/if}

<style>
	.wazuh-alerts {
		display: grid;
		gap: var(--space-3);
		min-width: 0;
	}
	header {
		display: grid;
		gap: var(--space-1);
	}
	h1,
	p {
		margin: 0;
	}
	header p {
		color: var(--text-secondary);
	}
	.filters {
		display: flex;
		flex-wrap: wrap;
		align-items: end;
		gap: var(--space-2) var(--space-4);
	}
	.filters > :global(.form-group) {
		margin: 0;
		min-width: 0;
	}
	.apply {
		padding-block-end: var(--space-1);
	}
	nav {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
</style>
