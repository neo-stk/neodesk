<!--
  Device identity (/attestation): the security chip each device proves, its
  status and last check, with a count line and the share of verified,
  waiting and problem devices. A device two computers answer as stands above
  the list with both chips, and the administrator chooses the real one
  (TwoComputers.svelte). Each row: accept a changed chip, and a menu with
  Check now, Copy fingerprint and Revoke.

  While the list is empty, a notice says so and what the page will show.

  Who: the four admin roles (requireAdmin).
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import {
		listAttestation,
		recheckAttestation,
		setAttestationAction,
		type AttestationRecord
	} from '#lib/api/attestation.ts';
	import { docsHref } from '#lib/docs.ts';
	import { i18n, t, pluralKey } from '#lib/i18n/i18n.svelte.ts';
	import { isAdminRole } from '#lib/rules/access.ts';
	import {
		acceptChipHash,
		attStatus,
		canAccept,
		canClear,
		canLift,
		canRecheck,
		canRevoke,
		countParts,
		fingerprintOf,
		sortRecords,
		twoChips,
		type ReportedChip
	} from '#lib/rules/attestation.ts';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import { onRefresh, setPageTitle } from '#lib/shell/page.svelte.ts';
	import { session } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import CountLine from '#lib/ui/CountLine.svelte';
	import Empty from '#lib/ui/Empty.svelte';
	import MenuButton from '#lib/ui/MenuButton.svelte';
	import MenuDivider from '#lib/ui/MenuDivider.svelte';
	import MenuItem from '#lib/ui/MenuItem.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import ShareBar from '#lib/ui/ShareBar.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Time from '#lib/ui/Time.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';
	import { copyText } from '#lib/ui/clipboard.svelte.ts';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import TwoComputers from './TwoComputers.svelte';

	$effect(() => setPageTitle(t('nav.attestation')));
	const allowed = $derived(isAdminRole(session.user?.role));

	let records = $state.raw<AttestationRecord[]>([]);
	let loaded = $state(false);
	let failed = $state(false);

	async function load() {
		try {
			records = sortRecords(await listAttestation());
			failed = false;
		} catch {
			failed = true;
		} finally {
			loaded = true;
		}
	}

	$effect(() => {
		if (allowed) untrack(() => void load());
	});
	$effect(() => onRefresh(() => void load()));

	const counts = $derived(countParts(records));
	/* Red and amber need somebody to act, grey doesn't. A part with 0 is left out */
	const share = $derived(
		[
			{ value: counts.danger, label: t('attestation.legend_failed'), tone: 'danger' as const },
			{ value: counts.warning, label: t('attestation.legend_attention'), tone: 'warning' as const },
			{ value: counts.pending, label: t('attestation.legend_pending'), tone: 'muted' as const },
			{ value: counts.none, label: t('attestation.legend_no_chip'), tone: 'muted' as const },
			{ value: counts.verified, label: t('attestation.legend_verified'), tone: 'ok' as const }
		].filter((part) => part.value > 0)
	);

	const doubles = $derived(
		records.flatMap((record) => {
			const chips = twoChips(record);
			return chips ? [{ record, chips }] : [];
		})
	);

	let menuFor = $state<string | null>(null);
	const keyOf = (r: AttestationRecord) => r.device_id || r.hostname || fingerprintOf(r);

	async function accept(r: AttestationRecord) {
		const ok = await confirm({
			title: t('attestation.confirm_accept_title', { device: r.device_id }),
			message: `${t('attestation.chip_changed_causes')} ${t('attestation.confirm_accept_message')}`,
			items: [t('attestation.new_chip', { chip: acceptChipHash(r) })],
			confirmLabel: t('attestation.accept_chip'),
			confirmIcon: ICONS.approve
		});
		if (!ok) return;
		try {
			await setAttestationAction(r.device_id, 'accept', acceptChipHash(r));
			toast.success(t('attestation.accept_success'));
			void load();
		} catch (err) {
			toast.error(`${t('attestation.accept_failed')} ${err instanceof Error ? err.message : ''}`.trim());
		}
	}

	async function choose(r: AttestationRecord, real: ReportedChip, other: ReportedChip) {
		const ok = await confirm({
			title: t('attestation.confirm_choose_title', { chip: real.hash, device: r.device_id }),
			message: t('attestation.confirm_choose_message', { device: r.device_id, other: other.hash }),
			confirmLabel: t('attestation.choose_real'),
			confirmIcon: ICONS.approve
		});
		if (!ok) return;
		try {
			await setAttestationAction(r.device_id, 'accept', real.hash);
			toast.success(t('attestation.choose_success'));
		} catch (err) {
			toast.error(`${t('attestation.choose_failed')} ${err instanceof Error ? err.message : ''}`.trim());
		}
		// Also after a refusal: another chip may have reported meanwhile
		void load();
	}

	async function lift(r: AttestationRecord) {
		try {
			await setAttestationAction(r.device_id, 'lift');
			toast.success(t('attestation.lift_success'));
			void load();
		} catch (err) {
			toast.error(`${t('attestation.lift_failed')} ${err instanceof Error ? err.message : ''}`.trim());
		}
	}

	async function clear(r: AttestationRecord) {
		try {
			await setAttestationAction(r.device_id, 'clear');
			toast.success(t('attestation.clear_success'));
			void load();
		} catch (err) {
			toast.error(`${t('attestation.clear_failed')} ${err instanceof Error ? err.message : ''}`.trim());
		}
	}

	async function recheck(r: AttestationRecord) {
		try {
			await recheckAttestation(r.device_id);
			toast.success(t('attestation.recheck_success'));
			void load();
		} catch (err) {
			toast.error(`${t('attestation.recheck_failed')} ${err instanceof Error ? err.message : ''}`.trim());
		}
	}

	async function revoke(r: AttestationRecord) {
		const ok = await confirm({
			title: t('attestation.confirm_revoke_title', { device: r.device_id }),
			message: t('attestation.confirm_revoke_message'),
			confirmLabel: t('attestation.revoke_confirm'),
			confirmIcon: ICONS.revoke,
			danger: true
		});
		if (!ok) return;
		try {
			await setAttestationAction(r.device_id, 'revoke');
			toast.success(t('attestation.revoke_success'));
			void load();
		} catch (err) {
			toast.error(`${t('attestation.revoke_failed')} ${err instanceof Error ? err.message : ''}`.trim());
		}
	}

	async function copyFingerprint(r: AttestationRecord) {
		if (await copyText(fingerprintOf(r))) toast.success(t('common.copied'));
		else toast.error(t('attestation.copy_failed'));
	}

	const columns = $derived<Column<AttestationRecord>[]>([
		{
			id: 'device',
			label: t('attestation.col_device_short'),
			cell: deviceCell,
			sortValue: (r) => r.device_id
		},
		{ id: 'fingerprint', label: t('attestation.col_fingerprint'), cell: fingerprintCell, class: 'col-fp' },
		{ id: 'status', label: t('attestation.col_status'), cell: statusCell, class: 'col-status' },
		{ id: 'last', label: t('attestation.col_last_check'), cell: lastCell, sortValue: (r) => r.last_check },
		{ id: 'actions', label: t('common.actions'), labelHidden: true, cell: actionsCell, align: 'actions' }
	]);
