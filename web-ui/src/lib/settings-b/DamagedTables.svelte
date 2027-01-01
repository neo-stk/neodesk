<!--
  Server › Backups: the damaged tables of the database and their repair. It
  shows only while there are some, or while something is left of a repair:
  the tables it emptied, the damaged file it kept, or why it failed.
-->
<script lang="ts">
	import {
		deleteDamagedFile,
		getDatabaseRepair,
		repairDatabase,
		type DatabaseRepair
	} from '#lib/api/settings-system.ts';
	import { formatBytes } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Field from '#lib/ui/Field.svelte';
	import Input from '#lib/ui/Input.svelte';
	import LinkButton from '#lib/remote/LinkButton.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { errorText } from '#lib/util/error-text.ts';
	import { tableNames } from './backup.ts';

	interface Props {
		repair: DatabaseRepair;
		onchange: (next: DatabaseRepair) => void;
	}
	let { repair, onchange }: Props = $props();

	const needsPassword = $derived(repair.step_up?.password !== false);
	const needsCode = $derived(!!repair.step_up?.code);
	const names = $derived(tableNames(repair.damaged));

	let asking = $state(false);
	let password = $state('');
	let code = $state('');
	let busy = $state(false);
	let error = $state('');
	/** The server was asked: the time of the repair before, until a new one shows */
	let waiting = $state.raw<{ before: string | null } | null>(null);

	// The server is away for a moment: ask until it has repaired the database
	$effect(() => {
		const since = waiting;
		if (!since) return;
		const timer = setInterval(() => {
			getDatabaseRepair()
				.then((next) => {
					if (next.at === since.before) return;
					waiting = null;
					onchange(next);
				})
				.catch(() => {});
		}, 3000);
		return () => clearInterval(timer);
	});

	function ask() {
		password = '';
		code = '';
		error = '';
		asking = true;
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		busy = true;
		error = '';
		try {
			await repairDatabase(
				repair.damaged.map((x) => x.name),
				{ ...(needsPassword && { password }), ...(needsCode && { code: code.trim() }) }
			);
			waiting = { before: repair.at };
			asking = false;
		} catch (err) {
			error = errorText(err, t('errors.server_error'));
		} finally {
			busy = false;
		}
	}

	async function deleteKept(path: string) {
		const yes = await confirm({
			title: t('backups_page.kept_question'),
			message: t('backups_page.kept_message', { file: path }),
			confirmLabel: t('actions.delete'),
			danger: true
		});
		if (!yes) return;
		try {
			onchange(await deleteDamagedFile());
		} catch (err) {
			toast.error(errorText(err, t('errors.server_error')));
		}
	}
</script>

