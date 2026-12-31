<!--
  Settings › Integrations › Notification channels (part 2 of the outgoing
  integrations): Slack, Microsoft Teams, Discord, ntfy, Gotify and
  Pushover targets with their service, name, events in short, state and
  last deliveries. A row opens the sheet to change it (ChannelSheet); its
  menu sends a test (TestResultDialog), opens the delivery log
  (DeliveriesSheet, the webhooks' own), switches it on or off and deletes
  it. Switching and Delete act at once; the sheet saves with its own
  button.

  A list of records, not settings: the settings search skips its fields
  (data-search-skip) and jumps to the section and its Add button.
-->
<script lang="ts">
	import {
		deleteTarget,
		testTarget,
		updateTarget,
		type Delivery,
		type Target
	} from '#lib/api/integrations.ts';
	import { t, tf, tn } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import MenuButton from '#lib/ui/MenuButton.svelte';
	import MenuItem from '#lib/ui/MenuItem.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Time from '#lib/ui/Time.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import ChannelSheet from './ChannelSheet.svelte';
	import { CHANNEL_KINDS, eventsShort, serviceName } from './channels.ts';
	import DeliveriesSheet from './DeliveriesSheet.svelte';
	import TestResultDialog from './TestResultDialog.svelte';
	import type { IntegrationTargets } from './targets.svelte.ts';
	import { stateTone, targetState } from './webhooks.ts';
	import { eventLabel, stateHelp, stateLabel } from './words.ts';
	import { errorText } from '#lib/util/error-text.ts';

	let { targets }: { targets: IntegrationTargets } = $props();

	const channels = $derived(targets.ofKind(...CHANNEL_KINDS));
	const errText = (err: unknown) => errorText(err, t('errors.server_error'));

	/** The sheet: a channel to change, or null for a new one */
	let editing = $state<{ target: Target | null } | null>(null);
	let logOf = $state<Target | null>(null);
	let tested = $state<{ target: Target; delivery: Delivery } | null>(null);
	let testing = $state('');
	let menuFor = $state<string | null>(null);

	function saved(target: Target) {
		const fresh = !editing?.target;
		targets.put(target);
		editing = null;
		toast.success(
			fresh
				? tf('channels.ui.added', 'Channel {name} added.', { name: target.name })
				: tf('channels.ui.saved', 'Channel {name} saved.', { name: target.name })
		);
	}

	async function setEnabled(x: Target, on: boolean) {
		try {
			targets.put(await updateTarget(x.id, { enabled: on }));
			toast.success(
				on
					? tf('channels.ui.switched_on', 'Channel {name} switched on.', { name: x.name })
					: tf('channels.ui.switched_off', 'Channel {name} switched off.', { name: x.name })
			);
		} catch (err) {
			toast.error(errText(err));
		}
	}

	async function remove(x: Target) {
		const ok = await confirm({
			title: tf('channels.ui.delete_title', 'Delete channel {name}?', { name: x.name }),
			message: tf(
				'channels.ui.delete_message',
				'The server stops posting to {service}. Messages still waiting are cancelled; the log stays for 30 days.',
				{ service: serviceName(x.kind) }
			),
			confirmLabel: tf('webhooks.delete', 'Delete'),
			confirmIcon: ICONS.delete,
			danger: true
		});
		if (!ok) return;
		try {
			await deleteTarget(x.id);
			targets.drop(x.id);
			toast.success(tf('channels.ui.deleted', 'Channel {name} deleted.', { name: x.name }));
		} catch (err) {
			toast.error(errText(err));
		}
	}

	async function test(x: Target) {
		if (testing) return;
		testing = x.id;
		try {
			tested = { target: x, delivery: await testTarget(x.id) };
		} catch (err) {
			toast.error(errText(err));
		} finally {
			testing = '';
		}
	}

	const more = (n: number) => tn('channels.ui.events_more_one', 'channels.ui.events_more_many', n);

	const columns = $derived<Column<Target>[]>([
		{ id: 'name', label: tf('channels.ui.name', 'Name'), cell: nameCell, primary: true, class: 'col-name' },
		{ id: 'events', label: tf('webhooks.events', 'Events'), cell: eventsCell },
		{ id: 'state', label: tf('webhooks.state', 'Status'), cell: stateCell },
		{ id: 'success', label: tf('webhooks.last_success', 'Last success'), cell: successCell },
		{ id: 'failure', label: tf('webhooks.last_failure', 'Last failure'), cell: failureCell },
		{ id: 'actions', label: t('common.actions'), labelHidden: true, cell: actionsCell, align: 'actions' }
	]);
</script>

{#snippet nameCell(x: Target)}<span class="cell-stack"
		><span class="channel-name">{x.name}</span><span class="cell-sub" data-testid="channel-service"
			>{serviceName(x.kind)}</span
		></span
	>{/snippet}

{#snippet eventsCell(x: Target)}<span class="channel-events" title={x.events.map(eventLabel).join('\n')}
		>{x.events.length
			? eventsShort(x.events, eventLabel, more)
			: tf('channels.ui.events_none', 'Only what alert rules and workflow steps send to it')}</span
	>{/snippet}

{#snippet stateCell(x: Target)}{@const s = targetState(x)}<Status
		tone={stateTone(s)}
		label={stateLabel(s)}
		title={stateHelp(s)}
	/>{/snippet}

{#snippet successCell(x: Target)}<Time
		value={x.last_success_at}
		empty={tf('webhooks.never', 'Never')}
	/>{/snippet}

{#snippet failureCell(x: Target)}<Time
		value={x.last_failure_at}
		empty={tf('webhooks.never', 'Never')}
	/>{/snippet}

{#snippet actionsCell(x: Target)}<MenuButton
		kebab
		label={tf('webhooks.actions_for', 'Actions for {name}', { name: x.name })}
		bind:open={() => menuFor === x.id, (o) => (menuFor = o ? x.id : menuFor === x.id ? null : menuFor)}
	>
		<MenuItem class="act-test" icon={ICONS.send} disabled={!!testing} onselect={() => void test(x)}
			>{tf('webhooks.test', 'Send a test')}</MenuItem
		>
		<MenuItem class="act-log" icon={ICONS.history} onselect={() => (logOf = x)}
			>{tf('webhooks.deliveries', 'Delivery log')}</MenuItem
		>
		<MenuItem class="act-edit" icon={ICONS.edit} onselect={() => (editing = { target: x })}
			>{tf('webhooks.edit', 'Change')}</MenuItem
		>
		{#if x.enabled}
			<MenuItem class="act-off" icon={ICONS.disable} onselect={() => void setEnabled(x, false)}
				>{tf('webhooks.switch_off', 'Switch off')}</MenuItem
			>
		{:else}
			<MenuItem class="act-on" icon={ICONS.enable} onselect={() => void setEnabled(x, true)}
				>{tf('webhooks.switch_on', 'Switch on')}</MenuItem
			>
		{/if}
		<MenuItem class="act-delete" icon={ICONS.delete} danger onselect={() => void remove(x)}
			>{tf('webhooks.delete', 'Delete')}</MenuItem
		>
	</MenuButton>{/snippet}

<SettingsGroup
	id="channels-section"
	title={tf('channels.ui.title', 'Notification channels')}
	description={tf(
		'channels.ui.description',
		'Short messages about alerts, help requests and other events in Slack, Microsoft Teams, Discord, ntfy, Gotify or Pushover.'
	)}
	consequence={tf('webhooks.effect', 'Changes apply to the next event.')}
>
	{#snippet actions()}
		<Button size="sm" icon={ICONS.add} id="channels-add" onclick={() => (editing = { target: null })}
			>{tf('channels.ui.add_short', 'Add channel')}</Button
		>
	{/snippet}
	<div class="group-body" data-search-skip>
		{#if !channels.length}
			<p class="state">
				{tf(
					'channels.ui.none',
					'No channels yet. Add one to get alerts and help requests where your team already reads.'
				)}
			</p>
		{:else}
			<div class="channels-table">
				<Table
					rows={channels}
					{columns}
					key={(x) => x.id}
					label={tf('channels.ui.title', 'Notification channels')}
					onrowclick={(x) => (editing = { target: x })}
				/>
			</div>
		{/if}
	</div>
</SettingsGroup>

{#if editing}
	<ChannelSheet
		target={editing.target}
		events={targets.events}
		orgs={targets.orgs}
		groups={targets.groups}
		scopeErrors={targets.scopeErrors}
		onscopesretry={() => void targets.loadScopes()}
		onclose={() => (editing = null)}
		onsaved={saved}
	/>
{/if}

{#if logOf}
	<DeliveriesSheet target={logOf} destination={serviceName(logOf.kind)} onclose={() => (logOf = null)} />
{/if}

{#if tested}
	<TestResultDialog
		name={tested.target.name}
		delivery={tested.delivery}
		onclose={() => (tested = null)}
		onlog={() => {
			const x = tested?.target ?? null;
			tested = null;
			logOf = x;
		}}
	/>
{/if}

<style>
	.group-body {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		padding: var(--space-3) var(--row-pad-x);
		min-width: 0;
	}
	.state {
		margin: 0;
		color: var(--text-muted);
	}
	.cell-stack {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}
	.channel-name {
		font-weight: var(--strong);
	}
	.cell-sub {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.channels-table :global(td.col-name),
	.channels-table :global(th.col-name) {
		min-width: 18ch;
	}
	.channels-table :global(.time) {
		white-space: nowrap;
	}
</style>
