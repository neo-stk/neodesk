<script lang="ts">
	import {
		changeRollout,
		getRollout,
		type Rollout,
		type RolloutChange,
		type UpdateGroup
	} from '#lib/api/companion.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Select from '#lib/ui/Select.svelte';
	import SearchField from '#lib/ui/SearchField.svelte';
	import States from '#lib/ui/States.svelte';
	import Time from '#lib/ui/Time.svelte';
	import Version from '#lib/ui/Version.svelte';

	let data = $state.raw<Rollout | null>(null);
	let opened = $state(false);
	let busy = $state(false);
	let error = $state('');
	let chosen = $state<Record<string, string>>({});
	let filter = $state<string>('all');
	let query = $state('');
	const groups: UpdateGroup[] = ['pilot', 'production', ''];

	const pilot = $derived(data?.groups.find((group) => group.name === 'pilot'));
	const production = $derived(data?.groups.find((group) => group.name === 'production'));
	const devices = $derived(
		data?.devices.filter(
			(device) =>
				(filter === 'all' || device.group === filter) &&
				device.device_id.toLowerCase().includes(query.trim().toLowerCase())
		) ?? []
	);
	const groupOptions = $derived(groups.map((value) => ({ value, label: groupLabel(value) })));
	const releases = $derived([
		{ value: '', label: t('companion.rollout_choose_release') },
		...(data?.releases ?? []).map((tag) => ({ value: tag, label: tag }))
	]);

	function groupLabel(group: UpdateGroup): string {
		return t(`companion.rollout_${group || 'unassigned'}`);
	}

	function resultLabel(result: string): string {
		return t(`companion.rollout_result_${result}`);
	}

	async function load() {
		if (busy) return;
		busy = true;
		error = '';
		try {
			data = await getRollout();
		} catch (err) {
			error = err instanceof Error ? err.message : t('companion.request_failed');
		} finally {
			busy = false;
		}
	}

	async function change(body: RolloutChange) {
		if (busy) return false;
		busy = true;
		error = '';
		try {
			data = await changeRollout(body);
			chosen = {};
			return true;
		} catch (err) {
			error = err instanceof Error ? err.message : t('companion.request_failed');
			return false;
		} finally {
			busy = false;
		}
	}

	async function pin(group: UpdateGroup, current: string, release: string, rollback: boolean) {
		if (
			rollback &&
			!(await confirm({
				title: t('companion.rollout_rollback'),
				message: t('companion.rollout_rollback_confirm', {
					group: groupLabel(group),
					from: current,
					to: release
				}),
				confirmLabel: t('companion.rollout_rollback'),
				danger: true
			}))
		)
			return;
		await change({ action: rollback ? 'rollback' : 'pin', group, tag: release, expected_tag: current });
	}
</script>

<details
	class="section rollout"
	ontoggle={(event) => {
		opened = event.currentTarget.open;
		if (opened && !data && !busy) void load();
	}}
