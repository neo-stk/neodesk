<script lang="ts">
	import { untrack } from 'svelte';
	import {
		getAgentCoverage,
		getKeptFields,
		setKeptFields,
		syncAgents,
		updateConnection,
		type AgentCoverage,
		type Connection
	} from '#lib/api/wazuh.ts';
	import { formatWords, formatNumber } from '#lib/i18n/format.ts';
	import { i18n, t, tn } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { can, canWrite } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import { agentsHref, agentSyncOn, coverageHref, coverageItems, type CoverageItem } from './agents.ts';
	import { wazuhReach } from './reach.svelte.ts';
	import Time from '#lib/ui/Time.svelte';
	import {
		choices,
		fieldChanges,
		fieldChoices,
		fieldConfirmation,
		type FieldChoice
	} from './device-state.ts';

	let { connection, onchange }: { connection: Connection; onchange: () => void } = $props();
	let saved = $state.raw(untrack(() => connection));
	let enabled = $state(untrack(() => connection.sync.agents));
	let group = $state(untrack(() => connection.agent_group));
	let auditFile = $state(untrack(() => connection.audit_file));
	let coverage = $state.raw<AgentCoverage>();
	let kept = $state.raw<string[]>();
	let selected = $state.raw<FieldChoice[]>([]);
	let keepPartial = $state(false);
	// The fields everyone who can see the device reads once kept, as the server names them
	let visibleToDeviceView = $state.raw<string[]>([]);
	const fieldEdit = $derived(kept && fieldChanges(kept, selected, visibleToDeviceView, keepPartial));
	const fieldDirty = $derived(!!fieldEdit && (fieldEdit.add.length > 0 || fieldEdit.release.length > 0));
	const fieldLabels: Record<FieldChoice, string> = {
		agents: 'wazuh_state.field_agents',
		critical: 'wazuh_state.field_critical',
		high: 'wazuh_state.field_high',
		sca: 'wazuh_state.field_sca',
		serial: 'wazuh_state.serial'
	};

	function readFields(fields: { key: string }[], visible?: string[]) {
		if (visible) visibleToDeviceView = visible;
		kept = fields.map(({ key }) => key);
		selected = choices.filter((choice) => fieldChoices[choice].every((key) => kept?.includes(key)));
		keepPartial = !selected.includes('agents') && fieldChoices.agents.some((key) => kept?.includes(key));
	}

	function select(choice: FieldChoice, checked: boolean) {
		if (choice === 'agents') keepPartial = false;
		selected = checked ? [...selected, choice] : selected.filter((item) => item !== choice);
	}
	let busy = $state(false);
	let settingsError = $state('');
	let coverageError = $state('');
	let fieldsError = $state('');
	const dirty = $derived(
		enabled !== saved.sync.agents || group.trim() !== saved.agent_group || auditFile !== saved.audit_file
	);
	const disabled = $derived(!canWrite('server.config') || saved.orphaned || connection.setup_running || busy);
	const metrics: CoverageItem[] = [
		'without_agent',
		'unlinked',
		'disconnected',
		'outdated',
		'never_connected'
	];
	const counts = $derived(coverage && coverageItems(coverage));
	const messageOf = (error: unknown) => (error instanceof Error ? error.message : t('errors.server_error'));

	async function load(id: string, signal?: AbortSignal) {
		coverageError = '';
		fieldsError = '';
		await Promise.all([
			getAgentCoverage(id, signal).then(
				(value) => {
					if (!signal?.aborted) coverage = value;
				},
				(error) => {
					if (!signal?.aborted) coverageError = messageOf(error);
				}
			),
			getKeptFields(id, signal).then(
				(value) => {
					if (!signal?.aborted) readFields(value.fields, value.visible_to_device_view);
				},
				(error) => {
					if (!signal?.aborted) fieldsError = messageOf(error);
				}
			)
		]);
	}

	$effect(() => {
		const request = new AbortController();
		const id = connection.id;
		untrack(() => void load(id, request.signal));
		return () => request.abort();
	});

	async function run(action: () => Promise<void>) {
		if (disabled) return;
		busy = true;
		settingsError = '';
		try {
			await action();
		} catch (error) {
			settingsError = messageOf(error);
		} finally {
			busy = false;
		}
	}

	function save() {
		return run(async () => {
			const groupChanged = group.trim() !== saved.agent_group;
			const resetsAgentData = groupChanged && (await getAgentCoverage(saved.id)).has_agent_data;
			if (
				resetsAgentData &&
				!(await confirm({
					title: t('wazuh_agents.group_change_title'),
					message: t('wazuh_agents.reset_agents_help'),
					confirmLabel: t('actions.save'),
					danger: true
				}))
			)
				return;
			if (
				!resetsAgentData &&
				kept?.length &&
				saved.sync.agents &&
				!enabled &&
				!(await confirm({
					title: t('wazuh_agents.pause_title'),
					message: t('wazuh_agents.pause_help'),
					confirmLabel: t('actions.save')
				}))
			)
				return;
			saved = await updateConnection(saved.id, {
				...(enabled !== saved.sync.agents ? { sync: { agents: enabled } } : {}),
				...(group.trim() !== saved.agent_group ? { agent_group: group.trim() } : {}),
				...(auditFile !== saved.audit_file ? { audit_file: auditFile } : {})
			});
			enabled = saved.sync.agents;
			group = saved.agent_group;
			auditFile = saved.audit_file;
			onchange();
			await load(saved.id);
		});
	}

	async function changeFields(event: SubmitEvent) {
		event.preventDefault();
		const expected = kept;
		const change = fieldEdit;
		if (disabled || !expected || !change || !fieldDirty) return;
		const question = fieldConfirmation(change, t, formatWords);
		if (question && !(await confirm({ ...question, confirmLabel: t('actions.save') }))) return;
		busy = true;
		fieldsError = '';
		try {
			const answer = await setKeptFields(saved.id, change.add, change.release, expected);
			readFields(answer.fields);
			onchange();
		} catch (error) {
			// Read the fields again: another administrator may have changed them meanwhile
			await load(saved.id);
			fieldsError = messageOf(error);
		} finally {
			busy = false;
		}
	}
