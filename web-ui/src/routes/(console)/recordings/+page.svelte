<!--
  Recordings (/recordings, recording.view): the session recordings the
  server keeps, newest first, of the devices the account sees. Search by
  device and by person, a date range, pages of 50. A click opens the
  recording in a sheet: the video (WebM or MP4) or the terminal (asciicast)
  with seeking, what it recorded, Download (recording.download) and Delete
  (recording.delete). A recording under a legal hold has a Legal hold tag
  with the reason on hover; the list filters by it, and recording.hold
  puts a recording on hold, changes the reason and lifts the hold in the
  sheet. A held recording offers no Delete. Watching, downloading,
  deleting and each change of a hold write an audit entry. ?id= opens one recording (the audit log and the session
  history link here), ?device_id= lists one device's. The rules and the
  storage are in Settings, Recordings.
-->
<script lang="ts">
	import { page } from '$app/state';
	import { untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import {
		deleteRecording,
		downloadUrl,
		getRecording,
		getUsage,
		holdRecording,
		listRecordings,
		mediaUrl,
		mediaProblem,
		releaseRecording,
		type Recording,
		type Usage
	} from '#lib/api/recordings.ts';
	import { formatBytes, formatClock, formatDateTime, formatPercent } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import CastPlayer from '#lib/recordings/CastPlayer.svelte';
	import {
		holdLine,
		isText,
		kindLabel,
		listQuery,
		stateLabel,
		type Filters,
		type HoldFilter
	} from '#lib/recordings/words.ts';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Pagination from '#lib/ui/Pagination.svelte';
	import SearchField from '#lib/ui/SearchField.svelte';
	import SegmentedFilter from '#lib/ui/SegmentedFilter.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Tag from '#lib/ui/Tag.svelte';
	import Time from '#lib/ui/Time.svelte';
	import Toolbar from '#lib/ui/Toolbar.svelte';
	import { confirm, prompt } from '#lib/ui/dialogs.svelte.ts';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';

	const allowed = can('recording.view');
	const mayDownload = can('recording.download');
	const mayDelete = can('recording.delete');
	const mayHold = can('recording.hold');
	const PAGE_SIZE = 50;

	const params = untrack(() => page.url.searchParams);
	let filters = $state<Filters>({ device: '', person: '', from: '', to: '', hold: '' });
	const deviceId = params.get('device_id') ?? '';
	let pageNo = $state(1);
	let rows = $state.raw<Recording[]>([]);
	let total = $state(0);
	let loaded = $state(false);
	let loadError = $state<string | null>(null);
	let usage = $state.raw<Usage | null>(null);
	let open = $state.raw<Recording | null>(null);
	/** Why the open recording's video can't play, from the server */
	let playError = $state('');
	$effect(() => {
		void open;
		playError = '';
	});
	let busy = $state(false);

	let requests: AbortController | null = null;
	async function load() {
		requests?.abort();
		const ctl = new AbortController();
		requests = ctl;
		try {
			const q = listQuery(filters, pageNo, PAGE_SIZE);
			if (deviceId) q.device_id = deviceId;
			const out = await listRecordings(q, ctl.signal);
			if (ctl.signal.aborted) return;
			// The last recording of the last page is gone: the page before it loads
			const last = Math.max(1, Math.ceil(out.total / PAGE_SIZE));
			if (pageNo > last) {
				pageNo = last;
				return;
			}
			rows = out.recordings;
			total = out.total;
			loadError = null;
		} catch (err) {
			if (ctl.signal.aborted) return;
			loadError = err instanceof Error ? err.message : t('errors.server_error');
		} finally {
			if (!ctl.signal.aborted) loaded = true;
		}
	}

	// The search waits for a pause in typing. Without Recordings view the
	// page shows no access and asks nothing (#635)
	$effect(() => {
		if (!allowed) return;
		const f = { ...filters };
		const p = pageNo;
		const timer = setTimeout(() => {
			void f;
			void p;
			void load();
		}, 200);
		return () => clearTimeout(timer);
	});

	$effect(() => {
		if (!allowed) return;
		void getUsage()
			.then((u) => (usage = u))
			.catch(() => {});
		const id = params.get('id');
		if (id)
			void getRecording(id)
				.then((r) => (open = r))
				.catch((err) => toast.error(err instanceof Error ? err.message : t('errors.server_error')));
	});

	function setFilter(key: keyof Filters, value: string) {
		filters = { ...filters, [key]: value };
		pageNo = 1;
	}

	const holdOptions = $derived<{ value: HoldFilter; label: string }[]>([
		{ value: '', label: tf('recordings.filter_all', 'All') },
		{ value: 'held', label: tf('recordings.filter_held', 'Held') },
		{ value: 'not_held', label: tf('recordings.filter_not_held', 'Not held') }
	]);

	/** A recording changed in the sheet: the sheet and its row show it */
	function changed(r: Recording) {
		open = r;
		rows = rows.map((x) => (x.id === r.id ? r : x));
	}

	async function hold(r: Recording) {
		const reason = await prompt({
			title: r.held
				? tf('recordings.hold_change_title', 'Change the reason of the hold')
				: tf('recordings.hold_title', 'Put this recording on legal hold?'),
			message: tf(
				'recordings.hold_message',
				'A held recording is kept past its retention, and nobody can delete it until the hold is lifted. The reason goes into the audit log.'
			),
			label: tf('recordings.hold_reason', 'Reason'),
			hint: tf(
				'recordings.hold_reason_hint',
				'For example a case or request number. At most 500 characters.'
			),
			value: r.held ? r.hold_reason : '',
			required: true,
			confirmLabel: r.held
				? tf('recordings.hold_change', 'Change reason')
				: tf('recordings.hold', 'Put on hold')
		});
		if (reason === null) return;
		busy = true;
		try {
			const now = await holdRecording(r.id, reason);
			toast.success(
				r.held
					? tf('recordings.hold_changed', 'The reason of the hold is changed.')
					: tf('recordings.hold_done', 'The recording is on legal hold.')
			);
			changed(now);
			void load();
		} catch (err) {
			toast.error(err instanceof Error ? err.message : t('errors.server_error'));
		} finally {
			busy = false;
		}
	}

	async function release(r: Recording) {
		const ok = await confirm({
			title: tf('recordings.release_title', 'Lift the legal hold?'),
			message: tf(
				'recordings.release_message',
				'The recording of {device} from {when} goes back to its retention and can be deleted again.',
				{ device: r.device_name || r.device_id, when: formatDateTime(r.started_at) }
			),
			confirmLabel: tf('recordings.release', 'Lift hold')
		});
		if (!ok) return;
		busy = true;
		try {
			const now = await releaseRecording(r.id);
			toast.success(tf('recordings.released', 'The legal hold is lifted.'));
			changed(now);
			void load();
		} catch (err) {
			toast.error(err instanceof Error ? err.message : t('errors.server_error'));
		} finally {
			busy = false;
		}
	}

	async function remove(r: Recording) {
		const ok = await confirm({
			title: tf('recordings.delete_title', 'Delete this recording?'),
			message: tf(
				'recordings.delete_message',
				'The recording of {device} from {when} is deleted on the server. This cannot be undone.',
				{ device: r.device_name || r.device_id, when: formatDateTime(r.started_at) }
			),
			confirmLabel: tf('recordings.delete', 'Delete'),
			danger: true
		});
		if (!ok) return;
		busy = true;
		try {
			await deleteRecording(r.id);
			toast.success(tf('recordings.deleted', 'The recording was deleted.'));
			open = null;
			void load();
		} catch (err) {
			toast.error(err instanceof Error ? err.message : t('errors.server_error'));
			// Someone put it on hold meanwhile: the sheet shows the hold
			if (err instanceof ApiError && err.code === 'recording_held')
				void getRecording(r.id)
					.then(changed)
					.catch(() => {});
		} finally {
			busy = false;
		}
	}

	const name = (r: Recording) => r.device_name || r.device_id;

	const columns = $derived<Column<Recording>[]>([
		{ id: 'device', label: tf('recordings.col_device', 'Device'), cell: deviceCell, primary: true },
		{ id: 'person', label: tf('recordings.col_person', 'Person'), cell: personCell },
		{ id: 'started', label: tf('recordings.col_started', 'Started'), cell: startedCell, class: 'col-nowrap' },
		{ id: 'length', label: tf('recordings.col_length', 'Length'), cell: lengthCell, align: 'num' },
		{ id: 'kind', label: tf('recordings.col_kind', 'Kind'), cell: kindCell },
		{ id: 'size', label: tf('recordings.col_size', 'Size'), cell: sizeCell, align: 'num' },
		{ id: 'state', label: tf('recordings.col_state', 'State'), cell: stateCell },
		{ id: 'hold', label: tf('recordings.col_hold', 'Hold'), cell: holdCell }
	]);
</script>

{#snippet deviceCell(r: Recording)}{#if r.device_name && r.device_name !== r.device_id}<span
			>{r.device_name}</span
		><span class="cell-sub mono">{r.device_id}</span>{:else}<span class="mono">{r.device_id}</span
		>{/if}{/snippet}
{#snippet personCell(r: Recording)}{r.username ||
		(r.source === 'client' ? tf('recordings.person_app', 'NeoDesk Desktop') : '')}{/snippet}
{#snippet startedCell(r: Recording)}<Time
		value={new Date(r.started_at).toISOString()}
		relative={false}
	/>{/snippet}
{#snippet lengthCell(r: Recording)}<span class="mono">{formatClock(r.duration_ms / 1000)}</span>{/snippet}
{#snippet kindCell(r: Recording)}{kindLabel(r.kind)}{/snippet}
{#snippet sizeCell(r: Recording)}{formatBytes(r.size_bytes)}{/snippet}
{#snippet stateCell(r: Recording)}{stateLabel(r.state)}{/snippet}
{#snippet holdCell(r: Recording)}{#if r.held}<Tag
			label={tf('recordings.held', 'Legal hold')}
			icon={ICONS.hold}
			title={holdLine(r)}
		/>{/if}{/snippet}

{#if !allowed}
	<NoAccess />
{:else}
	<div class="page page-wide recordings-page">
		<div class="page-head">
			<h1>{tf('recordings.title', 'Recordings')}</h1>
			<p class="page-description">
				{tf(
					'recordings.page_description',
					'Remote sessions the server keeps: from the browser viewer, from NeoDesk Desktop and terminal sessions as text.'
				)}
				{#if can('server.config')}
					<a href={link('/settings?tab=recordings')}>{tf('recordings.settings_link', 'Rules and storage')}</a>
				{/if}
			</p>
		</div>
		{#if usage?.full}
			<Notice
				tone="danger"
				message={tf(
					'recordings.full_notice',
					'The recording storage is full. New recordings are refused, and sessions that must be recorded do not start.'
				)}
			/>
		{:else if usage?.warning}
			<Notice
				tone="warning"
				message={tf('recordings.warning_notice', 'The recording storage is {percent} full.', {
					percent: formatPercent(usage.percent)
				})}
			/>
		{/if}
		<section class="section">
			<Toolbar>
				{#snippet search()}<SearchField
						label={tf('recordings.search_device', 'Device')}
						value={filters.device}
						oninput={(e) => setFilter('device', (e.currentTarget as HTMLInputElement).value)}
					/>{/snippet}
				<SearchField
					label={tf('recordings.search_person', 'Person')}
					value={filters.person}
					oninput={(e) => setFilter('person', (e.currentTarget as HTMLInputElement).value)}
				/>
				<fieldset class="range">
					<legend class="sr-only">{tf('recordings.date_range', 'Date range')}</legend>
					<label class="date">
						<span>{tf('recordings.from', 'From')}</span>
						<Input
							type="date"
							value={filters.from}
							max={filters.to || undefined}
							oninput={(e) => setFilter('from', (e.currentTarget as HTMLInputElement).value)}
						/>
					</label>
					<label class="date">
						<span>{tf('recordings.to', 'To')}</span>
						<Input
							type="date"
							value={filters.to}
							min={filters.from || undefined}
							oninput={(e) => setFilter('to', (e.currentTarget as HTMLInputElement).value)}
						/>
					</label>
				</fieldset>
				<SegmentedFilter
					label={tf('recordings.filter_hold', 'Legal hold')}
					options={holdOptions}
					value={filters.hold ?? ''}
					onchange={(v) => setFilter('hold', v)}
				/>
				{#snippet end()}<Button icon={ICONS.refresh} onclick={() => void load()}
						>{tf('recordings.refresh', 'Refresh')}</Button
					>{/snippet}
			</Toolbar>
			<Table
				{rows}
				{columns}
				key={(r) => r.id}
				label={tf('recordings.title', 'Recordings')}
				onrowclick={(r) => (open = r)}
				loading={!loaded}
				error={loadError}
				onretry={() => void load()}
				emptyText={filters.device || filters.person || filters.from || filters.to || filters.hold
					? tf('recordings.no_match', 'No recording matches.')
					: tf('recordings.empty', 'No recordings yet.')}
			/>
			{#if total > PAGE_SIZE}
				<Pagination
					page={pageNo}
					pageCount={Math.ceil(total / PAGE_SIZE)}
					{total}
					pageSize={PAGE_SIZE}
					onchange={(p) => (pageNo = p)}
				/>
			{/if}
		</section>
	</div>

	{#if open}
		{@const r = open}
		<Sheet
			wide
			title={tf('recordings.sheet_title', 'Recording of {device}', { device: name(r) })}
			subtitle={formatDateTime(r.started_at)}
			onclose={() => (open = null)}
		>
			<div class="player">
				{#if isText(r)}
					<CastPlayer
						src={mediaUrl(r.id)}
						label={tf('recordings.terminal_label', 'Terminal session on {device}', { device: name(r) })}
					/>
				{:else}
					<!-- svelte-ignore a11y_media_has_caption (a screen recording has no speech to caption) -->
					<video
						class="video"
						src={mediaUrl(r.id)}
						controls
						preload="metadata"
						onerror={async () => {
							const reason = await mediaProblem(r.id).catch(() => '');
							if (open?.id === r.id)
								playError = [t('recordings.cant_play'), reason].filter(Boolean).join(' ');
						}}
					></video>
					{#if playError}
						<p class="play-error" role="alert">{playError}</p>
					{/if}
				{/if}
			</div>
			<dl class="facts">
				<dt>{tf('recordings.col_device', 'Device')}</dt>
				<dd><span>{name(r)}</span> <span class="mono">{r.device_id}</span></dd>
				<dt>{tf('recordings.col_person', 'Person')}</dt>
				<dd>{r.username || '-'}</dd>
				<dt>{tf('recordings.col_kind', 'Kind')}</dt>
				<dd>{kindLabel(r.kind)}</dd>
				<dt>{tf('recordings.col_length', 'Length')}</dt>
				<dd class="mono">{formatClock(r.duration_ms / 1000)}</dd>
				<dt>{tf('recordings.col_size', 'Size')}</dt>
				<dd>{formatBytes(r.size_bytes)}</dd>
				<dt>{tf('recordings.col_state', 'State')}</dt>
				<dd>{stateLabel(r.state)}</dd>
				<dt>{tf('recordings.held', 'Legal hold')}</dt>
				<dd>
					{#if r.held}
						<span
							>{tf('recordings.held_since', 'Since {when}, by {name}', {
								when: formatDateTime(r.held_at),
								name: r.hold_by || '-'
							})}</span
						>
						<span class="hold-reason">{r.hold_reason}</span>
					{:else}
						{tf('recordings.not_held', 'None')}
					{/if}
				</dd>
				<dt>{tf('recordings.encrypted', 'Encrypted on the server')}</dt>
				<dd>{r.encrypted ? t('settings.side.on') : t('settings.side.off')}</dd>
				{#if r.session_id !== null}
					<dt>{tf('recordings.session', 'Connection session')}</dt>
					<dd class="mono">{r.session_id}</dd>
				{/if}
			</dl>
			{#snippet footer()}
				{#if mayHold && r.held}
					<Button icon={ICONS.edit} {busy} onclick={() => void hold(r)}
						>{tf('recordings.hold_change', 'Change reason')}</Button
					>
					<Button icon={ICONS.release} {busy} onclick={() => void release(r)}
						>{tf('recordings.release', 'Lift hold')}</Button
					>
				{:else if mayHold}
					<Button icon={ICONS.hold} {busy} onclick={() => void hold(r)}
						>{tf('recordings.hold', 'Put on hold')}</Button
					>
				{/if}
				{#if mayDelete && !r.held}
					<Button variant="danger" icon={ICONS.delete} {busy} onclick={() => void remove(r)}
						>{tf('recordings.delete', 'Delete')}</Button
					>
				{/if}
				{#if mayDownload}
					<Button icon="download" href={downloadUrl(r.id)} download
						>{tf('recordings.download', 'Download')}</Button
					>
				{/if}
				<Button onclick={() => (open = null)}>{t('actions.close')}</Button>
			{/snippet}
		</Sheet>
	{/if}
{/if}

<style>
	.range {
		display: flex;
		gap: var(--space-2);
		border: 0;
		padding: 0;
		margin: 0;
	}
	.date {
		display: flex;
		align-items: center;
		gap: var(--space-1);
		font-size: var(--text-sm);
	}
	.player {
		margin-bottom: var(--space-3);
	}
	.play-error {
		margin: var(--space-2) 0 0;
		color: var(--danger);
		font-size: var(--text-sm);
	}
	.video {
		width: 100%;
		max-height: 70vh;
		background: #000;
		border-radius: var(--radius);
	}
	.facts {
		display: grid;
		grid-template-columns: max-content 1fr;
		gap: var(--space-1) var(--space-3);
		margin: 0;
	}
	.facts dt {
		color: var(--text-muted);
	}
	.facts dd {
		margin: 0;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.hold-reason {
		display: block;
	}
</style>
