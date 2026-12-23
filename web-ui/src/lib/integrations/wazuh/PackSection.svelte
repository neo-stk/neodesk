<script lang="ts">
	import { untrack } from 'svelte';
	import { confirmPackLoaded, getPackStatus, startPack, type PackStatus } from '#lib/api/wazuh.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Disclosure from '#lib/ui/Disclosure.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Time from '#lib/ui/Time.svelte';
	import CopyBlock from './CopyBlock.svelte';
	import {
		declarations,
		packFiles,
		packSectionID,
		packStageIds,
		packStageLabel,
		packTones,
		packView,
		watchPack,
		type PackAction
	} from './pack.ts';
	import { packCommands } from './reach.svelte.ts';

	// serverOnly: the pack of a Wazuh several organizations may share is a
	// server-wide account's; the section shows its state and no action
	let {
		id,
		disabled,
		serverOnly = false,
		onbusy
	}: { id: string; disabled: boolean; serverOnly?: boolean; onbusy: (busy: boolean) => void } = $props();
	let status = $state.raw<PackStatus>();
	let readError = $state('');
	let actionError = $state('');
	let sending = $state(false);
	let confirm = $state<PackAction | null>(null);
	let poll: ReturnType<typeof watchPack> | undefined;
	let pageLifetime: AbortController | undefined;

	const nodeTones = { loaded: 'good', waiting: 'waiting', unknown: 'neutral' } as const;
	const view = $derived(status && packView(status));
	const run = $derived(status?.run);
	const commands = $derived(packCommands(view?.action, serverOnly));
	const canChange = $derived(!disabled && !sending && !readError && commands === 'buttons');
	const removing = $derived(confirm === 'remove');
	const canConfirm = $derived(canChange && (removing ? !!status?.installed : view?.action === confirm));
	const currentStage = $derived(packStageIds.find((stage) => stage === run?.stage));
	const restored = $derived(
		run?.stages.filter((stage) => stage.id === 'restore' && stage.state === 'ok' && stage.subject) ?? []
	);

	$effect(() => {
		const connection = id;
		const lifetime = new AbortController();
		pageLifetime = lifetime;
		const watching = untrack(() =>
			watchPack(
				(signal) => getPackStatus(connection, signal),
				(next) => {
					status = next;
					onbusy(next.running || next.interrupted);
					readError = '';
				},
				(error) => {
					readError = error instanceof Error ? error.message : t('errors.server_error');
				}
			)
		);
		poll = watching;
		return () => {
			lifetime.abort();
			watching.stop();
		};
	});

	export function refresh() {
		void poll?.refresh();
	}

	async function submit() {
		if (!confirm || !status || !canConfirm || !pageLifetime) return;
		const signal = pageLifetime.signal;
		const operation = removing ? 'uninstall' : 'install';
		confirm = null;
		actionError = '';
		sending = true;
		try {
			const started = await startPack(id, operation, signal);
			if (!signal.aborted) {
				status = { ...status, run: started, running: true };
				onbusy(true);
			}
		} catch (error) {
			if (!signal.aborted) actionError = error instanceof Error ? error.message : t('errors.server_error');
		} finally {
			if (!signal.aborted) {
				sending = false;
				refresh();
			}
		}
	}

	/** The admin says that every node of the cluster loaded the change */
	async function loaded() {
		if (!pageLifetime || sending) return;
		const signal = pageLifetime.signal;
		actionError = '';
		sending = true;
		try {
			const next = await confirmPackLoaded(id, signal);
			if (!signal.aborted) status = next;
		} catch (error) {
			if (!signal.aborted) actionError = error instanceof Error ? error.message : t('errors.server_error');
		} finally {
			if (!signal.aborted) sending = false;
		}
	}
</script>

