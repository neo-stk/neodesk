<!--
  The devices of a connection that no Wazuh agent is linked to, a page at
  a time from the server (devices-without-agent; device.view).
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { listDevicesWithoutAgent, type Connection, type DevicesWithoutAgent } from '#lib/api/wazuh.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import Table from '#lib/ui/Table.svelte';
	import type { Column } from '#lib/ui/table.ts';
	import AgentPager from './AgentPager.svelte';
	import { agentPageSize } from './agents.ts';

	type Row = DevicesWithoutAgent['devices'][number];

	let { connection }: { connection: Connection } = $props();
	let list = $state.raw<DevicesWithoutAgent>();
	let error = $state('');
	let offset = $state(0);
	let reload = $state(0);
	const columns = $derived<Column<Row>[]>([
		{ id: 'name', label: t('wazuh_agents.device'), cell: name, primary: true }
	]);

	async function load(id: string, from: number, signal: AbortSignal) {
		error = '';
		try {
			const page = await listDevicesWithoutAgent(id, { offset: from, limit: agentPageSize }, signal);
			if (!signal.aborted) list = page;
		} catch (err) {
			if (!signal.aborted) error = err instanceof Error ? err.message : t('errors.server_error');
		}
	}

	$effect(() => {
		void reload;
		const id = connection.id;
		const from = offset;
		const request = new AbortController();
		untrack(() => void load(id, from, request.signal));
		return () => request.abort();
	});
</script>

{#snippet name(row: Row)}
	<a href={link(`/devices?open=${encodeURIComponent(row.device_id)}`)}>{row.device_name || row.device_id}</a>
	{#if row.device_name}
		<code>{row.device_id}</code>{/if}
{/snippet}

<Table
	rows={list?.devices ?? []}
	{columns}
	key={(row) => row.device_id}
	label={t('wazuh_agents.coverage_without_agent')}
	loading={!list && !error}
	error={error || null}
	onretry={() => (reload += 1)}
	emptyText={t('wazuh_agents.devices_empty')}
/>
<AgentPager
	{offset}
	count={list?.devices.length ?? 0}
	total={list?.total_count ?? 0}
	onpage={(direction) => (offset += direction * agentPageSize)}
/>
