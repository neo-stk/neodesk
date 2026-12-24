<script lang="ts">
	import {
		getStateList,
		checkResults,
		severities,
		type InventoryItem,
		type StateListTarget
	} from '#lib/api/wazuh-state.ts';
	import { formatDateTime, formatNumber, formatTime } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import Time from '#lib/ui/Time.svelte';
	import {
		findingSearch,
		hasScore,
		listOffset,
		listQuery,
		referenceLinks,
		stateView
	} from './device-state.ts';

	let {
		id,
		target,
		label,
		connection,
		connections,
		admin,
		onselect,
		onreload,
		onclose,
		changed
	}: {
		id: string;
		target: StateListTarget;
		label?: string;
		connection: string;
		connections: { value: string; label: string }[];
		admin: boolean;
		onselect: (connection: string) => void;
		onreload: () => void;
		onclose: () => void;
		changed: boolean;
	} = $props();

	const uid = $props.id();
	let heading: HTMLHeadingElement;
	let severity = $state('');
	let result = $state('');
	let search = $state('');
	let offset = $state(0);
	let applied = $state.raw<{ severity?: string; result?: string; search?: string }>({});
	let retry = $state(0);
	let loading = $state(true);
	let failed = $state('');
	let page = $state.raw<Awaited<ReturnType<typeof getStateList>>>();
	const view = $derived(changed ? 'link_changed' : page && stateView(page.state, admin));
	const title = $derived(t(`wazuh_state.${target.kind}`));
	const columns = {
		'network-cards': ['mac_address', 'status', 'type'],
		packages: ['version', 'vendor', 'architecture'],
		hotfixes: [],
		services: ['status', 'type', 'description'],
		users: ['id', 'type', 'description'],
		'browser-extensions': ['version', 'vendor', 'browser']
	} satisfies Record<string, (keyof InventoryItem)[]>;
	const emptyOption = () => ({ value: '', label: t('wazuh_agents.all') });
	const filterOptions = $derived([
		emptyOption(),
		...(target.kind === 'sca' ? checkResults : severities).map((value) => ({
			value,
			label: t(`wazuh_state.${value}`)
		}))
	]);

	$effect(() => heading.focus());
	$effect(() => {
		void retry;
		if (changed || !connection) return;
		const request = new AbortController();
		const query = listQuery(target, connection, offset, applied);
		loading = true;
		failed = '';
		void getStateList(id, target, query, request.signal).then(
			(answer) => {
				if (request.signal.aborted) return;
				page = answer;
				loading = false;
			},
			(error) => {
				if (request.signal.aborted) return;
				page = undefined;
				loading = false;
				failed = error instanceof Error && error.message ? error.message : t('errors.server_error');
			}
		);
		return () => request.abort();
	});

	function apply(event: SubmitEvent) {
		event.preventDefault();
		offset = 0;
		search = findingSearch(search);
		applied = { severity, result, search };
	}
</script>

