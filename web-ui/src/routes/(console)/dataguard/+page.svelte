<!--
  Data loss prevention (/dataguard, ?tab=events). Two tabs: the policies
  (search, create, edit and delete in a sheet; a click on a row opens it)
  and the events devices reported (search, filter by action, the share of
  blocked, logged and allowed). Events come one page at a time, newest
  first, with Older events for the next page; the counts of all events,
  also per policy, come from the server's stats.

  Who: server.config (the page route). Events need audit.view; without it
  the Events tab and the Events column stay out instead of failing.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { page } from '$app/state';
	import { replaceState } from '$app/navigation';
	import {
		DLP_EVENT_PAGE,
		getDlpStats,
		listDlpEvents,
		listDlpPolicies,
		listDlpReports,
		type DlpEvent,
		type DlpPolicy,
		type DlpStats,
		type DlpDeviceReport
	} from '#lib/api/dataguard.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t, tf, pluralKey } from '#lib/i18n/i18n.svelte.ts';
	import {
		actionLabel,
		appliesSince,
		appliesState,
		deviceReason,
		detailText,
		fileEventDetails,
		dgTabFrom,
		DLP_MIN_APP_VERSION,
		filterByState,
		filterEvents,
		filterReports,
		mergeOlderEvents,
		filterPolicies,
		policyActionLabel,
		reasonText,
		typeLabel,
		typeOf,
		type AppliesState,
		type DataguardTab
	} from '#lib/rules/dataguard.ts';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import { onRefresh, setPageTitle } from '#lib/shell/page.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import BooleanStatus from '#lib/ui/BooleanStatus.svelte';
	import Button from '#lib/ui/Button.svelte';
	import CountLine from '#lib/ui/CountLine.svelte';
	import Empty from '#lib/ui/Empty.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import SearchField from '#lib/ui/SearchField.svelte';
	import SegmentedFilter from '#lib/ui/SegmentedFilter.svelte';
	import ShareBar from '#lib/ui/ShareBar.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Tabs from '#lib/ui/Tabs.svelte';
	import Time from '#lib/ui/Time.svelte';
	import Toolbar from '#lib/ui/Toolbar.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';
	import type { Column } from '#lib/ui/table.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import PolicySheet from './PolicySheet.svelte';

	$effect(() => setPageTitle(t('nav.dataguard')));

	const allowed = $derived(can('server.config'));
	const canEvents = $derived(can('audit.view'));
	const canDevices = $derived(can('device.view'));
	const message = (err: unknown) => (err instanceof Error ? err.message : '');

	/* ── Tabs (?tab=events|devices) ── */

	let tab = $state<DataguardTab>(untrack(() => dgTabFrom(page.url.searchParams.get('tab'))));
	const shownTab = $derived(
		(tab === 'events' && !canEvents) || (tab === 'devices' && !canDevices) ? 'policies' : tab
	);

	function selectTab(id: string) {
		tab = dgTabFrom(id);
		const url = new URL(location.href);
		if (tab === 'events' || tab === 'devices') url.searchParams.set('tab', tab);
		else url.searchParams.delete('tab');
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- this page's own URL with ?tab=
		replaceState(url, page.state);
	}

	function loadTab(which: DataguardTab) {
		if (which === 'policies') void loadPolicies();
		else if (which === 'events') void loadEvents();
		else void loadReports();
	}

	$effect(() => {
		if (!allowed) return;
		const current = shownTab;
		untrack(() => loadTab(current));
	});
	$effect(() => onRefresh(() => loadTab(shownTab)));

	/* ── Policies ── */

	let policies = $state.raw<DlpPolicy[]>([]);
	let policiesLoaded = $state(false);
	let policiesError = $state<string | null>(null);
	let policyQuery = $state('');
	/** The server's counts of all events; null while unknown */
	let stats = $state.raw<DlpStats | null>(null);
	/** Events per policy for the Events column; null while unknown */
	const perPolicy = $derived(stats?.by_policy ?? null);

	async function loadStats() {
		if (!canEvents) return;
		try {
			stats = await getDlpStats();
		} catch {
			stats = null;
		}
	}

	async function loadPolicies() {
		void loadStats();
		try {
			policies = await listDlpPolicies();
			policiesError = null;
		} catch (err) {
			policiesError = `${t('dataguard.load_policies_failed')} ${message(err)}`.trim();
		} finally {
			policiesLoaded = true;
		}
	}

	const label = (type: string) => typeLabel(t, type);
	const shownPolicies = $derived(filterPolicies(policies, policyQuery, label));
	const enabledCount = $derived(policies.filter((p) => p.enabled).length);

	let sheet = $state<{ policy: DlpPolicy | null } | null>(null);
	let createBtn = $state<HTMLElement | null>(null);

	const policyColumns = $derived<Column<DlpPolicy>[]>([
		{
			id: 'name',
			label: t('dataguard.policy_name'),
			cell: nameCell,
			primary: true,
			sortValue: (p) => p.name.toLowerCase(),
			class: 'col-name'
		},
		{ id: 'type', label: t('dataguard.transfer_type'), cell: typeCell, sortValue: (p) => label(typeOf(p)) },
		{ id: 'action', label: t('dataguard.action'), cell: actionCell, sortValue: (p) => p.action },
		{ id: 'scope', label: t('dataguard.scope'), cell: scopeCell, class: 'col-scope' },
		{ id: 'enabled', label: t('dataguard.status'), cell: enabledCell, sortValue: (p) => (p.enabled ? 1 : 0) },
		...(canEvents && perPolicy
			? [
					{
						id: 'events',
						label: t('dataguard.events_count'),
						cell: eventsCell,
						align: 'num' as const,
						sortValue: (p: DlpPolicy) => perPolicy?.[p.id] ?? 0
					}
				]
			: []),
		{ id: 'actions', label: t('common.actions'), labelHidden: true, cell: editCell, align: 'actions' }
	]);

	/* ── Events ── */

	let events = $state.raw<DlpEvent[]>([]);
	let eventsLoaded = $state(false);
	let eventsError = $state<string | null>(null);
	let eventQuery = $state('');
	let eventAction = $state('');
	/** The last page was full: older events may be there */
	let moreEvents = $state(false);
	let loadingOlder = $state(false);

	async function loadEvents() {
		void loadStats();
		try {
			const page = await listDlpEvents();
			events = page;
			moreEvents = page.length >= DLP_EVENT_PAGE;
			eventsError = null;
		} catch (err) {
			eventsError = `${t('dataguard.load_events_failed')} ${message(err)}`.trim();
		} finally {
			eventsLoaded = true;
		}
	}

	async function loadOlder() {
		const oldest = events.at(-1)?.created_at;
		if (loadingOlder || !oldest) return;
		loadingOlder = true;
		try {
			const page = await listDlpEvents({ to: oldest });
			const merged = mergeOlderEvents(events, page);
			// A page with nothing new (all of one time, shown already) is the end too
			moreEvents = page.length >= DLP_EVENT_PAGE && merged.length > events.length;
			events = merged;
			eventsError = null;
		} catch (err) {
			eventsError = `${t('dataguard.load_events_failed')} ${message(err)}`.trim();
		} finally {
			loadingOlder = false;
		}
	}

	const shownEvents = $derived(filterEvents(events, eventQuery, eventAction));
	const eventShare = $derived(
		stats
			? [
					{ value: stats.blocked, label: t('dataguard.legend_blocked'), tone: 'danger' as const },
					{ value: stats.logged, label: t('dataguard.legend_logged'), tone: 'warning' as const },
					{
						value: Math.max(0, stats.total - stats.blocked - stats.logged),
						label: t('dataguard.legend_allowed'),
						tone: 'muted' as const
					}
				]
			: []
	);
	const actionOptions = $derived([
		{ value: '', label: t('common.all') },
		{ value: 'block', label: t('dataguard.action_block') },
		{ value: 'log', label: t('dataguard.action_log') },
		{ value: 'allow', label: t('dataguard.action_allow') }
	]);

	const eventColumns = $derived<Column<DlpEvent>[]>([
		{
			id: 'time',
			label: t('dataguard.event_time'),
			cell: eventTimeCell,
			sortValue: (e) => e.created_at,
			class: 'col-time'
		},
		{ id: 'device', label: t('dataguard.device'), cell: eventDeviceCell, sortValue: (e) => e.device_id },
		{ id: 'policy', label: t('dataguard.policy'), cell: eventPolicyCell, sortValue: (e) => e.policy_name },
		{ id: 'action', label: t('dataguard.action'), cell: eventActionCell, sortValue: (e) => e.action },
		{ id: 'detail', label: t('dataguard.detail'), cell: eventDetailCell, class: 'col-detail' }
	]);

	/* ── Devices (what each computer applies) ── */

	let reports = $state.raw<DlpDeviceReport[]>([]);
	let reportsLoaded = $state(false);
	let reportsError = $state<string | null>(null);
	let reportQuery = $state('');
	let reportState = $state<AppliesState | ''>('');

	async function loadReports() {
		try {
			reports = await listDlpReports();
			reportsError = null;
		} catch (err) {
			reportsError = `${t('dataguard.load_reports_failed')} ${message(err)}`.trim();
		} finally {
			reportsLoaded = true;
		}
	}

	const shownReports = $derived(filterByState(filterReports(reports, reportQuery), reportState));
	const appliesLabel = (s: AppliesState) =>
		s === 'all'
			? t('dataguard.applies_all')
			: s === 'part'
				? t('dataguard.applies_part')
				: t('dataguard.applies_none');
	const stateOptions = $derived([
		{ value: '', label: t('common.all') },
		{ value: 'all', label: appliesLabel('all') },
		{ value: 'part', label: appliesLabel('part') },
		{ value: 'none', label: appliesLabel('none') }
	]);
	/** Why a device doesn't apply all the rules, for the row's detail: the types
	 *  it leaves out (in the reader's language), or — if it never reported — why. */
	const reasons = (d: DlpDeviceReport) => {
		const left = d.types
			.filter((ty) => !ty.supported || ty.partial)
			.map((ty) => `${typeLabel(t, ty.policy_type)}: ${reasonText(t, ty.reason_code, ty.reason)}`);
		if (left.length) return left;
		const why = deviceReason(t, d);
		return why ? [why] : [];
	};

	// The first eight file names of an event, then "+N more" — built as one
	// string so the space before "more" survives (Svelte trims a literal space
	// at the start of an {#if}).
	const eventFileNames = (files: string[]): string => {
		const shown = files.slice(0, 8).join(', ');
		if (files.length <= 8) return shown;
		return (
			shown +
			' ' +
			t(pluralKey('dataguard.event_more_one', 'dataguard.event_more_many', files.length - 8), {
				count: formatNumber(files.length - 8)
			})
		);
	};

	const reportColumns = $derived<Column<DlpDeviceReport>[]>([
		{
			id: 'device',
			label: t('dataguard.device'),
			cell: reportDeviceCell,
			primary: true,
			sortValue: (d) => (d.hostname || String(d.device_id)).toLowerCase(),
			class: 'col-name'
		},
		{
			id: 'applies',
			label: t('dataguard.applies'),
			cell: reportAppliesCell,
			sortValue: (d) => appliesState(d.types)
		},
		{
			id: 'since',
			label: t('dataguard.applies_since'),
			cell: reportSinceCell,
			sortValue: (d) => appliesSince(d.types),
			class: 'col-time'
		},
		{
			id: 'detail',
			label: t('dataguard.applies_detail'),
			cell: reportDetailCell,
			class: 'col-detail'
		}
	]);

	const tabs = $derived([
		{ id: 'policies', label: t('dataguard.tab_policies') },
		...(canEvents ? [{ id: 'events', label: t('dataguard.tab_events') }] : []),
		...(canDevices ? [{ id: 'devices', label: t('dataguard.tab_devices') }] : [])
	]);
	const eventKey = (e: DlpEvent, i?: number) => e.id ?? `${e.created_at}-${e.device_id}-${i ?? 0}`;
	const keyedEvents = $derived(shownEvents.map((e, i) => ({ ...e, id: eventKey(e, i) })));