<FormSection title={t('wazuh_pack.title')} id={packSectionID}>
	{#if readError && !status}
		<States kind="error" message={readError} onretry={refresh} />
	{:else if status && view}
		<div aria-live="polite">
			<Status
				tone={packTones[view.state]}
				label={t(`wazuh_pack.state_${view.state}`, {
					version: formatNumber(status.installed?.version ?? status.shipped.version),
					shipped: formatNumber(status.shipped.version)
				})}
			/>
			{#if view.state === 'running' && currentStage}
				<p class="stage">{t(`wazuh_pack.stage_${currentStage}`)}</p>
			{/if}
		</div>
		{#if status.installed && view.state !== 'running'}
			{#if status.installed.installed_at || status.installed.installed_by}
				<dl>
					{#if status.installed.installed_at}
						<dt>{t('wazuh_pack.installed_at')}</dt>
						<dd><Time value={status.installed.installed_at} relative={false} /></dd>
					{/if}
					{#if status.installed.installed_by}
						<dt>{t('wazuh_pack.installed_by')}</dt>
						<dd>{status.installed.installed_by}</dd>
					{/if}
				</dl>
			{/if}
		{/if}
		{#if view.state === 'cluster' && status.restart}
			<ul class="nodes">
				{#each status.restart.nodes as node (node.node)}
					<li>
						<code translate="no">{node.node}</code>
						<Status tone={nodeTones[node.loaded]} label={t(`wazuh_pack.node_${node.loaded}`)} />
					</li>
				{/each}
			</ul>
			<div><CopyBlock value={status.restart.command} label={t('wazuh_pack.command')} /></div>
			{#if serverOnly}
				<p class="note">{t('api_errors.wazuh_pack_server_only')}</p>
			{:else}
				<div class="commands confirm">
					<Button flush disabled={disabled || sending} busy={sending} onclick={loaded}
						>{t('wazuh_pack.confirm_loaded')}</Button
					>
				</div>
			{/if}
		{:else if view.state === 'restart' && status.restart}
			<div><CopyBlock value={status.restart.command} label={t('wazuh_pack.command')} /></div>
		{/if}
		{#if view.listLines && !status.running}
			<div>
				<p>{t('wazuh_pack.declare_lists')}</p>
				<CopyBlock value={view.listLines} label={t('wazuh_pack.list_lines')} />
			</div>
		{/if}
		{#if !status.running}
			{#each status.installed?.workers_missing_lists ?? [] as worker (worker.node)}
				<div>
					<p>{t('wazuh_pack.declare_lists_node', { node: worker.node })}</p>
					<CopyBlock value={declarations(worker.lists)} label={t('wazuh_pack.list_lines')} />
				</div>
			{/each}
		{/if}

		{#if run?.left_out.length && !status.running}
			<div data-testid="pack-left-out">
				<p>{t('wazuh_pack.left_out')}</p>
				<ul>
					{#each run.left_out as rule (`${rule.rule_id} ${rule.needs_rule_id}`)}
						<li>{t('wazuh_pack.left_out_rule', { rule: rule.rule_id, needs: rule.needs_rule_id })}</li>
					{/each}
				</ul>
			</div>
		{/if}
		{#if run?.list_warnings.length && !status.running}
			<div data-testid="pack-list-warnings">
				<Notice tone="warning" message={t('wazuh_pack.list_warnings')} />
				<ul>
					{#each run.list_warnings as entry (`${entry.list} ${entry.entry}`)}
						<li>
							{t('wazuh_pack.list_warning_entry', {
								list: entry.list,
								entry: entry.entry,
								write: entry.write
							})}
						</li>
					{/each}
				</ul>
			</div>
		{/if}
		{#if run && (view.state === 'failed' || view.state === 'refused' || view.state === 'restore')}
			{#if run.needs_setup}<Notice tone="warning" message={t('wazuh_pack.needs_setup')} />{/if}
			{#if run.error && !run.to_restore.length}<p translate="no" lang="en">{run.error}</p>{/if}
			{#if run.restored}<p>{t('wazuh_pack.restored')}</p>{/if}
			{#if !run.restored && restored.length}
				<ul translate="no" lang="en">
					{#each restored as stage, i (i)}
						<li><code>{stage.subject}</code> {stage.message}</li>
					{/each}
				</ul>
			{/if}
			{#if run.to_restore.length}
				<div>
					<h4>{t('wazuh_pack.manual_restore')}</h4>
					<ul translate="no">
						{#each run.to_restore as task, i (i)}<li>{task}</li>{/each}
					</ul>
				</div>
			{/if}
		{/if}

		{#if commands === 'server_only'}
			<p class="note">{t('api_errors.wazuh_pack_server_only')}</p>
		{:else if commands === 'buttons'}
			<div class="commands">
				<Button
					variant={view.action === 'remove' ? 'secondary' : 'primary'}
					disabled={!canChange}
					busy={sending}
					onclick={() => {
						if (view?.action) confirm = view.action;
					}}>{t(`wazuh_pack.action_${view.action}`)}</Button
				>
				{#if status.installed && view.action !== 'remove'}
					<Button disabled={!canChange} onclick={() => (confirm = 'remove')}
						>{t('wazuh_pack.action_remove')}</Button
					>
				{/if}
			</div>
		{/if}

		{#if run?.stages.length}
			<Disclosure title={t('wazuh_pack.run_details')} level={4} open={view.state === 'running'}>
				<ol class="stages">
					{#each run.stages as stage, i (i)}
						<li>
							<Status tone={stage.state} label={t(packStageLabel(stage))} />
							{#if stage.subject}
								<code translate="no">{stage.subject}</code>{/if}
							<p translate="no" lang="en">{stage.message}</p>
						</li>
					{/each}
				</ol>
			</Disclosure>
		{/if}
		{#if readError}<Notice tone="warning" message={readError} />{/if}
		{#if actionError}<Notice tone="danger" message={actionError} />{/if}
	{:else}
		<States kind="loading" />
	{/if}
</FormSection>

{#if confirm && status}
	<Dialog
		title={t(`wazuh_pack.action_${confirm}`)}
		message={t(removing ? 'wazuh_pack.confirm_remove' : 'wazuh_pack.confirm_write')}
		onclose={() => (confirm = null)}
	>
		<ul translate="no">
			{#each packFiles(status, removing) as file (file)}<li><code>{file}</code></li>{/each}
		</ul>
		{#if !removing && status.update_available}<p>{t('wazuh_pack.confirm_retired_files')}</p>{/if}
		<p>{t(`wazuh_pack.confirm_load_${status.cluster ? 'cluster' : status.reload}`)}</p>
		{#snippet footer()}
			<Button data-autofocus onclick={() => (confirm = null)}>{t('actions.cancel')}</Button>
			<Button variant={removing ? 'danger' : 'primary'} disabled={!canConfirm} onclick={submit}
				>{t(`wazuh_pack.action_${confirm}`)}</Button
			>
		{/snippet}
	</Dialog>
{/if}

<style>
	.note {
		margin: 0;
		color: var(--text-muted);
	}
	p,
	h4,
	ul,
	ol,
	dl,
	dd {
		margin: 0;
	}
	p,
	dd,
	li {
		overflow-wrap: anywhere;
	}
	p + ul,
	ul + p,
	p + :global(pre) {
		margin-top: var(--space-2);
	}
	dl,
	.confirm {
		--flush-start-gutter: calc(var(--control-pad-x) + 1px);
	}
	.commands {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2) var(--space-3);
	}
	dt,
	.stages p,
	.stage {
		color: var(--text-muted);
	}
	.nodes {
		display: grid;
		gap: var(--space-1);
		padding: 0;
		list-style: none;
	}
	.nodes li {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-1) var(--space-3);
	}
	.stages {
		padding-inline-start: var(--space-5);
	}
	.stages li {
		padding-block: var(--space-2);
		border-top: 1px solid var(--rule);
	}
</style>