<section aria-labelledby="{uid}-title" class="state-list">
	<header>
		<h3 id="{uid}-title" bind:this={heading} tabindex="-1">{title}</h3>
		<Button size="sm" onclick={onclose}>{t('wazuh_state.back')}</Button>
	</header>
	{#if label}<p title={label}>{label}</p>{/if}
	{#if connections.length > 1 || view === 'connection_required'}
		<Field label={t('wazuh_agents.connection')}>
			{#snippet children(f)}
				<Select
					{...f}
					value={connection}
					options={connections}
					onchange={(e) => {
						offset = 0;
						onselect(e.currentTarget.value);
					}}
				/>
			{/snippet}
		</Field>
	{/if}
	{#if !changed && (target.kind === 'vulnerabilities' || target.kind === 'sca')}
		<form onsubmit={apply}>
			{#if target.kind === 'vulnerabilities'}
				<Field label={t('wazuh_state.severity')}>
					{#snippet children(f)}<Select {...f} options={filterOptions} bind:value={severity} />{/snippet}
				</Field>
				<Field label={t('wazuh_state.search_findings')}>
					{#snippet children(f)}<Input {...f} bind:value={search} maxlength={64} />{/snippet}
				</Field>
			{:else}
				<Field label={t('wazuh_state.result')}>
					{#snippet children(f)}<Select {...f} options={filterOptions} bind:value={result} />{/snippet}
				</Field>
			{/if}
			<Button size="sm" type="submit">{t('wazuh_state.apply_filters')}</Button>
		</form>
	{/if}
	{#if changed}
		<p role="status">{t('wazuh_state.status_link_changed')}</p>
		<div><Button flush size="sm" onclick={onreload}>{t('actions.refresh')}</Button></div>
	{:else if loading}
		<States kind="loading" />
	{:else if failed}
		<States kind="error" message={failed} onretry={() => retry++} />
	{:else if view === 'data' && page}
		{#if page.cached_at}
			<p>
				<time
					datetime={new Date(page.cached_at).toISOString()}
					title={formatDateTime(page.cached_at, { seconds: true })}
				>
					{t('wazuh_state.as_of', { time: formatTime(page.cached_at, { seconds: true }) })}
				</time>
			</p>
		{/if}
		{#if !page.items.length}
			<States message={t('wazuh_state.no_rows')} />
		{:else}
			<ul class="entries">
				{#if page.kind === 'vulnerabilities'}
					{#each page.items as item, i (i)}
						{@const refs = referenceLinks(item.reference_urls)}
						<li>
							<h4 title={item.id}>{item.id || '—'}</h4>
							<dl>
								<div>
									<dt>{t('wazuh_state.severity')}</dt>
									<dd>{t(`wazuh_state.${item.severity || 'unknown'}`)}</dd>
								</div>
								{#if hasScore(item)}
									<div>
										<dt>{t('wazuh_state.score')}</dt>
										<dd>{formatNumber(item.score)}</dd>
									</div>
								{/if}
								<div>
									<dt>{t('wazuh_state.package')}</dt>
									<dd title={item.package_name}>{item.package_name || '—'}</dd>
								</div>
								<div>
									<dt>{t('wazuh_state.version')}</dt>
									<dd title={item.package_version}>{item.package_version || '—'}</dd>
								</div>
								<div>
									<dt>{t('wazuh_state.detected')}</dt>
									<dd><Time value={item.detected_at} /></dd>
								</div>
							</dl>
							{#if refs.length}
								<ul class="references" aria-label={t('wazuh_state.references')}>
									{#each refs as ref (ref)}
										<li><a href={ref} title={ref} target="_blank" rel="noopener noreferrer">{ref}</a></li>
									{/each}
								</ul>
							{/if}
						</li>
					{/each}
				{:else if page.kind === 'sca'}
					{#each page.items as item (item.id)}
						<li>
							<h4 title={item.title}>{item.title || formatNumber(item.id)}</h4>
							<p>{t(`wazuh_state.${item.result || 'unknown'}`)}</p>
							{#if item.rationale || item.description || item.remediation}
								<details>
									<summary>{t('wazuh_state.check_details')}</summary>
									<dl>
										{#if item.rationale || item.description}
											<div>
												<dt>{t('wazuh_state.rationale')}</dt>
												<dd>{item.rationale || item.description}</dd>
											</div>
										{/if}
										{#if item.remediation}
											<div>
												<dt>{t('wazuh_state.remediation')}</dt>
												<dd>{item.remediation}</dd>
											</div>
										{/if}
									</dl>
								</details>
							{/if}
						</li>
					{/each}
				{:else}
					{#each page.items as item, i (i)}
						<li>
							<h4 title={item.name}>{item.name || '—'}</h4>
							<dl>
								{#each columns[page.kind] as column (column)}
									{#if item[column]}
										<div>
											<dt>{t(`wazuh_state.${column}`)}</dt>
											<dd title={item[column]}>{item[column]}</dd>
										</div>
									{/if}
								{/each}
							</dl>
						</li>
					{/each}
				{/if}
			</ul>
		{/if}
		{#if page.offset > 0 || page.has_more}
			<nav aria-label={t('wazuh_agents.pagination')}>
				<Button size="sm" disabled={page.offset === 0} onclick={() => page && (offset = listOffset(page, -1))}
					>{t('wazuh_agents.previous')}</Button
				>
				<span aria-live="polite">{t('wazuh_state.row_count', { count: formatNumber(page.total_count) })}</span
				>
				<Button size="sm" disabled={!page.has_more} onclick={() => page && (offset = listOffset(page, 1))}
					>{t('wazuh_agents.next')}</Button
				>
			</nav>
		{/if}
	{:else if view && view !== 'hidden'}
		<p role="status">{t(`wazuh_state.status_${view}`)}</p>
		{#if view === 'link_changed' || view === 'not_linked' || view === 'policy_missing' || view === 'connection_required'}
			<div><Button flush size="sm" onclick={onreload}>{t('actions.refresh')}</Button></div>
		{/if}
	{/if}
</section>

<style>
	.state-list,
	.entries,
	.entries > li {
		display: grid;
		gap: var(--space-3);
		min-width: 0;
		overflow-wrap: anywhere;
	}
	header,
	form,
	nav,
	dl {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-2) var(--space-4);
	}
	header {
		justify-content: space-between;
	}
	form {
		align-items: end;
	}
	form > :global(.form-field) {
		flex: 1 1 8rem;
		min-width: 0;
	}
	dl > div {
		min-width: 0;
	}
	.entries,
	.references {
		list-style: none;
		padding: 0;
	}
	.entries > li {
		border-block-start: 1px solid var(--border);
		padding-block-start: var(--space-2);
	}
	h3,
	h4,
	p,
	ul,
	dl,
	dd {
		margin: 0;
	}
	dt,
	p {
		color: var(--text-secondary);
	}
	details dl {
		display: grid;
		padding-block-start: var(--space-2);
	}
</style>