</script>

<FormSection title={t('wazuh_agents.agents')} id="wazuh-agents">
	<form
		onsubmit={(event) => {
			event.preventDefault();
			void save();
		}}
	>
		<Switch
			label={t('wazuh_agents.sync')}
			hint={t('wazuh_agents.sync_help')}
			bind:checked={enabled}
			{disabled}
		/>
		{#if connection.whole_manager}
			<p class="note">{t('wazuh.manager_use_whole_help')}</p>
		{:else if connection.scope === 'organization' && !wazuhReach.serverWide}
			<!-- An organization's connection reads its own group; only a
			     server-wide account names another -->
			<p class="note">
				<strong>{t('wazuh_agents.agent_group')}</strong>
				<code translate="no">{connection.agent_group}</code>
			</p>
		{:else}
			<Field label={t('wazuh_agents.agent_group')} hint={t('wazuh_agents.agent_group_help')} width="medium">
				{#snippet children(f)}<Input {...f} bind:value={group} {disabled} />{/snippet}
			</Field>
		{/if}
		<Switch
			label={t('wazuh_agents.audit_file')}
			hint={t('wazuh_agents.audit_file_help')}
			bind:checked={auditFile}
			{disabled}
		/>
		{#if dirty}<Button variant="primary" type="submit" {disabled}>{t('actions.save')}</Button>{/if}
	</form>
	{#if settingsError}<Notice tone="danger" message={settingsError} />{/if}
	<div class="sync" aria-live="polite">
		{#if coverageError}
			<Notice tone="danger" message={coverageError} />
			<Button size="sm" onclick={() => void load(saved.id)} {disabled}>{t('actions.refresh')}</Button>
		{:else if coverage}
			<p class="last-sync">
				<strong>{t('wazuh_agents.last_sync')}</strong>
				{#if coverage.last_sync_at}
					<span><Time value={coverage.last_sync_at} relativeLocale={i18n.lang} seconds /></span>
					<span
						>{t(
							`wazuh_agents.sync_${coverage.last_sync_error ? 'failed' : coverage.last_sync_complete ? 'complete' : 'partial'}`
						)}</span
					>
				{:else}<span>{t('wazuh_agents.sync_never')}</span>{/if}
			</p>
			{#if coverage.last_sync_error}<Notice tone="danger" lang="en" message={coverage.last_sync_error} />{/if}
			{#if coverage.last_sync_notes.length}
				<ul lang="en">
					{#each coverage.last_sync_notes as note, index (index)}<li>{note}</li>{/each}
				</ul>
			{/if}
		{/if}
	</div>
	<div class="links">
		<Button
			flush
			size="sm"
			disabled={disabled || dirty || !agentSyncOn(saved)}
			onclick={() =>
				void run(async () => {
					await syncAgents(saved.id);
					await load(saved.id);
				})}>{t('wazuh_agents.sync_now')}</Button
		>
		<Button size="sm" href={link(agentsHref(saved.id))}>{t('wazuh_agents.agents')}</Button>
		<Button size="sm" href={link(agentsHref(saved.id, { view: 'suggestions' }))}
			>{t('wazuh_agents.suggestions')}{#if coverage}
				&nbsp;({formatNumber(coverage.suggestions_open_count)}){/if}</Button
		>
	</div>
	{#if counts}
		<ul class="coverage">
			{#each metrics as metric (metric)}
				{@const count = tn(
					`wazuh_agents.count_${metric}_one`,
					`wazuh_agents.count_${metric}_many`,
					counts[metric]
				)}
				<li>
					{#if metric !== 'without_agent' || can('device.view')}
						<a href={link(coverageHref(saved.id, metric))}>{count}</a>
					{:else}{count}{/if}
				</li>
			{/each}
		</ul>
	{/if}
</FormSection>

<FormSection title={t('wazuh_state.kept_fields')} id="wazuh-kept-fields">
	{#if fieldsError}<Notice tone="danger" message={fieldsError} />{/if}
	{#if kept}
		<form onsubmit={changeFields} aria-describedby="wazuh-kept-fields-help">
			<p id="wazuh-kept-fields-help" class="hint">{t('wazuh_state.kept_fields_help')}</p>
			{#each choices as choice (choice)}
				<Checkbox
					label={t(fieldLabels[choice])}
					checked={selected.includes(choice)}
					indeterminate={choice === 'agents' && keepPartial}
					{disabled}
					onchange={(e) => select(choice, e.currentTarget.checked)}
				/>
			{/each}
			<Button type="submit" variant="primary" disabled={disabled || !fieldDirty}>{t('actions.save')}</Button>
		</form>
	{/if}
</FormSection>

<style>
	.note {
		margin: 0;
		color: var(--text-muted);
		overflow-wrap: anywhere;
	}
	form,
	.sync {
		display: grid;
		justify-items: start;
		gap: var(--space-2);
	}
	p,
	ul {
		margin: 0;
	}
	.hint {
		color: var(--text-secondary);
	}
	/* The label, the time and the outcome as three parts of one line */
	.last-sync {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-3);
	}
	.links {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.coverage {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2) var(--space-4);
		padding: 0;
		list-style: none;
	}
</style>
