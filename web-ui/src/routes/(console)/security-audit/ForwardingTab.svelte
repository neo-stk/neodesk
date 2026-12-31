<!--
  Forwarding tab (?tab=forwarding): how long the audit log and the server
  events are kept, the check of the audit log's hash chain, when NeoDesk
  tells of something unusual, and the SIEM targets the audit log and
  sign-ins go to over syslog.

  Retention: GET /api/settings/audit/retention (audit.view), saved with
  PUT (server.config; read-only text without it). The check: POST
  /api/settings/audit/verify (audit.verify, the admin roles; the part is
  left out without it); a broken chain names the first
  entry that doesn't fit (the audit log's search can't find an entry by
  its id, so the entry is named, not linked). Unusual activity
  (server.config only): /api/settings/audit/detections. SIEM targets (server.config
  only): /api/integrations/targets?kind=syslog, edited in a side sheet,
  their delivery log in another.

  Element ids audit-retention, audit-chain, detections and siem-targets: the settings
  search (lib/settings/search-index.ts) jumps to them; a #<id> in the
  address scrolls to the part and marks it.
-->
<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { page } from '$app/state';
	import {
		deleteSyslogTarget,
		getDetections,
		getRetention,
		listSyslogTargets,
		setDetections,
		setRetention,
		testSyslogTarget,
		updateSyslogTarget,
		verifyAudit,
		type ChainReport,
		type Detections,
		type Retention,
		type SyslogTarget
	} from '#lib/api/forwarding.ts';
	import { formatDateTime, formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import {
		STATE_TONE,
		parseAddress,
		parseDays,
		problemText,
		stateSince,
		targetState
	} from '#lib/people/forwarding.ts';
	import { highlight, whenPresent, findTarget } from '#lib/settings/reveal.ts';
	import { REVEAL_EVENT } from '#lib/settings/reveal-event.ts';
	import { decodeHash } from '#lib/settings/tabs.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Facts from '#lib/ui/Facts.svelte';
	import Field, { type FieldControl } from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import MenuButton from '#lib/ui/MenuButton.svelte';
	import MenuDivider from '#lib/ui/MenuDivider.svelte';
	import MenuItem from '#lib/ui/MenuItem.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import SaveBar from '#lib/ui/SaveBar.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import Table from '#lib/ui/Table.svelte';
	import ValueCopy from '#lib/ui/ValueCopy.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import { createForm, FormError } from '#lib/ui/form.svelte.ts';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import DeliveriesSheet from './DeliveriesSheet.svelte';
	import SyslogTargetSheet from './SyslogTargetSheet.svelte';
	import { errorText } from '#lib/util/error-text.ts';

	const uid = $props.id();
	const canConfig = can('server.config');
	const canVerify = can('audit.verify');

	const reasonOf = (err: unknown) => errorText(err, t('auditforward.request_failed'));

	/* ── Retention ── */

	let retention = $state.raw<Retention | null>(null);
	let retentionError = $state<string | null>(null);

	const retentionForm = createForm({
		initial: { days: '' },
		validate: (v) => ({
			days:
				parseDays(v.days, retention?.max_days ?? 3650) === null
					? t('auditforward.retention_error', { max: retention?.max_days ?? 3650 })
					: undefined
		}),
		submit: async (v) => {
			const days = parseDays(v.days, retention?.max_days ?? 3650) ?? 0;
			try {
				retention = await setRetention(days);
			} catch (err) {
				throw new FormError(reasonOf(err), 'days');
			}
			return { days: String(retention.days) };
		}
	});

	async function loadRetention() {
		retentionError = null;
		try {
			retention = await getRetention();
			retentionForm.reset({ days: String(retention.days) });
		} catch (err) {
			retentionError = reasonOf(err);
		}
	}

	const retentionText = $derived(
		retention
			? retention.days === 0
				? t('auditforward.retention_read_forever')
				: t('auditforward.retention_read_days', { days: formatNumber(retention.days) })
			: ''
	);

	/* ── Hash chain ── */

	let checking = $state(false);
	let report = $state.raw<ChainReport | null>(null);
	let checkError = $state<string | null>(null);

	async function check() {
		if (checking) return;
		checking = true;
		checkError = null;
		try {
			report = await verifyAudit();
		} catch (err) {
			report = null;
			checkError = reasonOf(err);
		} finally {
			checking = false;
		}
	}

	/* ── Unusual activity ── */

	let detections = $state.raw<Detections | null>(null);
	let detectionsError = $state<string | null>(null);

	const valuesOf = (d: Detections) => ({
		role: String(d.raised_role_minutes),
		sweep: String(d.sweep_device_count),
		within: String(d.sweep_minutes),
		fleet: String(d.first_fleet_task_device_count),
		chain: d.audit_chain
	});
	const whole = (text: string, max: number, min = 0) => {
		const n = parseDays(text, max);
		return n === null || n < min ? t('wazuh_alerts.out_of_range', { min, max }) : undefined;
	};
	const detectionsForm = createForm({
		initial: { role: '', sweep: '', within: '', fleet: '', chain: true },
		validate: (x) => {
			const minutes = detections?.max_minutes ?? 1440;
			const devices = detections?.max_devices ?? 10000;
			return {
				role: whole(x.role, minutes),
				sweep: whole(x.sweep, devices) ?? whole(x.within, minutes, 1),
				fleet: whole(x.fleet, devices)
			};
		},
		submit: async (x) => {
			try {
				detections = await setDetections({
					raised_role_minutes: Number(x.role),
					sweep_device_count: Number(x.sweep),
					sweep_minutes: Number(x.within),
					first_fleet_task_device_count: Number(x.fleet),
					audit_chain: x.chain
				});
			} catch (err) {
				throw new FormError(reasonOf(err));
			}
			return valuesOf(detections);
		}
	});

	async function loadDetections() {
		detectionsError = null;
		try {
			detections = await getDetections();
			detectionsForm.reset(valuesOf(detections));
		} catch (err) {
			detectionsError = reasonOf(err);
		}
	}

	/* ── SIEM targets ── */

	let targets = $state.raw<SyslogTarget[]>([]);
	let targetsLoaded = $state(false);
	let targetsError = $state<string | null>(null);

	async function loadTargets() {
		try {
			targets = await listSyslogTargets();
			targetsError = null;
		} catch (err) {
			targetsError = reasonOf(err);
		} finally {
			targetsLoaded = true;
		}
	}

	let sheet = $state<{ target: SyslogTarget | null } | null>(null);
	let logFor = $state<SyslogTarget | null>(null);
	let menuFor = $state<string | null>(null);
	let testing = $state<string | null>(null);

	async function test(x: SyslogTarget) {
		if (testing) return;
		testing = x.id;
		try {
			const d = await testSyslogTarget(x.id);
			if (d.status === 'succeeded')
				toast.success(
					parseAddress(x.url)?.scheme === 'udp'
						? t('auditforward.test_ok_udp', { name: x.name })
						: t('auditforward.test_ok', { name: x.name })
				);
			else
				toast.error(
					t('auditforward.test_failed', { name: x.name, reason: d.last_error || t('auditforward.no_answer') })
				);
		} catch (err) {
			toast.error(t('auditforward.test_failed', { name: x.name, reason: reasonOf(err) }));
		} finally {
			testing = null;
		}
		await loadTargets();
	}

	async function switchTarget(x: SyslogTarget, on: boolean) {
		try {
			await updateSyslogTarget(x.id, { enabled: on });
			toast.success(t(on ? 'auditforward.switched_on' : 'auditforward.switched_off', { name: x.name }));
		} catch (err) {
			toast.error(t('auditforward.action_failed', { reason: reasonOf(err) }));
		}
		await loadTargets();
	}

	async function remove(x: SyslogTarget) {
		const ok = await confirm({
			title: t('auditforward.delete_title'),
			message: t('auditforward.delete_message', { name: x.name }),
			confirmLabel: t('actions.delete'),
			danger: true
		});
		if (!ok) return;
		try {
			await deleteSyslogTarget(x.id);
			toast.success(t('auditforward.deleted', { name: x.name }));
		} catch (err) {
			toast.error(t('auditforward.action_failed', { reason: reasonOf(err) }));
		}
		await loadTargets();
	}

	const formatName = (x: SyslogTarget) =>
		x.settings.format === 'cef' ? t('auditforward.format_cef') : t('auditforward.format_json');

	function sinceText(x: SyslogTarget): string {
		const at = stateSince(x);
		if (!at) return '';
		const when = formatDateTime(at);
		return targetState(x) === 'failing'
			? t('auditforward.failing_since', { time: when })
			: t('auditforward.last_success', { time: when });
	}

	const columns = $derived<Column<SyslogTarget>[]>([
		{ id: 'name', label: t('auditforward.col_name'), cell: nameCell, primary: true, class: 'col-name' },
		{ id: 'address', label: t('auditforward.col_address'), cell: addressCell, class: 'col-address' },
		{ id: 'format', label: t('auditforward.col_format'), cell: formatCell },
		{ id: 'state', label: t('auditforward.col_state'), cell: stateCell, class: 'col-state' },
		{
			id: 'actions',
			label: t('common.actions'),
			labelHidden: true,
			cell: actionsCell,
			align: 'actions',
			class: 'col-actions'
		}
	]);

	/* ── Load, and follow #<id> ── */

	$effect(() => {
		untrack(() => {
			void loadRetention();
			if (canConfig) {
				void loadDetections();
				void loadTargets();
			}
		});
	});

	let following: AbortController | null = null;
	async function follow(hash: string) {
		following?.abort();
		following = null;
		if (!hash || hash === '#') return;
		const ctrl = new AbortController();
		following = ctrl;
		const el = await whenPresent(decodeHash(hash), ctrl.signal);
		if (!el || ctrl.signal.aborted) return;
		await tick();
		highlight(el);
	}
	$effect(() => {
		const hash = page.url.hash;
		untrack(() => void follow(hash));
	});
	$effect(() => {
		const again = (e: Event) => {
			const id = (e as CustomEvent<unknown>).detail;
			const el = typeof id === 'string' ? findTarget(id) : null;
			if (el) highlight(el);
		};
		window.addEventListener(REVEAL_EVENT, again);
		return () => {
			window.removeEventListener(REVEAL_EVENT, again);
			following?.abort();
		};
	});
</script>

{#snippet nameCell(x: SyslogTarget)}<span class="target-name">{x.name}</span><span
		class="cell-sub addr-sub mono">{x.url}</span
	>{/snippet}
{#snippet addressCell(x: SyslogTarget)}<ValueCopy value={x.url} label={x.name} />{/snippet}
{#snippet formatCell(x: SyslogTarget)}{formatName(x)}{/snippet}
{#snippet stateCell(x: SyslogTarget)}<Status
		tone={STATE_TONE[targetState(x)]}
		label={t(`auditforward.state_${targetState(x)}`)}
	/>{#if sinceText(x)}<span class="cell-sub">{sinceText(x)}</span>{/if}{/snippet}
{#snippet actionsCell(x: SyslogTarget)}<Button
		size="sm"
		icon={ICONS.send}
		busy={testing === x.id}
		aria-label="{t('auditforward.test')}: {x.name}"
		onclick={() => void test(x)}
		>{testing === x.id ? t('auditforward.testing') : t('auditforward.test')}</Button
	><MenuButton
		kebab
		label={t('auditforward.actions_for', { name: x.name })}
		bind:open={() => menuFor === x.id, (v) => (menuFor = v ? x.id : menuFor === x.id ? null : menuFor)}
	>
		<MenuItem icon={ICONS.history} onselect={() => (logFor = x)}>{t('auditforward.deliveries')}</MenuItem>
		<MenuItem icon={ICONS.edit} onselect={() => (sheet = { target: x })}>{t('actions.edit')}</MenuItem>
		{#if x.enabled}
			<MenuItem icon={ICONS.disable} onselect={() => void switchTarget(x, false)}
				>{t('auditforward.switch_off')}</MenuItem
			>
		{:else}
			<MenuItem icon={ICONS.enable} onselect={() => void switchTarget(x, true)}
				>{t('auditforward.switch_on')}</MenuItem
			>
		{/if}
		<MenuDivider />
		<MenuItem icon={ICONS.delete} danger onselect={() => void remove(x)}>{t('actions.delete')}</MenuItem>
	</MenuButton>{/snippet}

<div class="settings-page forwarding">
	<section class="section" id="audit-retention" aria-labelledby="{uid}-retention">
		<h2 id="{uid}-retention">{t('auditforward.retention_title')}</h2>
		<p class="section-note">{t('auditforward.retention_note')}</p>
		{#if retentionError !== null}
			<States
				kind="error"
				message={`${t('auditforward.retention_load_failed')} ${retentionError}`}
				onretry={() => void loadRetention()}
			/>
		{:else if !retention}
			<States kind="loading" />
		{:else if canConfig}
			<form id={retentionForm.id} onsubmit={retentionForm.onsubmit} novalidate>
				<Field
					id="audit-retention-days"
					label={t('auditforward.retention_label')}
					hint={t('auditforward.retention_hint', {
						max: retention.max_days,
						default: retention.default_days
					})}
					error={retentionForm.errors.days}
				>
					{#snippet children(f)}
						<span class="days">
							<Input
								{...f}
								width="short"
								type="number"
								inputmode="numeric"
								min={0}
								max={retention?.max_days ?? 3650}
								step={1}
								bind:value={retentionForm.values.days}
							/>
							<span class="unit">{t('auditforward.retention_unit')}</span>
						</span>
					{/snippet}
				</Field>
				<SaveBar form={retentionForm} label={t('auditforward.retention_save')} />
			</form>
		{:else}
			<p class="read">{retentionText}</p>
		{/if}
	</section>

	{#if canVerify}
		<section class="section" id="audit-chain" aria-labelledby="{uid}-chain">
			<h2 id="{uid}-chain">{t('auditforward.chain_title')}</h2>
			<p class="section-note">{t('auditforward.chain_note')}</p>
			<div class="chain-actions">
				<Button flush icon={ICONS.compliance_scan} busy={checking} onclick={() => void check()}
					>{checking ? t('auditforward.chain_checking') : t('auditforward.chain_check')}</Button
				>
			</div>
			<div class="chain-result" aria-live="polite">
				{#if checkError !== null}
					<Notice tone="danger" message={t('auditforward.chain_failed', { reason: checkError })} />
				{:else if report && report.ok}
					<Notice
						tone="ok"
						message={report.checked
							? t('auditforward.chain_whole', { count: formatNumber(report.checked) })
							: t('auditforward.chain_empty')}
					/>
					{#each report.gaps as gap (gap.seq)}
						<Notice
							tone="warning"
							message={t('auditforward.chain_gap', {
								when: formatDateTime(gap.repaired_ms),
								seq: formatNumber(gap.seq)
							})}
						/>
					{/each}
					{#if report.head.hash}
						<Facts
							label={t('auditforward.chain_title')}
							items={[
								{ label: t('auditforward.chain_head_seq'), value: report.head.seq },
								{ label: t('auditforward.chain_head_hash'), value: headHash }
							]}
						/>
						<p class="section-note">{t('auditforward.chain_head_note')}</p>
					{/if}
				{:else if report && report.problem}
					<Notice
						tone="danger"
						title={t('auditforward.chain_broken_title')}
						message={problemText(report.problem, t)}
					/>
				{/if}
			</div>
		</section>
	{/if}

	{#if canConfig}
		<section class="section" id="detections" aria-labelledby="{uid}-detections">
			<h2 id="{uid}-detections">{t('auditforward.detections_title')}</h2>
			<p class="section-note">{t('auditforward.detections_note')}</p>
			{#if detectionsError !== null}
				<States kind="error" message={detectionsError} onretry={() => void loadDetections()} />
			{:else if !detections}
				<States kind="loading" />
			{:else}
				<form id={detectionsForm.id} onsubmit={detectionsForm.onsubmit} novalidate>
					<Field
						id="detections-role"
						label={t('auditforward.detections_role')}
						error={detectionsForm.errors.role}
					>
						{#snippet children(f)}
							<span class="days">
								{@render number(f, 'role', detections?.max_minutes)}
								<span class="unit">{t('auditforward.unit_minutes')}</span>
							</span>
						{/snippet}
					</Field>
					<Field
						id="detections-sweep"
						label={t('auditforward.detections_sweep')}
						error={detectionsForm.errors.sweep}
					>
						{#snippet children(f)}
							<span class="days">
								{@render number(f, 'sweep', detections?.max_devices)}
								<span class="unit">{t('auditforward.unit_devices_within')}</span>
								{@render number(
									{ 'aria-label': t('auditforward.detections_sweep_minutes') },
									'within',
									detections?.max_minutes,
									1
								)}
								<span class="unit">{t('auditforward.unit_minutes')}</span>
							</span>
						{/snippet}
					</Field>
					<Field
						id="detections-fleet"
						label={t('auditforward.detections_fleet')}
						error={detectionsForm.errors.fleet}
					>
						{#snippet children(f)}
							<span class="days">
								{@render number(f, 'fleet', detections?.max_devices)}
								<span class="unit">{t('auditforward.unit_devices')}</span>
							</span>
						{/snippet}
					</Field>
					<Switch
						class="last-field"
						id="detections-chain"
						label={t('auditforward.detections_chain')}
						bind:checked={detectionsForm.values.chain}
					/>
					<SaveBar form={detectionsForm} label={t('actions.save')} />
				</form>
			{/if}
		</section>

		<section class="section" id="siem-targets" aria-labelledby="{uid}-siem" data-search-skip>
			<div class="section-head">
				<h2 id="{uid}-siem">{t('auditforward.targets_title')}</h2>
				<Button icon={ICONS.add} onclick={() => (sheet = { target: null })}
					>{t('auditforward.add_target')}</Button
				>
			</div>
			<p class="section-note">{t('auditforward.targets_note')}</p>
			<div class="siem-table">
				<Table
					rows={targets}
					{columns}
					key={(x) => x.id}
					label={t('auditforward.targets_title')}
					loading={!targetsLoaded}
					error={targetsError !== null ? `${t('auditforward.targets_load_failed')} ${targetsError}` : null}
					onretry={() => void loadTargets()}
					emptyText={t('auditforward.targets_empty')}
				/>
			</div>
		</section>
	{/if}
</div>

{#snippet number(
	control: Partial<FieldControl> & { 'aria-label'?: string },
	field: 'role' | 'sweep' | 'within' | 'fleet',
	max: number | undefined,
	min = 0
)}<Input
		{...control}
		width="short"
		type="number"
		inputmode="numeric"
		{min}
		{max}
		step={1}
		bind:value={detectionsForm.values[field]}
	/>{/snippet}

{#snippet headHash()}<ValueCopy
		value={report?.head.hash}
		label={t('auditforward.chain_head_hash')}
	/>{/snippet}

{#if sheet}
	<SyslogTargetSheet
		target={sheet.target}
		onclose={() => (sheet = null)}
		onsaved={() => {
			sheet = null;
			void loadTargets();
		}}
	/>
{/if}

{#if logFor}
	<DeliveriesSheet target={logFor} onclose={() => (logFor = null)} />
{/if}

<style>
	.forwarding {
		display: flex;
		flex-direction: column;
		gap: var(--space-6);
	}
	.days {
		display: inline-flex;
		align-items: center;
		gap: var(--space-2);
	}
	.unit {
		color: var(--text-muted);
	}
	.forwarding :global(.last-field) {
		margin-bottom: var(--space-4);
	}
	.read {
		margin: 0;
	}
	.chain-result {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
	.chain-result:empty {
		display: none;
	}
	.chain-actions {
		display: flex;
		gap: var(--space-2);
	}
	.section-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2) var(--space-4);
	}
	.section-head h2 {
		margin: 0;
	}
	.target-name {
		font-weight: var(--strong);
		overflow-wrap: anywhere;
	}
	.cell-sub {
		display: block;
		color: var(--text-muted);
		font-size: var(--text-sm);
		font-weight: 400;
	}
	.cell-sub.addr-sub {
		display: none;
	}
	.siem-table {
		container: siemtable / inline-size;
	}
	.siem-table :global(td.col-actions) {
		white-space: nowrap;
	}
	@container siemtable (max-width: 760px) {
		.siem-table :global(.col-address) {
			display: none;
		}
		.cell-sub.addr-sub {
			display: block;
		}
	}
	/* A part reached from the search or a link: outlined for a moment (reveal.ts) */
	.forwarding :global(:is(.section, .form-group)) {
		outline: 2px solid transparent;
		outline-offset: 4px;
		transition: outline-color var(--motion);
	}
	.forwarding :global(.is-found) {
		outline-color: var(--accent);
		border-radius: var(--radius);
	}
</style>
