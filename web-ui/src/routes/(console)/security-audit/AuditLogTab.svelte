<!--
  Audit log tab: what people did in this console. Search, a kind filter
  and a date range (in the URL as ?q=, ?type=, ?from= and ?to=) run on the
  server over the whole log (GET /api/settings/audit/search), 50 entries a
  page, long details cut after two lines. Export CSV downloads every entry
  the filters keep (GET /api/settings/audit/export).
-->
<script lang="ts" module>
	/** The filters in the URL; the dates as YYYY-MM-DD */
	export interface AuditFilters {
		q: string;
		type: string;
		from: string;
		to: string;
	}
</script>

<script lang="ts">
	import { recordingInAudit } from '#lib/recordings/words.ts';
	import { untrack } from 'svelte';
	import { reloadWhileShown } from '#lib/state/live.ts';
	import { exportAuditLog, listAvatarVersions, searchAuditLog } from '#lib/api/audit.ts';
	import { i18n, t, tf } from '#lib/i18n/i18n.svelte.ts';
	import DetailsText from '#lib/people/DetailsText.svelte';
	import {
		AUDIT_FILTERS,
		auditQuery,
		isAuditFilter,
		toAuditEntries,
		type AuditEntry,
		type AuditFilter
	} from '#lib/people/audit.ts';
	import Button from '#lib/ui/Button.svelte';
	import CountLine from '#lib/ui/CountLine.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Pagination from '#lib/ui/Pagination.svelte';
	import SearchField from '#lib/ui/SearchField.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Tag from '#lib/ui/Tag.svelte';
	import Time from '#lib/ui/Time.svelte';
	import Toolbar from '#lib/ui/Toolbar.svelte';
	import User from '#lib/ui/User.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import { link } from '#lib/nav.ts';
	import { can } from '#lib/state/session.svelte.ts';

	/** Entries about a recording link to it (Recordings, recording.view) */
	const canWatch = can('recording.view');

	const PAGE_SIZE = 50;
	const DAY = /^\d{4}-\d{2}-\d{2}$/;

	interface Props {
		filters: AuditFilters;
		/** The search or a filter changed: the page writes them into the URL */
		onfilter: (filters: AuditFilters) => void;
	}

	let { filters, onfilter }: Props = $props();

	const uid = $props.id();

	let entries = $state.raw<AuditEntry[]>([]);
	/** How many entries match, and how many the log holds */
	let total = $state(0);
	let all = $state(0);
	/** The account is limited to some devices and gets only some entries */
	let limited = $state(false);
	let avatars = $state.raw(new Map<string, string>());
	let loaded = $state(false);
	let loadError = $state<string | null>(null);
	let pageNo = $state(1);
	let exporting = $state(false);

	const start = untrack(() => filters);
	let searchInput = $state(start.q);
	let query = $state(start.q);
	let kind = $state<AuditFilter | ''>(isAuditFilter(start.type) ? start.type : '');
	let from = $state(DAY.test(start.from) ? start.from : '');
	let to = $state(DAY.test(start.to) ? start.to : '');

	// The page's filters follow the address (a link, Back): take them over
	$effect(() => {
		const f = filters;
		untrack(() => {
			const nextKind = isAuditFilter(f.type) ? f.type : '';
			const nextFrom = DAY.test(f.from) ? f.from : '';
			const nextTo = DAY.test(f.to) ? f.to : '';
			if (f.q === query && nextKind === kind && nextFrom === from && nextTo === to) return;
			searchInput = f.q;
			query = f.q;
			kind = nextKind;
			from = nextFrom;
			to = nextTo;
			pageNo = 1;
		});
	});

	/** The filters as the server reads them */
	const serverQuery = () => auditQuery({ q: query, type: kind, from, to }, i18n.strings.audit);

	let requests: AbortController | null = null;

	/** quiet: a reload in the background keeps the list on screen while it runs */
	async function load(quiet = false) {
		requests?.abort();
		const ctl = new AbortController();
		requests = ctl;
		if (!quiet) {
			loaded = false;
			loadError = null;
		}
		try {
			const [page, pics] = await Promise.all([
				searchAuditLog({ ...serverQuery(), limit: PAGE_SIZE, offset: (pageNo - 1) * PAGE_SIZE }, ctl.signal),
				listAvatarVersions(ctl.signal).catch(() => new Map<string, string>())
			]);
			if (ctl.signal.aborted) return;
			entries = toAuditEntries(page.rows, t);
			total = page.total;
			all = page.all;
			limited = page.limited;
			avatars = pics;
			loadError = null;
		} catch {
			if (ctl.signal.aborted) return;
			// A failed reload keeps the list it has
			if (!quiet) loadError = t('security_audit.audit_load_failed');
		} finally {
			if (!ctl.signal.aborted) loaded = true;
		}
	}

	// Loads again whenever the search, a filter or the page changes
	$effect(() => {
		void [query, kind, from, to, pageNo];
		untrack(() => void load());
	});
	$effect(() => () => requests?.abort());
	// New entries come in all the time: the log loads again every 30 s while on screen
	$effect(() => reloadWhileShown(() => load(true)));

	function changed() {
		pageNo = 1;
		onfilter({ q: query, type: kind, from, to });
	}

	// The search waits for a pause in typing
	$effect(() => {
		const v = searchInput.trim();
		if (v === untrack(() => query)) return;
		const timer = setTimeout(() => {
			query = v;
			changed();
		}, 250);
		return () => clearTimeout(timer);
	});

	function setKind(next: AuditFilter | '') {
		kind = next;
		changed();
	}

	function setDate(which: 'from' | 'to', value: string) {
		const v = DAY.test(value) ? value : '';
		if (which === 'from') from = v;
		else to = v;
		changed();
	}

	async function exportCsv() {
		if (exporting) return;
		exporting = true;
		try {
			const { blob, filename } = await exportAuditLog(serverQuery());
			const url = URL.createObjectURL(blob);
			const a = document.createElement('a');
			a.href = url;
			a.download = filename;
			a.click();
			setTimeout(() => URL.revokeObjectURL(url), 1000);
		} catch (err) {
			const reason = err instanceof Error && err.message ? ` ${err.message}` : '';
			toast.error(`${t('customfields.export_failed')}${reason}`);
		} finally {
			exporting = false;
		}
	}

	const pageCount = $derived(Math.max(1, Math.ceil(total / PAGE_SIZE)));

	const filterOptions = $derived([
		{ value: '' as AuditFilter | '', label: t('security_audit.filter_all') },
		...AUDIT_FILTERS.map((f) => ({ value: f as AuditFilter | '', label: t(`security_audit.filter_${f}`) }))
	]);

	const person = (e: AuditEntry) =>
		e.userId
			? {
					id: e.userId,
					username: e.who,
					has_avatar: avatars.has(e.userId),
					avatar_version: avatars.get(e.userId) ?? null
				}
			: e.who;

	const columns = $derived<Column<AuditEntry>[]>([
		{ id: 'time', label: t('security_audit.col_time'), cell: timeCell, class: 'col-time' },
		{ id: 'who', label: t('security_audit.col_who'), cell: whoCell, class: 'col-who' },
		{ id: 'action', label: t('security_audit.col_action'), cell: actionCell },
		{ id: 'device', label: t('security_audit.col_device'), cell: deviceCell, class: 'col-device' },
		{ id: 'details', label: t('security_audit.col_details'), cell: detailsCell, class: 'col-details' },
		{ id: 'ip', label: t('security_audit.col_ip'), cell: ipCell, class: 'col-ip' }
	]);
