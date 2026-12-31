<!--
  Device field values as a CSV file: the device ID, then one column per
  field key. Export downloads the values of every device the account sees
  (GET /api/device-fields/export), with a comma or a semicolon between
  cells. Import (device.fields_edit) sends a chosen file as a dry run
  first, which changes nothing: the preview lists per line what changes,
  what is wrong (the line can't be imported) and required fields that
  stay empty, and columns that are no field the account sees (those keep
  the file from being imported). Import then sends the file again with
  the dry run's plan id, so it sets exactly what the preview showed or
  refuses when values changed in between; lines with problems are left out
  only when the box says so.
-->
<script lang="ts">
	import { formatBytes } from '#lib/i18n/format.ts';
	import { LIMITS } from '#lib/limits.ts';
	import { untrack } from 'svelte';
	import {
		exportValues,
		importValues,
		type ImportPlan,
		type ImportRow,
		type Separator
	} from '#lib/api/deviceFieldTransfer.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t, tn } from '#lib/i18n/i18n.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FilePicker from '#lib/ui/FilePicker.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Table from '#lib/ui/Table.svelte';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import { errorText } from '#lib/util/error-text.ts';

	interface Props {
		onclose: () => void;
	}

	let { onclose }: Props = $props();

	/** The server's limit, checked here first so a large file isn't sent */
	const MAX_BYTES = LIMITS.deviceFieldsImportBytes;

	const canImport = $derived(can('device.fields_edit'));

	let sep = $state<Separator>('comma');
	let exporting = $state(false);
	let files = $state<FileList | null>(null);
	let file = $state.raw<File | null>(null);
	let phase = $state<'choose' | 'checking' | 'preview' | 'running' | 'done'>('choose');
	let plan = $state.raw<ImportPlan | null>(null);
	let skipBad = $state(false);
	let result = $state.raw<ImportPlan | null>(null);
	let error = $state('');

	const message = (err: unknown) => errorText(err, t('errors.server_error'));

	const separators = $derived([
		{ value: 'comma' as const, label: t('customfields.export_comma') },
		{ value: 'semicolon' as const, label: t('customfields.export_semicolon') }
	]);

	async function runExport() {
		exporting = true;
		try {
			const { blob, filename } = await exportValues(sep);
			const url = URL.createObjectURL(blob);
			const a = document.createElement('a');
			a.href = url;
			a.download = filename;
			a.click();
			setTimeout(() => URL.revokeObjectURL(url), 1000);
		} catch (err) {
			toast.error(`${t('customfields.export_failed')} ${message(err)}`);
		} finally {
			exporting = false;
		}
	}

	// A chosen file is checked at once
	$effect(() => {
		const chosen = files?.[0];
		if (!chosen) return;
		untrack(() => void check(chosen));
	});

	async function check(chosen: File) {
		error = '';
		plan = null;
		if (chosen.size > MAX_BYTES) {
			error = t('customfields.err_import_too_large', { size: formatBytes(MAX_BYTES) });
			return;
		}
		file = chosen;
		phase = 'checking';
		try {
			plan = await importValues(chosen, { dryRun: true });
			skipBad = false;
			phase = 'preview';
		} catch (err) {
			error = message(err);
			phase = 'choose';
		}
	}

	/** What the import sets: the changes of the lines without problems */
	const ready = $derived(
		(plan?.rows ?? []).filter((r) => !r.problems.length).reduce((n, r) => n + r.changes.length, 0)
	);
	const blocked = $derived(
		!plan || plan.unknown_columns.length > 0 || (plan.bad_rows > 0 && !skipBad) || ready === 0
	);

	async function run() {
		if (!file || !plan) return;
		phase = 'running';
		error = '';
		try {
			result = await importValues(file, { skipBadRows: skipBad, planId: plan.plan_id });
			phase = 'done';
		} catch (err) {
			error = message(err);
			phase = 'preview';
		}
	}

	const columns = $derived<Column<ImportRow>[]>([
		{
			id: 'line',
			label: t('customfields.import_line'),
			cell: lineCell,
			align: 'num',
			sortValue: (r) => r.line
		},
		{
			id: 'device',
			label: t('customfields.import_device'),
			cell: deviceCell,
			primary: true,
			sortValue: (r) => r.device_id
		},
		{
			id: 'check',
			label: t('customfields.import_check'),
			cell: checkCell,
			sortValue: (r) => r.problems.length * 2 + (r.warnings.length ? 1 : 0),
			class: 'col-check',
			minWidth: '10rem'
		},
		{ id: 'changes', label: t('customfields.import_changes'), cell: changesCell, class: 'col-changes' }
	]);
</script>

{#snippet lineCell(r: ImportRow)}{r.line}{/snippet}
{#snippet deviceCell(r: ImportRow)}<span class="mono">{r.device_id || '–'}</span>{/snippet}
{#snippet changesCell(r: ImportRow)}
	{#if r.changes.length}
		<ul class="changes">
			{#each r.changes as c (c.key)}
				<li>
					<span class="mono">{c.key}</span>:
					{#if c.old}<del>{c.old}</del> →{/if}
					{#if c.new}<ins>{c.new}</ins>{:else}<em>{t('customfields.import_cleared')}</em>{/if}
				</li>
			{/each}
		</ul>
	{:else}<span class="text-muted">{t('customfields.import_nothing')}</span>{/if}
{/snippet}
{#snippet checkCell(r: ImportRow)}
	{#if r.problems.length || r.warnings.length}
		<ul class="problems">
			{#each r.problems as p, i (i)}<li><Status tone="danger" label={p.error} /></li>{/each}
			{#each r.warnings as p, i (i)}<li><Status tone="warning" label={p.error} /></li>{/each}
		</ul>
	{:else}<Status tone="good" label={t('customfields.import_ok')} />{/if}
{/snippet}

<Sheet
	title={t('customfields.transfer_title')}
	subtitle={t('customfields.transfer_intro')}
	wide
	blocking={phase === 'running'}
	{onclose}
>
	{#if phase === 'done' && result}
		<div class="transfer-done" role="status">
			<p class="lead">
				{tn('customfields.import_done_one', 'customfields.import_done_many', result.changed)}
			</p>
			{#if result.skipped}<p>
					{tn('customfields.import_skipped_one', 'customfields.import_skipped_many', result.skipped)}
				</p>{/if}
		</div>
	{:else}
		<section class="transfer-step" aria-labelledby="field-export-title">
			<h3 id="field-export-title">{t('customfields.export_title')}</h3>
			<p>{t('customfields.export_hint')}</p>
			<div class="export-row">
				<Field label={t('customfields.export_separator')}>
					{#snippet children(f)}<Select {...f} small options={separators} bind:value={sep} />{/snippet}
				</Field>
				<Button class="field-export" icon={ICONS.download} busy={exporting} onclick={() => void runExport()}
					>{t('customfields.export_button')}</Button
				>
			</div>
		</section>

		{#if canImport}
			<section class="transfer-step" aria-labelledby="field-import-title">
				<h3 id="field-import-title">{t('customfields.import_title')}</h3>
				<p>{t('customfields.import_hint', { size: formatBytes(MAX_BYTES) })}</p>
				<Field label={t('customfields.import_file')} error={error || undefined}>
					{#snippet children(f)}<FilePicker
							{...f}
							class="field-import-file"
							accept=".csv,text/csv,text/plain"
							bind:files
						/>{/snippet}
				</Field>
			</section>

			{#if phase === 'checking'}
				<p class="text-muted" aria-live="polite">{t('customfields.import_checking')}</p>
			{:else if plan}
				<div class="transfer-preview" aria-live="polite">
					<p>
						{t('customfields.import_summary', {
							lines: formatNumber(plan.lines),
							changes: formatNumber(plan.changes),
							bad: formatNumber(plan.bad_rows),
							unchanged: formatNumber(plan.unchanged)
						})}
					</p>
					{#if plan.unknown_columns.length}
						<Notice
							tone="danger"
							message={t('customfields.import_unknown_columns', { columns: plan.unknown_columns.join(', ') })}
						/>
					{/if}
					{#if plan.bad_rows > 0}
						<Checkbox
							class="field-import-skip"
							label={t('customfields.import_skip_bad')}
							bind:checked={skipBad}
						/>
					{/if}
					<Table
						rows={plan.rows}
						{columns}
						key={(r) => String(r.line)}
						label={t('customfields.import_title')}
						emptyText={t('customfields.import_empty_preview')}
					/>
				</div>
			{/if}
		{/if}
	{/if}

	{#snippet footer()}
		{#if phase === 'done'}
			<Button variant="primary" onclick={onclose}>{t('actions.close')}</Button>
		{:else}
			<Button class="sheet-footer-start" onclick={onclose} disabled={phase === 'running'}
				>{t('actions.cancel')}</Button
			>
			{#if canImport}
				<Button
					class="field-import-run"
					variant="primary"
					icon={ICONS.upload}
					busy={phase === 'running'}
					disabled={phase !== 'preview' || blocked}
					onclick={() => void run()}
					>{tn('customfields.import_run_one', 'customfields.import_run_many', ready)}</Button
				>
			{/if}
		{/if}
	{/snippet}
</Sheet>

<style>
	.transfer-step,
	.transfer-preview,
	.transfer-done {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		margin-bottom: var(--space-4);
	}
	.transfer-step h3 {
		margin: 0;
		font-size: var(--text-base);
	}
	.transfer-step p,
	.transfer-preview p,
	.transfer-done p {
		margin: 0;
	}
	.transfer-done .lead {
		font-weight: 600;
	}
	.export-row {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: var(--space-3);
	}
	.export-row :global(.field) {
		margin: 0;
	}
	.problems,
	.changes {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.changes li {
		overflow-wrap: anywhere;
	}
	.changes del {
		color: var(--text-muted);
	}
	.changes ins {
		text-decoration: none;
		font-weight: 600;
	}
	/* A problem is a sentence: it wraps instead of being cut off */
	.transfer-preview :global(td.col-check .status) {
		white-space: normal;
	}
</style>
