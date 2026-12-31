<!--
  A connection's agent rollout: which devices NeoDesk keeps a Wazuh agent
  on, the version, the Wazuh groups, whether deleting a device removes its
  agent; the state with the devices counted by state, why it stopped with
  Resume, and a dry run of the next run. Reading needs server.config like
  the page; changing it and resuming also org.manage_devices. Switching it
  on, changing its devices or version while it is on, and switching on the
  removal with the device ask first, with the numbers of a dry run of the
  change.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import { listDeviceGroups, type DeviceGroup } from '#lib/api/devices.ts';
	import {
		getRollout,
		resumeRollout,
		rolloutDryRun,
		rolloutStates,
		updateRollout,
		type ConnectionDetail,
		type OrganizationScope,
		type Rollout,
		type RolloutInput,
		type RolloutPlan
	} from '#lib/api/wazuh.ts';
	import { formatDateTime, formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { link } from '#lib/nav.ts';
	import { can, canWrite } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import { errorText } from '#lib/util/error-text.ts';
	import { asksFirst, codeKey, planNumbers, rolloutBody, rolloutForm, type RolloutForm } from './rollout.ts';

	let { connection, organizations }: { connection: ConnectionDetail; organizations: OrganizationScope[] } =
		$props();

	let rollout = $state.raw<Rollout>();
	let groups = $state.raw<DeviceGroup[]>([]);
	let groupsError = $state('');
	let plan = $state.raw<RolloutPlan>();
	let loadError = $state('');
	let error = $state('');
	let busy = $state(false);
	let planning = $state(false);
	/** The form: the rollout as saved, changed by the person */
	let form = $state<RolloutForm>({
		scope: 'all',
		org: '',
		group: 0,
		version: '',
		orgGroups: false,
		groups: '',
		removeOnDelete: false,
		address: '',
		port: ''
	});
	const canChange = $derived(canWrite('server.config') && can('org.manage_devices') && !connection.orphaned);
	const orgConnection = $derived(connection.scope === 'organization');

	function fill(r: Rollout) {
		rollout = r;
		form = rolloutForm(r);
	}

	async function load() {
		loadError = '';
		try {
			fill(await getRollout(connection.id));
		} catch (err) {
			loadError = err instanceof Error ? err.message : t('errors.server_error');
		}
		await loadGroups();
	}

	async function loadGroups() {
		try {
			groups = await listDeviceGroups();
			groupsError = '';
		} catch (err) {
			groupsError = errorText(err, t('errors.server_error'));
		}
	}
	$effect(() => {
		void connection.id;
		untrack(() => void load());
	});

	const input = (): RolloutInput => rolloutBody(form, connection);

	/** A code's words, never the code */
	function codeText(code: string): string {
		const key = codeKey(code);
		const text = t(key);
		return text === key ? t('wazuh_rollout.code_other') : text;
	}

	/** Which devices a change selects, in words */
	function scopeText(body: RolloutInput): string {
		switch (body.scope) {
			case 'organization':
				return t('wazuh_rollout.scope_text_organization', {
					name: organizations.find((o) => o.id === body.scope_org_id)?.name ?? body.scope_org_id ?? ''
				});
			case 'group': {
				const group = groups.find((x) => Number(x.id) === body.scope_group_id);
				return t('wazuh_rollout.scope_text_group', {
					name: group?.name ?? String(body.scope_group_id ?? '')
				});
			}
		}
		return t(orgConnection ? 'wazuh_rollout.scope_org_all' : 'wazuh_rollout.scope_all');
	}

	/** Asks before a save that does more to devices, with the numbers of a dry run of it; false: don't save */
	async function confirmed(body: RolloutInput): Promise<boolean> {
		const ask = rollout ? asksFirst(rollout, body) : null;
		if (!ask) return true;
		let p: RolloutPlan;
		try {
			p = await rolloutDryRun(connection.id, body);
		} catch (err) {
			error = err instanceof Error ? err.message : t('errors.server_error');
			return false;
		}
		const removal = body.remove_on_delete === true && !rollout?.remove_on_delete;
		const title = t(`wazuh_rollout.confirm_${ask}_title`);
		const confirmLabel = ask === 'on' ? t('wazuh_rollout.switch_on') : t('actions.save');
		const danger = ask === 'remove_on_delete' || removal;
		// The one the server refuses
		if (ask === 'on' && p.error === 'agents_sync_off') {
			error = t('wazuh_rollout.error_agents_sync_off');
			return false;
		}
		// No numbers now (Wazuh doesn't answer, the connection is off): the
		// server takes the change all the same
		if (p.error)
			return confirm({
				title,
				message: t('wazuh_rollout.confirm_uncounted', {
					scope: scopeText(body),
					reason: t(`wazuh_rollout.error_${p.error}`)
				}),
				confirmLabel,
				danger
			});
		const n = planNumbers(p);
		const removalText = t('wazuh_rollout.confirm_remove_on_delete', { count: formatNumber(n.inScope) });
		let message =
			ask === 'remove_on_delete'
				? removalText
				: t(`wazuh_rollout.confirm_${ask}`, {
						scope: scopeText(body),
						install: formatNumber(n.install),
						upgrade: formatNumber(n.upgrade)
					});
		if (n.outOfScope > 0)
			message += ' ' + t('wazuh_rollout.confirm_out_of_scope', { count: formatNumber(n.outOfScope) });
		return confirm({
			title,
			message,
			items: n.reasons.map((r) =>
				t('wazuh_rollout.reason_count', {
					count: formatNumber(r.count),
					reason: t(`wazuh_rollout.reason_${r.reason}`)
				})
			),
			after: removal && ask !== 'remove_on_delete' ? removalText : undefined,
			confirmLabel,
			danger
		});
	}

	/** Saves, after the confirmation when the change asks for one; the buttons stay busy from the first click on */
	async function save(body: RolloutInput) {
		if (busy) return;
		busy = true;
		error = '';
		try {
			if (!(await confirmed(body))) return;
			fill(await updateRollout(connection.id, body));
			plan = undefined;
		} catch (err) {
			error = err instanceof Error ? err.message : t('errors.server_error');
		} finally {
			busy = false;
		}
	}

	async function resume() {
		busy = true;
		error = '';
		try {
			fill(await resumeRollout(connection.id));
		} catch (err) {
			error = err instanceof Error ? err.message : t('errors.server_error');
		} finally {
			busy = false;
		}
	}

	async function dryRun() {
		planning = true;
		error = '';
		try {
			plan = await rolloutDryRun(connection.id);
		} catch (err) {
			error = err instanceof Error ? err.message : t('errors.server_error');
		} finally {
			planning = false;
		}
	}

	const scopeOptions = $derived([
		{
			value: 'all' as const,
			label: t(orgConnection ? 'wazuh_rollout.scope_org_all' : 'wazuh_rollout.scope_all')
		},
		...(orgConnection
			? []
			: [{ value: 'organization' as const, label: t('wazuh_rollout.scope_organization') }]),
		{ value: 'group' as const, label: t('wazuh_rollout.scope_group') }
	]);
	const counted = $derived(rolloutStates.filter((state) => (rollout?.counts[state] ?? 0) > 0));
	const devicesHref = (state: string) =>
		link(
			`/devices?wazuhRollout=${encodeURIComponent(state)}&wazuhConnection=${encodeURIComponent(connection.id)}`
		);
</script>

<FormSection title={t('wazuh_rollout.title')} id="wazuh-rollout">
	{#if loadError}
		<States kind="error" message={loadError} onretry={load} />
	{:else if !rollout}
		<States kind="loading" />
	{:else}
		<p class="state" role="status">
			{t(`wazuh_rollout.rollout_${rollout.state}`)}
			{#if rollout.state !== 'off' && rollout.last_run_at}
				<span class="note">{t('wazuh_rollout.last_run', { time: formatDateTime(rollout.last_run_at) })}</span>
			{/if}
		</p>
		{#if rollout.last_error && rollout.state === 'running'}
			<Notice tone="warning" message={t(`wazuh_rollout.error_${rollout.last_error}`)} />
		{/if}
		{#if rollout.stop}
			<Notice
				tone="danger"
				message={rollout.stop.finished_count > 0
					? t('wazuh_rollout.stopped_because', {
							failed: formatNumber(rollout.stop.failed_count),
							finished: formatNumber(rollout.stop.finished_count),
							reason: codeText(rollout.stop.code)
						})
					: t('wazuh_rollout.stopped_account', { reason: codeText(rollout.stop.code) })}
			/>
			{#if canChange}
				<div class="buttons">
					<Button variant="primary" onclick={resume} {busy}>{t('wazuh_rollout.resume')}</Button>
				</div>
			{/if}
		{/if}
		{#if counted.length && rollout.state !== 'off'}
			<ul class="counts">
				{#each counted as state (state)}
					<li>
						<a href={devicesHref(state)}
							>{t('wazuh_rollout.count', {
								state: t(`wazuh_rollout.state_${state}`),
								count: formatNumber(rollout.counts[state] ?? 0)
							})}</a
						>
					</li>
				{/each}
			</ul>
		{/if}

		{#if !canChange && !connection.orphaned}
			<p class="note">{t('wazuh_rollout.read_only')}</p>
		{/if}
		<form
			onsubmit={(event) => {
				event.preventDefault();
				void save(input());
			}}
		>
			<Field label={t('wazuh_rollout.scope')} width="host">
				{#snippet children(f)}<Select
						{...f}
						options={scopeOptions}
						bind:value={form.scope}
						disabled={!canChange}
					/>{/snippet}
			</Field>
			{#if form.scope === 'organization' && !orgConnection}
				<Field label={t('wazuh_rollout.organization')} width="host">
					{#snippet children(f)}<Select
							{...f}
							options={organizations.map((org) => ({ value: org.id, label: org.name }))}
							bind:value={form.org}
							disabled={!canChange}
						/>{/snippet}
				</Field>
			{/if}
			{#if form.scope === 'group'}
				<Field label={t('wazuh_rollout.device_group')} width="host">
					{#snippet children(f)}<Select
							{...f}
							options={groups.flatMap((g) =>
								g.id === undefined ? [] : [{ value: Number(g.id), label: g.name ?? String(g.id) }]
							)}
							bind:value={form.group}
							disabled={!canChange || !!groupsError}
						/>{/snippet}
				</Field>
				{#if groupsError}<States kind="error" message={groupsError} onretry={() => void loadGroups()} />{/if}
			{/if}
			<Field label={t('wazuh_rollout.version')} hint={t('wazuh_rollout.version_hint')} width="short">
				{#snippet children(f)}<Input
						{...f}
						bind:value={form.version}
						placeholder={connection.version || '4.14.11'}
						disabled={!canChange}
					/>{/snippet}
			</Field>
			<Field label={t('wazuh_rollout.groups')} hint={t('wazuh_rollout.groups_hint')} width="host">
				{#snippet children(f)}<Input {...f} bind:value={form.groups} disabled={!canChange} />{/snippet}
			</Field>
			<Switch label={t('wazuh_rollout.org_groups')} bind:checked={form.orgGroups} disabled={!canChange} />
			<Switch
				label={t('wazuh_rollout.remove_on_delete')}
				bind:checked={form.removeOnDelete}
				disabled={!canChange}
			/>
			<Field
				label={t('wazuh_rollout.manager_address')}
				hint={t('wazuh_rollout.manager_address_hint')}
				width="host"
			>
				{#snippet children(f)}<Input {...f} bind:value={form.address} disabled={!canChange} />{/snippet}
			</Field>
			<Field label={t('wazuh_rollout.manager_port')} width="short">
				{#snippet children(f)}<Input
						{...f}
						type="number"
						bind:value={form.port}
						placeholder="1514"
						disabled={!canChange}
					/>{/snippet}
			</Field>
			{#if canChange}
				<div class="buttons">
					{#if rollout.state === 'off'}
						<Button variant="primary" onclick={() => save({ ...input(), enabled: true })} {busy}
							>{t('wazuh_rollout.switch_on')}</Button
						>
						<Button type="submit" {busy}>{t('actions.save')}</Button>
					{:else}
						<Button type="submit" variant="primary" {busy}>{t('actions.save')}</Button>
						<Button onclick={() => save({ enabled: false })} {busy}>{t('wazuh_rollout.switch_off')}</Button>
					{/if}
					<Button onclick={dryRun} busy={planning}>{t('wazuh_rollout.dry_run')}</Button>
				</div>
			{:else}
				<div class="buttons">
					<Button flush onclick={dryRun} busy={planning}>{t('wazuh_rollout.dry_run')}</Button>
				</div>
			{/if}
		</form>
		{#if error}<Notice tone="danger" message={error} />{/if}
		{#if plan}
			<div class="plan" role="status">
				{#if plan.error}
					<p>{t(`wazuh_rollout.error_${plan.error}`)}</p>
				{:else}
					{@const n = planNumbers(plan)}
					{#if plan.state === 'stopped' || plan.state === 'off'}
						<p>{t(`wazuh_rollout.plan_${plan.state}`)}</p>
					{/if}
					<p>{t('wazuh_rollout.plan_install', { count: formatNumber(n.install) })}</p>
					<p>{t('wazuh_rollout.plan_upgrade', { count: formatNumber(n.upgrade) })}</p>
					<p>{t('wazuh_rollout.plan_queue', { count: formatNumber(plan.queue_count) })}</p>
					<p>{t('wazuh_rollout.plan_waiting', { count: formatNumber(plan.waiting_count) })}</p>
					{#if n.outOfScope}
						<p>{t('wazuh_rollout.plan_out_of_scope', { count: formatNumber(n.outOfScope) })}</p>
						<ul>
							{#each n.reasons as r (r.reason)}
								<li>
									{t('wazuh_rollout.reason_count', {
										count: formatNumber(r.count),
										reason: t(`wazuh_rollout.reason_${r.reason}`)
									})}
								</li>
							{/each}
						</ul>
					{/if}
					{#if plan.queue.length}
						<ul>
							{#each plan.queue.slice(0, 20) as job (job.device_id)}
								<li>
									{job.device_name || job.device_id}: {t(
										`wazuh_rollout.job_${job.action}`
									)}{#if job.reason === 'policy'}.
										{t('wazuh_rollout.code_policy')}{/if}
								</li>
							{/each}
						</ul>
					{/if}
				{/if}
			</div>
		{/if}
	{/if}
</FormSection>

<style>
	form,
	.plan {
		display: grid;
		gap: var(--space-3);
		min-width: 0;
		overflow-wrap: anywhere;
	}
	p,
	ul {
		margin: 0;
	}
	.note {
		display: block;
		color: var(--text-secondary);
	}
	.counts {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-1) var(--space-4);
		padding: 0;
		list-style: none;
	}
	.buttons {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
</style>
