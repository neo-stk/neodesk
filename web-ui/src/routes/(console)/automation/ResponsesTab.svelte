<!--
  Automatic responses (/automation?tab=responses): the fence of automatic
  isolation (off by default; switching it on asks for a confirmation that
  names the stored caps), its caps per hour, the caps of the other
  automatic actions, the rule on the server itself that bans an address
  after many failed sign-ins (switching it on asks for a confirmation that
  says what a ban cuts), and the log of what rules and workflows did by
  themselves, recorded in a dry run, or were kept from doing. Switching
  either on and changing any cap or the ban's length need device.isolate,
  as the server checks: without it the controls are off and say why.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import {
		getAutoResponses,
		setResponseFence,
		type AutoResponseEntry,
		type FenceBody,
		type ResponseFence
	} from '#lib/api/automation.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import SegmentedFilter from '#lib/ui/SegmentedFilter.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import Table from '#lib/ui/Table.svelte';
	import type { Column } from '#lib/ui/table.ts';
	import Time from '#lib/ui/Time.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { outcomeTone, serverWideOnly, FENCE_LIMITS, OUTCOMES } from '#lib/rules/responses.ts';
	import Status from '#lib/ui/Status.svelte';
	import { can } from '#lib/state/session.svelte.ts';

	let { canEdit }: { canEdit: boolean } = $props();

	/** Switching on, the caps and the ban's length need device.isolate (routes/automation/response.go) */
	const canIsolate = $derived(can('device.isolate'));
	const needsIsolate = $derived(canEdit && !canIsolate ? t('auto_response.needs_isolate') : undefined);

	const message = (err: unknown) => (err instanceof Error ? err.message : '');

	let fence = $state<ResponseFence | null>(null);
	let entries = $state.raw<AutoResponseEntry[]>([]);
	let loaded = $state(false);
	let loadError = $state<string | null>(null);
	let wholeServer = $state(false);
	let outcome = $state('');
	let saving = $state(false);
	// What the two switches show; the stored state again when a save fails
	let isolateOn = $state(false);
	let banOn = $state(false);
	let perHour = $state<number | null>(null);
	let perOrg = $state<number | null>(null);
	let perSource = $state<number | null>(null);
	let actionsPerHour = $state<number | null>(null);
	let actionsPerOrg = $state<number | null>(null);
	let actionsPerSource = $state<number | null>(null);
	let banMinutes = $state<number | null>(null);

	/** Shows the stored fence; after a save only in the fields it saved, so what is typed in the others stays */
	function takeFence(f: ResponseFence, saved: FenceBody = f) {
		fence = f;
		if (saved.per_hour_count !== undefined) perHour = f.per_hour_count;
		if (saved.per_org_hour_count !== undefined) perOrg = f.per_org_hour_count;
		if (saved.per_source_hour_count !== undefined) perSource = f.per_source_hour_count;
		if (saved.actions_per_hour_count !== undefined) actionsPerHour = f.actions_per_hour_count;
		if (saved.actions_per_org_hour_count !== undefined) actionsPerOrg = f.actions_per_org_hour_count;
		if (saved.actions_per_source_hour_count !== undefined) actionsPerSource = f.actions_per_source_hour_count;
		if (saved.ban_minutes !== undefined) banMinutes = f.ban_minutes;
		showStored();
	}

	function showStored() {
		isolateOn = fence?.auto_isolate ?? false;
		banOn = fence?.ban_failed_signins ?? false;
	}

	let inflight: AbortController | null = null;

	async function load() {
		inflight?.abort();
		const ctrl = new AbortController();
		inflight = ctrl;
		try {
			const got = await getAutoResponses({ outcome: outcome || undefined }, ctrl.signal);
			if (ctrl.signal.aborted) return;
			// Another filter of the log leaves the fields as they are
			if (!fence) takeFence(got.fence);
			entries = got.entries;
			loadError = null;
		} catch (err) {
			if (ctrl.signal.aborted) return;
			if (serverWideOnly(err)) wholeServer = true;
			else loadError = `${t('auto_response.load_failed')} ${message(err)}`.trim();
		}
		loaded = true;
	}
	$effect(() => {
		void outcome;
		untrack(() => void load());
	});

	async function save(body: FenceBody) {
		saving = true;
		try {
			takeFence(await setResponseFence(body), body);
			toast.success(t('auto_response.saved'));
		} catch (err) {
			showStored();
			toast.error(`${t('auto_response.save_failed')} ${message(err)}`.trim());
		} finally {
			saving = false;
		}
	}

	async function toggleIsolation() {
		if (!isolateOn || !fence) return save({ auto_isolate: false });
		// The caps that hold are the stored ones, not what the fields hold unsaved
		const ok = await confirm({
			title: t('auto_response.confirm_title'),
			message: t('auto_response.confirm_message', {
				per_hour: formatNumber(fence.per_hour_count),
				per_source: formatNumber(fence.per_source_hour_count)
			}),
			confirmLabel: t('auto_response.confirm_on'),
			danger: true
		});
		if (ok) await save({ auto_isolate: true, confirm: true });
		else showStored();
	}

	async function toggleBan() {
		if (!banOn || !fence) return save({ ban_failed_signins: false });
		const ok = await confirm({
			title: t('auto_response.ban_confirm_title'),
			message: t('auto_response.ban_confirm_message', { minutes: formatNumber(fence.ban_minutes) }),
			confirmLabel: t('auto_response.confirm_on'),
			danger: true
		});
		if (ok) await save({ ban_failed_signins: true, confirm: true });
		else showStored();
	}

	/** The caps from the installation's down: whole numbers, none above the one before it */
	const capsWrong = (...caps: (number | null)[]) =>
		caps.some(
			(cap, i) =>
				!Number.isInteger(cap) ||
				(cap ?? 0) < 1 ||
				(cap ?? 0) > (i === 0 ? FENCE_LIMITS.max : (caps[i - 1] ?? 0))
		);

	const capsInvalid = $derived(capsWrong(perHour, perOrg, perSource));
	const actionsInvalid = $derived(capsWrong(actionsPerHour, actionsPerOrg, actionsPerSource));
	const banInvalid = $derived(
		!Number.isInteger(banMinutes) || (banMinutes ?? 0) < 5 || (banMinutes ?? 0) > FENCE_LIMITS.banMax
	);

	const outcomeOptions = $derived([
		{ value: '', label: t('auto_response.outcome_all') },
		...OUTCOMES.map((o) => ({
			value: o,
			label: tf(`auto_response.outcome_${o}`, o)
		}))
	]);

	const columns = $derived<Column<AutoResponseEntry>[]>([
		{ id: 'time', label: t('auto_response.col_time'), cell: timeCell, sortValue: (e) => e.created_at },
		{ id: 'device', label: t('auto_response.col_device'), cell: deviceCell, sortValue: (e) => e.device_id },
		{ id: 'action', label: t('auto_response.col_action'), cell: actionCell, sortValue: (e) => e.action },
		{ id: 'source', label: t('auto_response.col_source'), cell: sourceCell, sortValue: (e) => e.source_name },
		{ id: 'outcome', label: t('auto_response.col_outcome'), cell: outcomeCell, sortValue: (e) => e.outcome }
	]);