</script>

{#snippet nameCell(p: DlpPolicy)}<span class="strong">{p.name}</span>{#if p.description}<span class="cell-sub"
			>{p.description}</span
		>{/if}{/snippet}
{#snippet typeCell(p: DlpPolicy)}{#if typeOf(p)}{label(typeOf(p))}{:else}<Empty />{/if}{/snippet}
{#snippet actionCell(p: DlpPolicy)}{#if p.action}{policyActionLabel(t, p.action)}{:else}<Empty
		/>{/if}{/snippet}
{#snippet scopeCell(p: DlpPolicy)}{#if p.scope}<ValueCopy value={p.scope} />{:else}{t(
			'dataguard.scope_all'
		)}{/if}{/snippet}
{#snippet enabledCell(p: DlpPolicy)}<BooleanStatus
		value={p.enabled}
		on={t('dataguard.enabled')}
		off={t('dataguard.disabled')}
	/>{/snippet}
{#snippet eventsCell(p: DlpPolicy)}{#if perPolicy}{formatNumber(perPolicy[p.id] ?? 0)}{:else}<Empty
		/>{/if}{/snippet}
{#snippet editCell(p: DlpPolicy)}<Button
		size="sm"
		aria-label="{t('common.edit')}: {p.name}"
		onclick={() => (sheet = { policy: p })}>{t('common.edit')}</Button
	>{/snippet}

{#snippet eventTimeCell(e: DlpEvent)}<Time value={e.created_at} />{/snippet}
{#snippet eventDeviceCell(e: DlpEvent)}{#if e.device_id}<ValueCopy value={e.device_id} />{:else}<Empty
		/>{/if}{/snippet}
{#snippet eventPolicyCell(e: DlpEvent)}{#if e.policy_name}{e.policy_name}{:else}<Empty />{/if}{/snippet}
{#snippet eventActionCell(e: DlpEvent)}{#if e.action}{actionLabel(t, e.action)}{:else}<Empty />{/if}{/snippet}
{#snippet eventDetailCell(e: DlpEvent)}{#if e.event_source === 'file'}{@const fd =
			fileEventDetails(
				e
			)}{#if fd.count !== undefined || fd.direction || fd.files.length}{#if fd.count !== undefined}{t(
					pluralKey('dataguard.event_files_one', 'dataguard.event_files_many', fd.count),
					{ count: formatNumber(fd.count) }
				)}{/if}{#if fd.direction}<span class="cell-sub"
					>{t(
						fd.direction === 'incoming' ? 'dataguard.event_dir_incoming' : 'dataguard.event_dir_outgoing'
					)}</span
				>{/if}{#if fd.files.length}<span class="cell-sub">{eventFileNames(fd.files)}</span>{/if}{:else}<Empty
			/>{/if}{:else}{@const d = detailText(e)}{#if d}{d}{:else}<Empty />{/if}{/if}{/snippet}

{#snippet reportDeviceCell(d: DlpDeviceReport)}<span class="strong">{d.hostname || d.device_id}</span
	>{#if d.hostname}<span class="cell-sub"><ValueCopy value={String(d.device_id)} /></span>{/if}{/snippet}
{#snippet reportAppliesCell(d: DlpDeviceReport)}{@const s = appliesState(d.types)}<span
		class="applies applies-{s}">{appliesLabel(s)}</span
	>{/snippet}
{#snippet reportSinceCell(d: DlpDeviceReport)}{@const since = appliesSince(d.types)}{#if since}<Time
			value={since}
		/>{:else}<Empty />{/if}{/snippet}
{#snippet reportDetailCell(d: DlpDeviceReport)}{@const rs = reasons(d)}{#if rs.length}<ul class="reasons">
			{#each rs as r, i (i)}<li>{r}</li>{/each}
		</ul>{:else}<Empty />{/if}{/snippet}

{#if !allowed}
	<NoAccess />
{:else}
	<div class="page page-wide dg-page">
		<div class="page-head">
			<h1>{t('nav.dataguard')}</h1>
			<p class="page-description">{t('dataguard.page_description')}</p>
		</div>
		<!-- From which app version the rules count, and that MeshAgent computers
		     don't apply them. Said once at the top for the whole page. -->
		<div class="client-note">
			<Notice
				id="dg-client-note"
				tone="info"
				message={t('dataguard.client_note', { version: DLP_MIN_APP_VERSION })}
			/>
		</div>

		<Tabs {tabs} value={shownTab} label={t('dataguard.views_label')} onchange={selectTab}>
			{#snippet children(id)}
				{#if id === 'policies'}
					<div class="panel">
						<Toolbar>
							{#snippet search()}<SearchField
									label={t('dataguard.search_policies')}
									bind:value={policyQuery}
								/>{/snippet}
							<!-- Right after the search, not alone at the far end of a wide page -->
							<Button
								variant="primary"
								icon={ICONS.add}
								bind:element={createBtn}
								onclick={() => (sheet = { policy: null })}>{t('dataguard.create_policy')}</Button
							>
						</Toolbar>
						{#if policiesLoaded && policies.length}
							<CountLine
								text={t(
									pluralKey('dataguard.policy_count_one', 'dataguard.policy_count_many', policies.length)
								)}
								values={{ count: policies.length, enabled: enabledCount }}
							/>
						{/if}
						<Table
							rows={shownPolicies}
							columns={policyColumns}
							key={(p) => p.id}
							label={t('dataguard.tab_policies')}
							onrowclick={(p) => (sheet = { policy: p })}
							loading={!policiesLoaded}
							loadingText={t('dataguard.loading_policies')}
							error={policiesError && !policies.length ? policiesError : null}
							onretry={() => void loadPolicies()}
							emptyText={policyQuery.trim()
								? t('dataguard.empty_policies_filtered')
								: t('dataguard.empty_policies')}
						/>
					</div>
				{:else if id === 'events'}
					<div class="panel">
						<Toolbar>
							{#snippet search()}<SearchField
									label={t('dataguard.search_events')}
									bind:value={eventQuery}
								/>{/snippet}
							<SegmentedFilter
								label={t('dataguard.action')}
								options={actionOptions}
								bind:value={eventAction}
							/>
						</Toolbar>
						{#if stats && stats.total}
							<CountLine
								text={t(pluralKey('dataguard.event_count_one', 'dataguard.event_count_many', stats.total))}
								values={{ count: stats.total, blocked: stats.blocked, logged: stats.logged }}
							/>
							<ShareBar parts={eventShare} label={t('dataguard.tab_events')} />
						{/if}
						<Table
							rows={keyedEvents}
							columns={eventColumns}
							key={(e) => e.id ?? ''}
							label={t('dataguard.tab_events')}
							loading={!eventsLoaded}
							loadingText={t('dataguard.loading_events')}
							error={eventsError && !events.length ? eventsError : null}
							onretry={() => void loadEvents()}
							emptyText={eventQuery.trim() || eventAction
								? t('dataguard.empty_events_filtered')
								: t('dataguard.empty_events')}
						/>
						{#if eventsError && events.length}
							<Notice tone="danger" role="alert" message={eventsError} />
						{/if}
						{#if moreEvents}
							<div class="more">
								<Button busy={loadingOlder} onclick={() => void loadOlder()}
									>{tf('dataguard.older_events', 'Older events')}</Button
								>
							</div>
						{/if}
					</div>
				{:else}
					<div class="panel">
						<Toolbar>
							{#snippet search()}<SearchField
									label={t('dataguard.search_devices')}
									bind:value={reportQuery}
								/>{/snippet}
							<SegmentedFilter
								label={t('dataguard.applies')}
								options={stateOptions}
								bind:value={reportState}
							/>
						</Toolbar>
						<Table
							rows={shownReports}
							columns={reportColumns}
							key={(d) => String(d.device_id)}
							label={t('dataguard.tab_devices')}
							loading={!reportsLoaded}
							loadingText={t('dataguard.loading_devices')}
							error={reportsError && !reports.length ? reportsError : null}
							onretry={() => void loadReports()}
							emptyText={reportQuery.trim()
								? t('dataguard.empty_devices_filtered')
								: t('dataguard.empty_devices')}
						/>
						{#if reportsError && reports.length}
							<Notice tone="danger" role="alert" message={reportsError} />
						{/if}
					</div>
				{/if}
			{/snippet}
		</Tabs>
	</div>
{/if}

{#if sheet}
	<PolicySheet
		policy={sheet.policy}
		onclose={() => (sheet = null)}
		onsaved={() => {
			sheet = null;
			void loadPolicies();
		}}
		ondeleted={() => {
			sheet = null;
			// The row and its sheet are gone; focus stays on the page
			createBtn?.focus();
			void loadPolicies();
		}}
	/>
{/if}

<style>
	.panel {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		padding-top: 0;
	}
	.strong {
		font-weight: var(--strong);
	}
	.more {
		display: flex;
		justify-content: center;
	}
	.dg-page :global(.cell-sub) {
		display: block;
		color: var(--text-muted);
		font-size: var(--text-sm);
		font-weight: 400;
	}
	.dg-page :global(td.col-time) {
		white-space: nowrap;
	}
	.client-note {
		max-width: var(--measure);
		/* Sit close to the heading, not in the page's full gap, as on other pages */
		margin-block: calc(var(--space-3) - var(--space-6));
	}
	/* Plain coloured words, not a pill (design: no text pills) */
	.applies {
		font-weight: var(--strong);
	}
	.applies-all {
		color: var(--success);
	}
	.applies-part {
		color: var(--warning);
	}
	.applies-none {
		color: var(--text-muted);
	}
	.dg-page :global(ul.reasons) {
		margin: 0;
		padding-inline-start: 1.1em;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.dg-page :global(td.col-scope) {
		max-width: 24ch;
		overflow-wrap: anywhere;
	}
	/* Event details are JSON from the device: wrap anywhere, keep rows short */
	.dg-page :global(td.col-detail) {
		max-width: 40ch;
		overflow-wrap: anywhere;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
</style>