{#snippet holding()}
	{#each repair.holding_backups as backup (backup.file)}
		<p class="holding">
			{t('backups_page.holding_backup', { tables: tableNames(backup.tables), file: backup.file })}
		</p>
	{/each}
{/snippet}

{#if repair.damaged.length || repair.index.length}
	<SettingsGroup id="database-damaged" title={t('backups_page.damaged_title')}>
		{#snippet note()}
			{#if repair.damaged.length}
				<Notice tone="danger">
					<p>{t('backups_page.damaged_note')}</p>
					<ul class="tables">
						{#each repair.damaged as table (table.name)}
							<li>
								<strong>{table.label || table.name}</strong>{#if table.loss}: {table.loss}{/if}
							</li>
						{/each}
					</ul>
				</Notice>
			{/if}
			{#if repair.index.length}
				<Notice
					tone="warning"
					message={t('backups_page.damaged_index', { tables: tableNames(repair.index) })}
				/>
			{/if}
			{#if repair.error}
				<Notice tone="danger" message={t('backups_page.repair_failed', { error: repair.error })} />
			{/if}
			{@render holding()}
		{/snippet}
		<div class="action-row">
			<div class="action-text">
				<p class="action-name">{t('backups_page.repair_title')}</p>
				<p class="action-help" id="database-repair-help" role="status">
					{#if waiting}
						{repair.restarts ? t('backups_page.repair_running') : t('backups_page.repair_by_hand')}
					{:else}
						{repair.refused ||
							t(repair.damaged.length ? 'backups_page.repair_help' : 'backups_page.repair_message_index')}
					{/if}
				</p>
			</div>
			{#if !repair.refused}
				<div class="action-end">
					<Button
						id="database-repair-btn"
						aria-describedby="database-repair-help"
						busy={!!waiting}
						onclick={ask}>{t('backups_page.repair_button')}</Button
					>
				</div>
			{/if}
		</div>
	</SettingsGroup>
{:else if repair.emptied.length || repair.kept_file}
	<SettingsGroup id="database-damaged" title={t('backups_page.repaired_title')}>
		{#snippet note()}{@render holding()}{/snippet}
		{#if repair.emptied.length}
			<div class="action-row">
				<div class="action-text">
					<p class="action-name">
						{t('backups_page.emptied_title', { tables: tableNames(repair.emptied) })}
					</p>
					<p class="action-help">
						{t('backups_page.emptied_help')}
					</p>
				</div>
				<div class="action-end">
					<LinkButton href="#backup-restore">{t('settings.backup_tab.confirm_button')}</LinkButton>
				</div>
			</div>
		{/if}
		{#if repair.kept_file}
			{@const kept = repair.kept_file}
			<div class="action-row">
				<div class="action-text">
					<p class="action-name">
						{t('backups_page.kept_title', { size: formatBytes(kept.size_bytes) })}
					</p>
					<p class="action-help">{t('backups_page.kept_help', { file: kept.path })}</p>
				</div>
				<div class="action-end">
					<Button id="database-kept-delete" onclick={() => void deleteKept(kept.path)}
						>{t('actions.delete')}</Button
					>
				</div>
			</div>
		{/if}
	</SettingsGroup>
{/if}

{#if asking}
	<Dialog title={t('backups_page.repair_question')} onclose={() => !busy && (asking = false)}>
		<form id="database-repair-form" class="form" onsubmit={submit}>
			<p>
				{names ? t('backups_page.repair_message', { tables: names }) : t('backups_page.repair_message_index')}
			</p>
			<p>{t('backups_page.repair_message_file')}</p>
			{#if error}<Notice tone="danger" role="alert" message={error} />{/if}
			{#if needsPassword}
				<Field label={t('updates.appliance.confirm_password')} id="database-repair-password">
					{#snippet children(f)}
						<Input {...f} type="password" autocomplete="current-password" required bind:value={password} />
					{/snippet}
				</Field>
			{/if}
			{#if needsCode}
				<Field label={t('updates.appliance.confirm_code')} id="database-repair-code">
					{#snippet children(f)}
						<Input {...f} inputmode="numeric" autocomplete="one-time-code" required bind:value={code} />
					{/snippet}
				</Field>
			{/if}
		</form>
		{#snippet footer()}
			<Button disabled={busy} onclick={() => (asking = false)}>{t('actions.cancel')}</Button>
			<Button type="submit" form="database-repair-form" variant="primary" {busy}
				>{t('backups_page.repair_confirm')}</Button
			>
		{/snippet}
	</Dialog>
{/if}

<style>
	/* As the rows of BackupTab.svelte */
	.action-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-2) var(--space-4);
		padding: var(--space-3) var(--row-pad-x);
		border-bottom: 1px solid var(--rule);
	}
	.action-text {
		flex: 1 1 280px;
		min-width: 0;
	}
	.action-text p {
		margin: 0;
	}
	.action-name {
		font-weight: var(--strong);
	}
	.action-help {
		max-width: var(--measure);
		color: var(--text-muted);
		font-size: var(--text-sm);
		overflow-wrap: anywhere;
	}
	.action-end {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
	/* Wide: the action's button in the settings' control column, lined up with the controls below */
	@container settings-rows (min-width: 900px) {
		.action-row {
			display: grid;
			grid-template-columns: minmax(0, 1fr) var(--setting-control-w, 30rem);
		}
	}
	.holding {
		max-width: var(--measure);
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
		overflow-wrap: anywhere;
	}
	.tables {
		margin: 0;
		padding-inline-start: var(--space-5);
		overflow-wrap: anywhere;
	}
	.form {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
	.form p {
		margin: 0;
	}
</style>