</script>

{#snippet timeCell(e: AutoResponseEntry)}<Time value={e.created_at} />{/snippet}
{#snippet deviceCell(e: AutoResponseEntry)}{e.device_id || '–'}{/snippet}
{#snippet actionCell(e: AutoResponseEntry)}<span class="mono">{e.action}</span>{#if e.until}<span
			class="cell-sub">{t('auto_response.until')} <Time value={e.until} /></span
		>{/if}{/snippet}
{#snippet sourceCell(e: AutoResponseEntry)}<span>{e.source_name || e.source}</span><span class="cell-sub"
		>{t('auto_response.as_account', { name: e.account })}{#if e.alert}: {e.alert}{/if}</span
	>{/snippet}
{#snippet outcomeCell(e: AutoResponseEntry)}<Status
		tone={outcomeTone(e.outcome)}
		label={tf(`auto_response.outcome_${e.outcome}`, e.outcome)}
	/>{#if e.reason}<span class="cell-sub">{e.reason}</span>{/if}{/snippet}

<div class="panel">
	<p class="note">{t('auto_response.note')}</p>
	{#if loadError}<Notice tone="danger" message={loadError} />{/if}
	{#if wholeServer}<p>{t('auto_response.server_wide_only')}</p>{/if}
	{#if fence}
		<section class="block" aria-labelledby="fence-title">
			<h3 id="fence-title">{t('auto_response.fence_title')}</h3>
			<Switch
				label={t('auto_response.auto_isolate')}
				hint={t('auto_response.auto_isolate_hint')}
				bind:checked={isolateOn}
				disabled={!canEdit || saving || (!fence.auto_isolate && !canIsolate)}
				onchange={() => void toggleIsolation()}
			/>
			{#if needsIsolate}<p class="hint">{needsIsolate}</p>{/if}
			<div class="row">
				<Field label={t('auto_response.per_hour')} width="short">
					{#snippet children(f)}<Input
							{...f}
							type="number"
							min={1}
							max={FENCE_LIMITS.max}
							step={1}
							disabled={!canEdit || !canIsolate}
							bind:value={perHour}
						/>{/snippet}
				</Field>
				<Field label={t('auto_response.per_org')} width="short">
					{#snippet children(f)}<Input
							{...f}
							type="number"
							min={1}
							max={FENCE_LIMITS.max}
							step={1}
							disabled={!canEdit || !canIsolate}
							bind:value={perOrg}
						/>{/snippet}
				</Field>
				<Field label={t('auto_response.per_source')} width="short">
					{#snippet children(f)}<Input
							{...f}
							type="number"
							min={1}
							max={FENCE_LIMITS.max}
							step={1}
							disabled={!canEdit || !canIsolate}
							bind:value={perSource}
						/>{/snippet}
				</Field>
			</div>
			{#if canEdit && canIsolate}
				<div class="buttons">
					<Button
						flush
						disabled={saving || capsInvalid}
						onclick={() =>
							void save({
								per_hour_count: perHour ?? 0,
								per_org_hour_count: perOrg ?? 0,
								per_source_hour_count: perSource ?? 0
							})}>{t('auto_response.save_caps')}</Button
					>
				</div>
				{#if capsInvalid}<p class="error">
						{t('auto_response.caps_invalid', { max: formatNumber(FENCE_LIMITS.max) })}
					</p>{/if}
			{/if}
		</section>
		<section class="block" aria-labelledby="actions-title">
			<h3 id="actions-title">{t('auto_response.actions_title')}</h3>
			<p class="hint">{t('auto_response.actions_hint')}</p>
			<div class="row">
				<Field label={t('auto_response.actions_per_hour')} width="short">
					{#snippet children(f)}<Input
							{...f}
							type="number"
							min={1}
							max={FENCE_LIMITS.max}
							step={1}
							disabled={!canEdit || !canIsolate}
							bind:value={actionsPerHour}
						/>{/snippet}
				</Field>
				<Field label={t('auto_response.actions_per_org')} width="short">
					{#snippet children(f)}<Input
							{...f}
							type="number"
							min={1}
							max={FENCE_LIMITS.max}
							step={1}
							disabled={!canEdit || !canIsolate}
							bind:value={actionsPerOrg}
						/>{/snippet}
				</Field>
				<Field label={t('auto_response.actions_per_source')} width="short">
					{#snippet children(f)}<Input
							{...f}
							type="number"
							min={1}
							max={FENCE_LIMITS.max}
							step={1}
							disabled={!canEdit || !canIsolate}
							bind:value={actionsPerSource}
						/>{/snippet}
				</Field>
			</div>
			{#if needsIsolate}<p class="hint">{needsIsolate}</p>{/if}
			{#if canEdit && canIsolate}
				<div class="buttons">
					<Button
						flush
						disabled={saving || actionsInvalid}
						onclick={() =>
							void save({
								actions_per_hour_count: actionsPerHour ?? 0,
								actions_per_org_hour_count: actionsPerOrg ?? 0,
								actions_per_source_hour_count: actionsPerSource ?? 0
							})}>{t('auto_response.save_caps')}</Button
					>
				</div>
				{#if actionsInvalid}<p class="error">
						{t('auto_response.caps_invalid', { max: formatNumber(FENCE_LIMITS.max) })}
					</p>{/if}
			{/if}
		</section>
		<section class="block" aria-labelledby="ban-title">
			<h3 id="ban-title">{t('auto_response.ban_title')}</h3>
			<Switch
				label={t('auto_response.ban_on')}
				hint={t('auto_response.ban_hint')}
				bind:checked={banOn}
				disabled={!canEdit || saving || (!fence.ban_failed_signins && (!canIsolate || !fence.ban_file_mode))}
				onchange={() => void toggleBan()}
			/>
			{#if !fence.ban_file_mode}<p class="hint">
					{t('auto_response.ban_needs_file_mode', {
						events: t('wazuh.events_title'),
						delivery: t('wazuh.delivery_mode'),
						file: t('wazuh.mode_file')
					})}
				</p>{/if}
			<Field label={t('auto_response.ban_minutes')} width="short">
				{#snippet children(f)}<Input
						{...f}
						type="number"
						min={5}
						max={FENCE_LIMITS.banMax}
						step={1}
						disabled={!canEdit || !canIsolate}
						bind:value={banMinutes}
					/>{/snippet}
			</Field>
			{#if needsIsolate}<p class="hint">{needsIsolate}</p>{/if}
			{#if canEdit && canIsolate}
				<div class="buttons">
					<Button
						flush
						disabled={saving || banInvalid}
						onclick={() => void save({ ban_minutes: banMinutes ?? 0 })}>{t('auto_response.save_ban')}</Button
					>
				</div>
			{/if}
		</section>
	{/if}
	<section class="block" aria-labelledby="log-title">
		<h3 id="log-title">{t('auto_response.log_title')}</h3>
		<SegmentedFilter
			label={t('auto_response.col_outcome')}
			options={outcomeOptions}
			value={outcome}
			onchange={(v: string) => (outcome = v)}
		/>
		<Table
			rows={entries}
			{columns}
			key={(e) => e.id}
			label={t('auto_response.log_title')}
			loading={!loaded}
			loadingText={t('auto_response.loading')}
			error={loadError}
			onretry={() => void load()}
			emptyText={t('auto_response.log_empty')}
		/>
	</section>
</div>

<style>
	.block {
		display: grid;
		gap: 12px;
		margin-top: 16px;
	}
	.block h3 {
		margin: 0;
		font-size: 1rem;
	}
	.buttons {
		display: flex;
	}
	.row {
		display: flex;
		flex-wrap: wrap;
		gap: 16px;
	}
	.hint {
		margin: 0;
		color: var(--text-secondary);
	}
	.error {
		margin: 0;
		color: var(--danger);
	}
	.mono {
		font-family: var(--mono);
	}
</style>
