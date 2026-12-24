<script lang="ts">
	import { untrack } from 'svelte';
	import {
		getConnection,
		getEventTarget,
		testConnection,
		type ConnectionDetail,
		type EventTarget,
		type OrganizationScope,
		type TestResult
	} from '#lib/api/wazuh.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Facts from '#lib/ui/Facts.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import States from '#lib/ui/States.svelte';
	import AgentsSection from './AgentsSection.svelte';
	import ClientPolicySection from './ClientPolicySection.svelte';
	import AlertImportSection from './AlertImportSection.svelte';
	import EventsSection from './EventsSection.svelte';
	import PackSection from './PackSection.svelte';
	import RolloutSection from './RolloutSection.svelte';
	import TestDetails from './TestDetails.svelte';
	import StateSyncSection from './StateSyncSection.svelte';
	import { sides } from './forms.ts';
	import { createdSetupObjects } from './results.ts';
	import { serverOnly } from './reach.svelte.ts';

	let {
		id,
		name,
		organizations,
		onclose,
		onedit,
		ondelete,
		onchange
	}: {
		id: string;
		name: string;
		organizations: OrganizationScope[];
		onclose: () => void;
		onedit: (connection: ConnectionDetail) => void;
		ondelete: (connection: ConnectionDetail) => void;
		onchange: () => void;
	} = $props();
	let connection = $state.raw<ConnectionDetail>();
	let events = $state.raw<EventTarget>();
	let test = $state.raw<TestResult | null>(null);
	let error = $state('');
	let eventError = $state('');
	let testError = $state('');
	let testing = $state(false);
	let reloading = $state(false);
	let pack: PackSection | undefined = $state();
	let packBusy = $state(false);
	let lifetime = new AbortController();

	async function loadConnection(refreshPack = true) {
		reloading = true;
		error = '';
		try {
			const next = await getConnection(id, lifetime.signal);
			if (lifetime.signal.aborted) return;
			connection = next;
			test = next.last_test;
			if (refreshPack) pack?.refresh();
		} catch (err) {
			if (!lifetime.signal.aborted) error = err instanceof Error ? err.message : t('errors.server_error');
		} finally {
			reloading = false;
		}
	}

	async function loadEvents() {
		eventError = '';
		try {
			const next = await getEventTarget(id, lifetime.signal);
			if (!lifetime.signal.aborted) events = next;
		} catch (err) {
			if (!lifetime.signal.aborted)
				eventError = err instanceof Error ? err.message : t('errors.server_error');
		}
	}

	$effect(() => {
		untrack(() => {
			lifetime = new AbortController();
			void loadConnection();
			void loadEvents();
		});
		return () => lifetime.abort();
	});

	async function runTest() {
		if (testing) return;
		testing = true;
		testError = '';
		test = null;
		try {
			const result = await testConnection(id, lifetime.signal);
			if (lifetime.signal.aborted) return;
			test = result;
			onchange();
			// A new version may change API delivery readiness. Keep the form's edits
			// while refreshing the server status in the Events section.
			const [detail, target] = await Promise.allSettled([
				getConnection(id, lifetime.signal),
				getEventTarget(id, lifetime.signal)
			]);
			if (lifetime.signal.aborted) return;
			if (detail.status === 'fulfilled') connection = detail.value;
			pack?.refresh();
			if (target.status === 'fulfilled') events = target.value;
		} catch (err) {
			if (!lifetime.signal.aborted) testError = err instanceof Error ? err.message : t('errors.server_error');
		} finally {
			testing = false;
		}
	}

	const dashboardHref = $derived.by(() => {
		const address = connection?.dashboard_url;
		if (!address || !URL.canParse(address)) return null;
		return new URL(address).protocol === 'https:' ? address : null;
	});

	const setupObjects = $derived(connection ? createdSetupObjects(connection.setup_objects) : []);

	const scopeName = $derived(
		connection?.scope === 'server'
			? t('recordings.scope_server')
			: (organizations.find((org) => org.id === connection?.org_id)?.name ?? connection?.org_id)
	);
</script>