>
	<summary>{t('companion.rollout_title')}</summary>
	<p class="section-note">{t('companion.rollout_hint')}</p>
	{#if !data}
		{#if error}
			<States kind="error" message={error} onretry={() => void load()} />
		{:else if opened}
			<States kind="loading" />
		{/if}
	{:else}
		<div class="rollout-actions">
			<Button flush onclick={() => void load()} {busy}>{t('companion.rollout_refresh')}</Button>
			<Button
				variant="primary"
				disabled={busy || !pilot?.results.installed || !!pilot.rollback_from || pilot.tag === production?.tag}
				onclick={() =>
					void change({ action: 'promote', tag: pilot?.tag ?? '', expected_tag: production?.tag ?? '' })}
			>
				{t('companion.rollout_promote')}
			</Button>
		</div>
		<FormStatus message={error} tone="error" />
		<div class="table-scroll">
			<table class="data-table">
				<thead
					><tr>
						<th scope="col">{t('companion.rollout_group')}</th>
						<th scope="col">{t('companion.rollout_target')}</th>
						<th scope="col">{t('companion.rollout_results')}</th>
						<th scope="col">{t('companion.rollout_set_release')}</th>
					</tr></thead
				>
				<tbody>
					{#each data.groups as group (group.name)}
						{@const release = chosen[group.name] ?? ''}
						{@const older = group.rollback_tags.includes(release)}
						<tr>
							<th scope="row">{groupLabel(group.name)}</th>
							<td>
								<Version
									version={group.tag}
									empty={group.name || data.require_approval
										? t('companion.rollout_unpinned')
										: t('companion.rollout_result_automatic')}
								/>
								{#if group.rollback_from}
									<div class="text-muted">
										{t('companion.rollout_rollback_from', { version: group.rollback_from })}
									</div>
								{/if}
							</td>
							<td>
								{#each Object.entries(group.results) as [result, count] (result)}
									<div>{resultLabel(result)} ({formatNumber(count)})</div>
								{:else}
									<span class="text-muted">{t('companion.rollout_no_devices')}</span>
								{/each}
							</td>
							<td>
								{#if group.name}
									<div class="rollout-actions">
										<Select
											small
											options={releases}
											value={release}
											aria-label={t('companion.rollout_release_for', { group: groupLabel(group.name) })}
											onchange={(event) => (chosen[group.name] = event.currentTarget.value)}
											disabled={busy}
										/>
										<Button
											disabled={busy || !release || (release === group.tag && !group.rollback_from)}
											onclick={() => void pin(group.name, group.tag, release, older)}
										>
											{t(older ? 'companion.rollout_rollback' : 'companion.rollout_pin')}
										</Button>
									</div>
								{/if}
							</td>
						</tr>
					{/each}
				</tbody>
			</table>
		</div>
		<h3>{t('companion.rollout_devices')}</h3>
		<div class="rollout-actions">
			<SearchField label={t('companion.rollout_find_device')} bind:value={query} />
			<Select
				aria-label={t('companion.rollout_group')}
				options={[{ value: 'all', label: t('companion.rollout_all_groups') }, ...groupOptions]}
				bind:value={filter}
			/>
		</div>
		{#if devices.length}
			<div class="table-scroll">
				<table class="data-table">
					<thead
						><tr>
							<th scope="col">{t('companion.rollout_device')}</th>
							<th scope="col">{t('companion.versions_version')}</th>
							<th scope="col">{t('companion.rollout_seen')}</th>
							<th scope="col">{t('companion.rollout_results')}</th>
							<th scope="col">{t('companion.rollout_group')}</th>
						</tr></thead
					>
					<tbody>
						{#each devices as device (device.device_id)}
							<tr>
								<th scope="row">{device.device_id}</th>
								<td><Version version={device.version} empty={t('companion.version_unknown')} /></td>
								<td><Time value={device.seen_at} /></td>
								<td>{resultLabel(device.result)}</td>
								<td>
									<Select
										small
										options={groupOptions.map((option) => ({
											...option,
											disabled: !!option.value && !device.assignable
										}))}
										value={device.group}
										disabled={busy}
										aria-label={t('companion.rollout_group_for', { device: device.device_id })}
										onchange={async (event) => {
											const select = event.currentTarget;
											const group = select.value as UpdateGroup;
											if (!(await change({ action: 'assign', device_id: device.device_id, group })))
												select.value = device.group;
										}}
									/>
								</td>
							</tr>
						{/each}
					</tbody>
				</table>
			</div>
		{:else}
			<p class="text-muted">{t('companion.rollout_no_devices')}</p>
		{/if}
	{/if}
</details>

<style>
	.rollout {
		grid-column: 1 / -1;
	}
	summary {
		font-weight: var(--strong);
		cursor: pointer;
	}
	.table-scroll {
		overflow-x: auto;
	}
	table {
		width: 100%;
		border-collapse: collapse;
	}
	th,
	td {
		padding: var(--space-2) var(--space-3);
		border-block-end: 1px solid var(--border);
		text-align: start;
	}
	thead th {
		color: var(--text-muted);
	}
	h3 {
		margin: var(--space-4) 0 0;
	}
	.rollout-actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
	.rollout-actions :global(.form-select) {
		width: auto;
	}
</style>