</script>

{#snippet deviceCell(r: AttestationRecord)}{#if r.device_id}<ValueCopy value={r.device_id} />{:else}<Empty
		/>{/if}{#if r.hostname}<span class="cell-sub">{r.hostname}</span>{/if}{/snippet}
{#snippet fingerprintCell(r: AttestationRecord)}{#if fingerprintOf(r)}<ValueCopy
			value={fingerprintOf(r)}
			label={t('attestation.col_fingerprint')}
		/>{:else}<Empty />{/if}{#if canAccept(r) && acceptChipHash(r)}<span class="cell-sub"
			>{t('attestation.new_chip', { chip: acceptChipHash(r) })}</span
		>{/if}{/snippet}
{#snippet statusCell(r: AttestationRecord)}{@const s = attStatus(
		r.status,
		r.chip_required,
		r.needs_https
	)}<Status tone={s.tone} label={t(s.labelKey)} />{#if r.checking}<span class="checking"
			><Status tone="waiting" label={t('attestation.checking')} /></span
		>{/if}{#if canAccept(r)}<span class="cell-sub">{t('attestation.chip_changed_causes')}</span
		>{/if}{/snippet}
{#snippet lastCell(r: AttestationRecord)}{#if r.no_chip_since}<span class="cell-sub"
			><Time value={r.no_chip_since} /></span
		>{/if}{#if r.last_verified}<span title={t('attestation.last_verified_on')}
			><Time value={r.last_verified} /></span
		>{:else}<Time value={r.last_check} />{/if}{#if r.known_since}<span class="cell-sub"
			>{t('attestation.known_since')} <Time value={r.known_since} /></span
		>{/if}{/snippet}
{#snippet actionsCell(r: AttestationRecord)}{#if canAccept(r)}<Button
			size="sm"
			icon={ICONS.approve}
			onclick={() => void accept(r)}>{t('attestation.accept_chip')}</Button
		>{/if}{#if !r.needs_https}<MenuButton
			kebab
			label={t('attestation.actions_for', { device: r.device_id || r.hostname })}
			bind:open={
				() => menuFor === keyOf(r), (v) => (menuFor = v ? keyOf(r) : menuFor === keyOf(r) ? null : menuFor)
			}
		>
			{#if canRecheck(r)}
				<MenuItem icon={ICONS.check_now} onselect={() => void recheck(r)}
					>{t('attestation.check_now')}</MenuItem
				>
			{/if}
			{#if canLift(r)}
				<MenuItem icon={ICONS.unban} onselect={() => void lift(r)}>{t('attestation.lift')}</MenuItem>
			{/if}
			{#if canClear(r)}
				<MenuItem icon={ICONS.approve} onselect={() => void clear(r)}>{t('attestation.clear')}</MenuItem>
			{/if}
			<MenuItem icon={ICONS.copy} disabled={!fingerprintOf(r)} onselect={() => void copyFingerprint(r)}
				>{t('attestation.copy_fingerprint')}</MenuItem
			>
			{#if canRevoke(r)}
				<MenuDivider />
				<MenuItem icon={ICONS.revoke} danger onselect={() => void revoke(r)}
					>{t('attestation.revoke')}</MenuItem
				>
			{/if}
		</MenuButton>{/if}{/snippet}

{#if !allowed}
	<NoAccess />
{:else}
	<div class="page page-wide att-page">
		<div class="page-head">
			<h1>{t('nav.attestation')}</h1>
			<p class="page-description">
				{t('attestation.page_description')}
				<a href={docsHref('console/device-verification', i18n.lang)} target="_blank" rel="noopener noreferrer"
					>{t('attestation.docs_link')}</a
				>
			</p>
		</div>

		<section class="section" aria-labelledby="att-list-title">
			<h2 id="att-list-title" class="sr-only">{t('nav.attestation')}</h2>
			{#if !loaded}
				<States kind="loading" message={t('attestation.loading')} />
			{:else if failed}
				<States kind="error" message={t('attestation.load_error')} onretry={() => void load()} />
			{:else if !records.length}
				<!-- No records: why the list is empty and what will show here -->
				<div class="att-empty">
					<Notice message={t('attestation.unavailable_note')} />
					<p class="muted">{t('attestation.empty_how')}</p>
				</div>
			{:else}
				<CountLine
					text={t(pluralKey('attestation.count_one', 'attestation.count_many', records.length))}
					values={{ count: records.length }}
				/>
				<ShareBar parts={share} label={t('nav.attestation')} />
				{#each doubles as { record, chips } (record.device_id)}
					<TwoComputers {record} {chips} onchoose={(real, other) => void choose(record, real, other)} />
				{/each}
				<Table rows={records} {columns} key={keyOf} label={t('nav.attestation')} />
			{/if}
		</section>
	</div>
{/if}

<style>
	.att-empty {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		max-width: var(--measure);
	}
	.muted {
		margin: 0;
		color: var(--text-muted);
	}
	.att-page :global(.cell-sub) {
		display: block;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	/* What a status needs explained wraps instead of stretching the table */
	.att-page :global(td.col-status) {
		min-width: 24ch;
		max-width: 40ch;
		white-space: normal;
	}
	.att-page :global(td.col-status .status) {
		white-space: normal;
	}
	.checking {
		margin-inline-start: var(--space-4);
	}
	/* A fingerprint stays on one line, cut off with an ellipsis; Copy takes the whole value */
	.att-page :global(td.col-fp) {
		max-width: 28ch;
	}
</style>