{#snippet dashboardLink()}
	{#if dashboardHref}<a href={dashboardHref} target="_blank" rel="noopener noreferrer">{dashboardHref}</a
		>{/if}
{/snippet}

<Sheet wide title={connection?.name ?? name} subtitle={t('wazuh.title')} {onclose}>
	{#if error}
		<States kind="error" message={error} onretry={() => void loadConnection()} />
	{:else if !connection}
		<States kind="loading" />
	{:else}
		<div class="overview">
			<Facts
				items={[
					{ label: t('wazuh.scope'), value: scopeName },
					{ label: t('wazuh.api_address'), value: connection.api_url },
					{ label: t('wazuh.indexer_address'), value: connection.indexer_url },
					{
						label: t('wazuh.dashboard_address'),
						value: dashboardHref ? dashboardLink : connection.dashboard_url
					},
					{ label: t('wazuh.version'), value: connection.version },
					...(connection.cluster_name ? [{ label: t('wazuh.cluster'), value: connection.cluster_name }] : [])
				]}
			/>
			{#if connection.orphaned}<Notice tone="warning" message={t('wazuh.orphaned')} />{/if}
			{#if connection.setup_running && !packBusy}
				<Notice tone="warning" message={t('wazuh.busy_help')} />
				<div>
					<Button
						flush
						busy={reloading}
						onclick={() => {
							void loadConnection();
							void loadEvents();
							onchange();
						}}>{t('actions.refresh')}</Button
					>
				</div>
			{/if}
		</div>

		{#if setupObjects.length}
			<FormSection title={t('wazuh.created_objects')}>
				{#each sides as side (side)}
					{@const objects = setupObjects.filter((o) => o.target === side)}
					{#if objects.length}
						<div class="objects">
							<h4 id="wazuh-objects-{side}">{t(`wazuh.side_${side}`)}</h4>
							<dl class="facts" aria-labelledby="wazuh-objects-{side}">
								{#each objects as o, i (i)}
									<dt>{t(o.label)}</dt>
									<dd>
										<code>{o.name}</code>
										{#if o.pending}<span class="pending">{t('wazuh.object_pending')}</span>{/if}
									</dd>
								{/each}
							</dl>
						</div>
					{/if}
				{/each}
			</FormSection>
		{/if}

		<FormSection title={t('wazuh.test_title')} id="wazuh-test">
			<div>
				<Button
					flush
					busy={testing}
					disabled={connection.orphaned || connection.setup_running}
					onclick={runTest}>{t('wazuh.run_test')}</Button
				>
			</div>
			<div aria-live="polite">
				{#if testError}
					<Notice tone="danger" message={testError} />
				{:else if test}
					<TestDetails result={test} />
				{:else if testing}
					<p>{t('auditforward.testing')}</p>
				{:else}
					<p>{t('wazuh.test_untested')}</p>
				{/if}
			</div>
		</FormSection>

		<PackSection
			{id}
			disabled={connection.orphaned || connection.setup_running}
			serverOnly={serverOnly(connection)}
			bind:this={pack}
			onbusy={(busy) => {
				packBusy = busy;
				// Packs and setup share the server claim. A detail fetched during a
				// pack run can still show that claim after the run ends.
				if (!busy && connection?.setup_running && !reloading && !testing) void loadConnection(false);
			}}
		/>

		{#if eventError}
			<FormSection title={t('wazuh.events_title')}>
				<States kind="error" message={eventError} onretry={loadEvents} />
			</FormSection>
		{:else if events}
			<EventsSection {connection} initial={events} {onchange} />
		{:else}
			<States kind="loading" />
		{/if}
		<AgentsSection
			{connection}
			onchange={() => {
				onchange();
				void loadConnection(false);
			}}
		/>
		<ClientPolicySection
			{connection}
			onchange={() => {
				onchange();
				void loadConnection(false);
			}}
		/>
		<RolloutSection {connection} {organizations} />
		<AlertImportSection {connection} {onchange} />
		<StateSyncSection
			{connection}
			onrefresh={() => loadConnection(false)}
			onchange={async () => {
				await loadConnection(false);
				onchange();
			}}
		/>
	{/if}

	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('actions.close')}</Button>
		{#if connection}
			<Button
				disabled={connection.setup_running || packBusy || testing}
				onclick={() => connection && ondelete(connection)}>{t('actions.delete')}</Button
			>
			<Button disabled={connection.setup_running || testing} onclick={() => connection && onedit(connection)}
				>{t('actions.edit')}</Button
			>
		{/if}
	{/snippet}
</Sheet>

<style>
	.overview {
		display: grid;
		gap: var(--space-2);
		overflow-wrap: anywhere;
	}
	p {
		margin: 0;
	}
	.objects {
		display: grid;
		gap: var(--space-1);
		overflow-wrap: anywhere;
	}
	.objects h4 {
		margin: 0;
	}
	.pending {
		margin-inline-start: var(--space-2);
		color: var(--text-muted);
	}
</style>
