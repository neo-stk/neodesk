<!--
  Settings › Integrations › Webhooks (part 1 of the outgoing integrations):
  the webhooks with their address, events, state and last deliveries. A
  row opens the sheet to change it (WebhookSheet); its menu sends a test,
  opens the delivery log (DeliveriesSheet), makes a new signing secret,
  switches it on or off and deletes it. The signing secret shows once,
  after Add and after New secret (SecretShownDialog). Switching on and off,
  New secret and Delete act at once; the sheet saves with its own button.

  A list of records, not settings: the settings search skips its fields
  (data-search-skip) and jumps to the section and its Add button.
-->
<script lang="ts">
	import {
		deleteTarget,
		rotateSecret,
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
	import DeliveriesSheet from './DeliveriesSheet.svelte';
	import SecretShownDialog from './SecretShownDialog.svelte';
	import TestResultDialog from './TestResultDialog.svelte';
	import WebhookSheet from './WebhookSheet.svelte';
	import type { IntegrationTargets } from './targets.svelte.ts';
	import { KIND_WEBHOOK, stateTone, targetState, urlHost } from './webhooks.ts';
	import { stateHelp, stateLabel } from './words.ts';
	import { errorText } from '#lib/util/error-text.ts';

	let { targets }: { targets: IntegrationTargets } = $props();

	const hooks = $derived(targets.ofKind(KIND_WEBHOOK));
	const errText = (err: unknown) => errorText(err, t('errors.server_error'));

	/** The sheet: a webhook to change, or null for a new one */
	let editing = $state<{ target: Target | null } | null>(null);
	let logOf = $state<Target | null>(null);
	let secret = $state<{ name: string; value: string; fresh: boolean } | null>(null);
	let tested = $state<{ target: Target; delivery: Delivery } | null>(null);
	let testing = $state('');
	let menuFor = $state<string | null>(null);

	function saved(target: Target, newSecret: string) {
		const fresh = !editing?.target;
		targets.put(target);
		editing = null;
		toast.success(
			fresh
				? tf('webhooks.added', 'Webhook {name} added.', { name: target.name })
				: tf('webhooks.saved', 'Webhook {name} saved.', { name: target.name })
		);
		if (newSecret) secret = { name: target.name, value: newSecret, fresh: true };
	}

	async function setEnabled(x: Target, on: boolean) {
		try {
			targets.put(await updateTarget(x.id, { enabled: on }));
			toast.success(
				on
					? tf('webhooks.switched_on', 'Webhook {name} switched on.', { name: x.name })
					: tf('webhooks.switched_off', 'Webhook {name} switched off.', { name: x.name })
			);
		} catch (err) {
			toast.error(errText(err));
		}
	}

	async function remove(x: Target) {
		const ok = await confirm({
			title: tf('webhooks.delete_title', 'Delete webhook {name}?', { name: x.name }),
			message: tf(
				'webhooks.delete_message',
				'The server stops sending events to {host}. Deliveries still waiting are cancelled; the log stays for 30 days.',
				{ host: urlHost(x.url) }
			),
			confirmLabel: tf('webhooks.delete', 'Delete'),
			confirmIcon: ICONS.delete,
			danger: true
		});
		if (!ok) return;
		try {
			await deleteTarget(x.id);
			targets.drop(x.id);
			toast.success(tf('webhooks.deleted', 'Webhook {name} deleted.', { name: x.name }));
		} catch (err) {
			toast.error(errText(err));
		}
	}

	async function rotate(x: Target) {
		const ok = await confirm({
			title: tf('webhooks.rotate_title', 'Make a new signing secret for {name}?', { name: x.name }),
			message: tf(
				'webhooks.rotate_message',
				'The old secret stops working at once. Deliveries from now on are signed with the new one, so give it to the receiving system right away.'
			),
			confirmLabel: tf('webhooks.rotate', 'New secret'),
			confirmIcon: ICONS.password
		});
		if (!ok) return;
		try {
			secret = { name: x.name, value: await rotateSecret(x.id), fresh: false };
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

	const eventCount = (n: number) => tn('webhooks.event_count_one', 'webhooks.event_count_many', n);

	const columns = $derived<Column<Target>[]>([
		{ id: 'name', label: tf('webhooks.name', 'Name'), cell: nameCell, primary: true, class: 'col-name' },
		{ id: 'events', label: tf('webhooks.events', 'Events'), cell: eventsCell },
		{ id: 'state', label: tf('webhooks.state', 'Status'), cell: stateCell },
		{ id: 'success', label: tf('webhooks.last_success', 'Last success'), cell: successCell },
		{ id: 'failure', label: tf('webhooks.last_failure', 'Last failure'), cell: failureCell },
		{ id: 'actions', label: t('common.actions'), labelHidden: true, cell: actionsCell, align: 'actions' }
	]);
</script>

{#snippet nameCell(x: Target)}<span class="cell-stack"
		><span class="hook-name">{x.name}</span><span class="cell-sub mono">{urlHost(x.url)}</span></span
	>{/snippet}

{#snippet eventsCell(x: Target)}<span title={x.events.join('\n')}>{eventCount(x.events.length)}</span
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
		<MenuItem class="act-edit" icon={ICONS.edit} onselect={() => (editing = { target: x })}
			>{tf('webhooks.edit', 'Change')}</MenuItem
		>
		<MenuItem class="act-test" icon={ICONS.send} disabled={!!testing} onselect={() => void test(x)}
			>{tf('webhooks.test', 'Send a test')}</MenuItem
		>
		<MenuItem class="act-log" icon={ICONS.history} onselect={() => (logOf = x)}
			>{tf('webhooks.deliveries', 'Delivery log')}</MenuItem
		>
		<MenuItem class="act-rotate" icon={ICONS.password} onselect={() => void rotate(x)}
			>{tf('webhooks.rotate', 'New secret')}</MenuItem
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
	id="webhooks-section"
	title={tf('webhooks.title', 'Webhooks')}
	description={tf(
		'webhooks.description',
		'The server sends the events you pick to an address of yours, as a signed JSON POST. Failed deliveries are tried again for up to a day.'
	)}
	consequence={tf('webhooks.effect', 'Changes apply to the next event.')}
>
	{#snippet actions()}
		<Button size="sm" icon={ICONS.add} id="webhooks-add" onclick={() => (editing = { target: null })}
			>{tf('webhooks.add', 'Add webhook')}</Button
		>
	{/snippet}
	<div class="group-body" data-search-skip>
		{#if !hooks.length}
			<p class="state">
				{tf(
					'webhooks.none',
					'No webhooks yet. Add one to send events to a chat bot, a script or another system.'
				)}
			</p>
		{:else}
			<div class="webhooks-table">
				<Table
					rows={hooks}
					{columns}
					key={(x) => x.id}
					label={tf('webhooks.title', 'Webhooks')}
					onrowclick={(x) => (editing = { target: x })}
				/>
			</div>
		{/if}
	</div>
</SettingsGroup>

{#if editing}
	<WebhookSheet
		target={editing.target}
		events={targets.events}
		orgs={targets.orgs}
		groups={targets.groups}
		scopeErrors={targets.scopeErrors}
		onscopesretry={() => void targets.loadScopes()}
		onclose={() => (editing = null)}
		onsaved={saved}
		onrotate={editing.target ? () => editing?.target && void rotate(editing.target) : undefined}
	/>
{/if}

{#if logOf}
	<DeliveriesSheet target={logOf} destination={urlHost(logOf.url)} onclose={() => (logOf = null)} />
{/if}

{#if secret}
	<SecretShownDialog
		name={secret.name}
		secret={secret.value}
		fresh={secret.fresh}
		onclose={() => (secret = null)}
	/>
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
	.hook-name {
		font-weight: var(--strong);
	}
	.cell-sub {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.webhooks-table :global(td.col-name),
	.webhooks-table :global(th.col-name) {
		min-width: 18ch;
	}
	.webhooks-table :global(.time) {
		white-space: nowrap;
	}
</style>