</script>

{#snippet timeCell(e: AuditEntry)}<Time value={e.time} relative={false} seconds />{/snippet}
{#snippet whoCell(e: AuditEntry)}<User user={person(e)} avatar />{/snippet}
{#snippet actionCell(e: AuditEntry)}{#if e.label}<Tag label={e.label} />{/if}{/snippet}
{#snippet deviceCell(e: AuditEntry)}<ValueCopy value={e.device} />{/snippet}
{#snippet detailsCell(e: AuditEntry)}{@const rec = canWatch
		? recordingInAudit(e.action, e.raw)
		: ''}<DetailsText text={e.details} />{#if rec}
		<a class="rec-link" href={link(`/recordings?id=${encodeURIComponent(rec)}`)}
			>{tf('recordings.watch', 'Watch recording')}</a
		>{/if}{/snippet}
{#snippet ipCell(e: AuditEntry)}<ValueCopy value={e.ip} />{/snippet}

<section class="section" aria-labelledby="{uid}-title">
	<h2 id="{uid}-title" class="sr-only">{t('security_audit.tab_audit_log')}</h2>
	<p class="section-note">
		{limited ? t('security_audit.limited_note') : t('security_audit.audit_log_note')}
	</p>
	<Toolbar>
		{#snippet search()}<SearchField
				label={t('security_audit.audit_search')}
				bind:value={searchInput}
			/>{/snippet}
		<label class="filter">
			<span>{t('security_audit.show')}</span>
			<Select
				options={filterOptions}
				value={kind}
				onchange={(e) => setKind((e.currentTarget as HTMLSelectElement).value as AuditFilter | '')}
			/>
		</label>
		<fieldset class="range">
			<legend class="sr-only">{t('activity.date_range')}</legend>
			<label class="date">
				<span>{t('activity.filter_from')}</span>
				<Input
					type="date"
					value={from}
					max={to || undefined}
					onchange={(e) => setDate('from', (e.currentTarget as HTMLInputElement).value)}
				/>
			</label>
			<label class="date">
				<span>{t('activity.filter_to')}</span>
				<Input
					type="date"
					value={to}
					min={from || undefined}
					onchange={(e) => setDate('to', (e.currentTarget as HTMLInputElement).value)}
				/>
			</label>
		</fieldset>
		{#snippet end()}<Button
				icon={ICONS.export}
				busy={exporting}
				disabled={!loaded || !!loadError || total === 0}
				onclick={() => void exportCsv()}>{t('reports.generate_csv')}</Button
			><Button icon={ICONS.refresh} onclick={() => void load()}>{t('security_audit.refresh')}</Button
			>{/snippet}
	</Toolbar>
	<div class="count" aria-live="polite">
		{#if loaded && !loadError}
			{#if total !== all}
				<CountLine text={t('security_audit.audit_count_filtered')} values={{ shown: total, total: all }} />
			{:else}
				<CountLine text={t('security_audit.audit_count')} values={{ total: all }} />
			{/if}
		{/if}
	</div>
	<div class="log-table">
		<Table
			rows={entries}
			{columns}
			key={(e) => e.key}
			label={t('security_audit.tab_audit_log')}
			loading={!loaded}
			error={loadError}
			onretry={() => void load()}
			emptyText={all ? t('security_audit.audit_no_match') : t('security_audit.audit_empty')}
		/>
	</div>
	{#if pageCount > 1}
		<Pagination
			page={Math.min(pageNo, pageCount)}
			{pageCount}
			label={tf('pagination.pages_of', 'Pages of {name}', { name: t('security_audit.tab_audit_log') })}
			onchange={(p) => (pageNo = p)}
		/>
	{/if}
</section>

<style>
	.filter {
		display: inline-flex;
		align-items: center;
		gap: var(--space-2);
		color: var(--text-muted);
	}
	.range {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2) var(--space-3);
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 0;
	}
	.date {
		display: inline-flex;
		align-items: center;
		gap: var(--space-2);
	}
	.date > span {
		color: var(--text-muted);
	}
	.date :global(.form-input) {
		width: auto;
	}
	.count {
		min-height: 1.5em;
	}
	.log-table {
		container: audittable / inline-size;
	}
	.log-table :global(td.col-time) {
		white-space: nowrap;
	}
	.log-table :global(td.col-details) {
		min-width: 10rem;
		max-width: 36rem;
		overflow-wrap: anywhere;
	}
	@container audittable (max-width: 1040px) {
		.log-table :global(:is(th, td).col-ip) {
			display: none;
		}
		.log-table :global(td.col-time) {
			white-space: normal;
		}
	}
	@container audittable (max-width: 780px) {
		.log-table :global(:is(th, td).col-device) {
			display: none;
		}
	}
	/* The link to the recording on a line of its own, under the details */
	.rec-link {
		display: block;
		width: fit-content;
	}
</style>
