<!--
  Settings › Integrations › Ticket sync (server.config): two-way sync
  connections with external ticket systems such as Zammad. A row opens
  TicketSyncSheet; its menu tests the connection, runs a manual poll,
  opens the activity/delivery log, rotates the webhook secret, switches
  it on or off, and deletes it. A fresh webhook signing secret is shown
  once after Add and after rotating.
-->
<script lang="ts">
	import {
		deleteTicketSyncConnection,
		listTicketSyncConnections,
		rotateTicketSyncSecret,
		runTicketSync,
		testTicketSyncConnection,
		updateTicketSyncConnection,
		type TicketSyncConnection
	} from '#lib/api/ticket-sync.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import MenuButton from '#lib/ui/MenuButton.svelte';
	import MenuItem from '#lib/ui/MenuItem.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Time from '#lib/ui/Time.svelte';
	import ValueField from '#lib/ui/ValueField.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import type { ScopeChoice, ScopeErrors } from '../ScopeFields.svelte';
	import { urlHost } from '../webhooks.ts';
	import TicketSyncLogSheet from './TicketSyncLogSheet.svelte';
	import TicketSyncSheet from './TicketSyncSheet.svelte';
	import { connectionState, connectionTone, type ConnectionState } from './model.ts';

	let {
		orgs,
		groups,
		scopeErrors,
		onscopesretry
	}: {
		orgs: readonly ScopeChoice[];
		groups: readonly ScopeChoice[];
		scopeErrors: ScopeErrors;
		onscopesretry: () => void;
	} = $props();

	let connections = $state.raw<TicketSyncConnection[] | null>(null);
	let loadError = $state('');
	let editing = $state<{ conn: TicketSyncConnection | null } | null>(null);
	let logOf = $state<TicketSyncConnection | null>(null);
	let secret = $state<{ name: string; value: string } | null>(null);
	let menuFor = $state<string | null>(null);
	let busyID = $state('');

	const errText = (err: unknown) =>
		err instanceof Error && err.message ? err.message : t('errors.server_error');

	async function load() {
		try {
			connections = await listTicketSyncConnections();
			loadError = '';
		} catch (err) {
			loadError = errText(err);
		}
	}

	$effect(() => {
		void load();
	});

	const off = $derived(
		(connections ?? []).filter((c) => {
			const s = connectionState(c);
			return s === 'gone' || s === 'failures';
		})
	);

	function put(conn: TicketSyncConnection) {
		const list = connections ?? [];
		const idx = list.findIndex((x) => x.id === conn.id);
		connections = idx < 0 ? [...list, conn] : list.map((x, i) => (i === idx ? conn : x));
	}

	function drop(id: string) {
		connections = (connections ?? []).filter((x) => x.id !== id);
	}

	function stateLabel(s: ConnectionState): string {
		if (s === 'on') return t('ticketsync.state_on');
		if (s === 'off') return t('ticketsync.state_off');
		if (s === 'error') return t('ticketsync.state_error');
		if (s === 'gone') return t('ticketsync.state_gone');
		return t('ticketsync.state_failures');
	}

	function kindLabel(kind: string): string {
		return kind === 'zammad' ? 'Zammad' : kind;
	}

	function onsaved(conn: TicketSyncConnection, freshSecret: string) {
		const fresh = !editing?.conn;
		put(conn);
		editing = { conn };
		toast.success(fresh ? t('ticketsync.added') : t('ticketsync.saved'));
		if (freshSecret) {
			editing = null;
			secret = { name: conn.name, value: freshSecret };
		}
	}

	async function setEnabled(c: TicketSyncConnection, on: boolean) {
		try {
			put(await updateTicketSyncConnection(c.id, { enabled: on }));
			toast.success(
				on ? t('ticketsync.switched_on', { name: c.name }) : t('ticketsync.switched_off', { name: c.name })
			);
		} catch (err) {
			toast.error(errText(err));
		}
	}

	async function runTest(c: TicketSyncConnection) {
		if (busyID) return;
		busyID = c.id;
		try {
			const res = await testTicketSyncConnection(c.id);
			if (res.ok) {
				const msg = res.warning
					? `${t('ticketsync.test_ok', { user: res.user || kindLabel(c.kind) })} ${res.warning}`
					: t('ticketsync.test_ok', { user: res.user || kindLabel(c.kind) });
				toast.success(msg);
			} else {
				toast.error(res.error || t('ticketsync.test_failed'));
			}
		} catch (err) {
			toast.error(errText(err));
		} finally {
			busyID = '';
		}
	}

	async function runPoll(c: TicketSyncConnection) {
		if (busyID) return;
		busyID = c.id;
		try {
			const res = await runTicketSync(c.id);
			if (res.ok) {
				const r = res.result;
				toast.success(
					t('ticketsync.run_done', {
						imported: r.imported,
						updated: r.updated,
						comments: r.comments,
						files: r.files,
						skipped: r.skipped,
						failed: r.failed
					})
				);
			} else {
				toast.error(res.error || t('ticketsync.run_failed'));
			}
			await load();
		} catch (err) {
			toast.error(errText(err));
		} finally {
			busyID = '';
		}
	}

	async function rotate(c: TicketSyncConnection) {
		const ok = await confirm({
			title: t('ticketsync.rotate_title', { name: c.name }),
			message: t('ticketsync.rotate_message'),
			confirmLabel: t('ticketsync.action_rotate'),
			confirmIcon: ICONS.password
		});
		if (!ok) return;
		try {
			const value = await rotateTicketSyncSecret(c.id);
			secret = { name: c.name, value };
		} catch (err) {
			toast.error(errText(err));
		}
	}

	async function remove(c: TicketSyncConnection) {
		const ok = await confirm({
			title: t('ticketsync.delete_title', { name: c.name }),
			message: t('ticketsync.delete_message', { host: urlHost(c.url) }),
			confirmLabel: t('actions.delete'),
			confirmIcon: ICONS.delete,
			danger: true
		});
		if (!ok) return;
		try {
			await deleteTicketSyncConnection(c.id);
			drop(c.id);
			if (editing?.conn?.id === c.id) editing = null;
			toast.success(t('ticketsync.deleted'));
		} catch (err) {
			toast.error(errText(err));
		}
	}

	const columns = $derived<Column<TicketSyncConnection>[]>([
		{ id: 'name', label: tf('webhooks.name', 'Name'), cell: nameCell, primary: true, class: 'col-name' },
		{ id: 'system', label: t('ticketsync.col_system'), cell: systemCell },
		{ id: 'state', label: tf('webhooks.state', 'Status'), cell: stateCell },
		{ id: 'last_sync', label: t('ticketsync.col_last_sync'), cell: lastSyncCell },
		{ id: 'actions', label: t('common.actions'), labelHidden: true, cell: actionsCell, align: 'actions' }
	]);
</script>

{#snippet nameCell(c: TicketSyncConnection)}<span class="cell-stack"
		><span class="conn-name">{c.name}</span><span class="cell-sub mono">{urlHost(c.url)}</span></span
	>{/snippet}

{#snippet systemCell(c: TicketSyncConnection)}{kindLabel(c.kind)}{/snippet}

{#snippet stateCell(c: TicketSyncConnection)}{@const s = connectionState(c)}<span class="cell-stack"
		><Status tone={connectionTone(s)} label={stateLabel(s)} />{#if s !== 'on' && c.last_error}<span
				class="cell-sub">{c.last_error}</span
			>{/if}</span
	>{/snippet}

{#snippet lastSyncCell(c: TicketSyncConnection)}<Time
		value={c.last_ok_at || c.last_sync_at || c.last_poll_at}
		empty={tf('webhooks.never', 'Never')}
	/>{/snippet}

{#snippet actionsCell(c: TicketSyncConnection)}<MenuButton
		kebab
		label={t('ticketsync.actions_for', { name: c.name })}
		bind:open={() => menuFor === c.id, (o) => (menuFor = o ? c.id : menuFor === c.id ? null : menuFor)}
	>
		<MenuItem icon={ICONS.edit} onselect={() => (editing = { conn: c })}
			>{tf('webhooks.edit', 'Change')}</MenuItem
		>
		<MenuItem icon={ICONS.send} disabled={!!busyID} onselect={() => void runTest(c)}
			>{t('ticketsync.action_test')}</MenuItem
		>
		<MenuItem icon={ICONS.refresh} disabled={!!busyID} onselect={() => void runPoll(c)}
			>{t('ticketsync.action_run')}</MenuItem
		>
		<MenuItem icon={ICONS.history} onselect={() => (logOf = c)}>{t('ticketsync.action_log')}</MenuItem>
		<MenuItem icon={ICONS.password} onselect={() => void rotate(c)}>{t('ticketsync.action_rotate')}</MenuItem>
		{#if c.enabled}
			<MenuItem icon={ICONS.disable} onselect={() => void setEnabled(c, false)}
				>{tf('webhooks.switch_off', 'Switch off')}</MenuItem
			>
		{:else}
			<MenuItem icon={ICONS.enable} onselect={() => void setEnabled(c, true)}
				>{tf('webhooks.switch_on', 'Switch on')}</MenuItem
			>
		{/if}
		<MenuItem icon={ICONS.delete} danger onselect={() => void remove(c)}>{t('actions.delete')}</MenuItem>
	</MenuButton>{/snippet}

<SettingsGroup
	id="ticketsync-section"
	title={t('ticketsync.title')}
	description={t('ticketsync.description')}
>
	{#snippet actions()}
		<Button size="sm" icon={ICONS.add} id="ticketsync-add" onclick={() => (editing = { conn: null })}
			>{t('ticketsync.add')}</Button
		>
	{/snippet}
	<div class="group-body" data-search-skip>
		{#if off.length}
			<Notice tone="danger" title={t('ticketsync.off_title')}>
				<ul class="off-list">
					{#each off as c (c.id)}
						<li>
							{connectionState(c) === 'gone'
								? t('ticketsync.off_gone', { name: c.name })
								: t('ticketsync.off_failures', { name: c.name })}
						</li>
					{/each}
				</ul>
			</Notice>
		{/if}
		{#if loadError && !connections}
			<States kind="error" message={loadError} onretry={() => void load()} />
		{:else if !connections}
			<States kind="loading" />
		{:else if !connections.length}
			<p class="state">{t('ticketsync.none')}</p>
		{:else}
			<div class="ticketsync-table">
				<Table
					rows={connections}
					{columns}
					key={(c) => c.id}
					label={t('ticketsync.title')}
					onrowclick={(c) => (editing = { conn: c })}
				/>
			</div>
		{/if}
	</div>
</SettingsGroup>

{#if editing}
	<TicketSyncSheet
		connection={editing.conn}
		{orgs}
		{groups}
		{scopeErrors}
		{onscopesretry}
		onclose={() => (editing = null)}
		{onsaved}
		onrotate={editing.conn ? () => editing?.conn && void rotate(editing.conn) : undefined}
		onlog={editing.conn
			? () => {
					const target = editing?.conn ?? null;
					editing = null;
					logOf = target;
				}
			: undefined}
		ondelete={editing.conn ? () => editing?.conn && void remove(editing.conn) : undefined}
		onchanged={put}
	/>
{/if}

{#if logOf}
	<TicketSyncLogSheet connection={logOf} onclose={() => (logOf = null)} />
{/if}

{#if secret}
	<Dialog title={t('ticketsync.secret_title')} size="large" onclose={() => (secret = null)}>
		<Notice tone="warning" message={t('ticketsync.secret_fresh')} />
		<dl class="facts shown">
			<dt>{secret.name}</dt>
			<dd><ValueField value={secret.value} label={t('ticketsync.secret_title')} /></dd>
		</dl>
		{#snippet footer()}
			<Button variant="primary" onclick={() => (secret = null)}>{t('common.close')}</Button>
		{/snippet}
	</Dialog>
{/if}

<style>
	.group-body {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		padding: var(--space-3) var(--row-pad-x);
		min-width: 0;
	}
	.off-list {
		margin: 0;
		padding-left: var(--space-5);
		display: grid;
		gap: var(--space-1);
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
	.conn-name {
		font-weight: var(--strong);
	}
	.cell-sub {
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.ticketsync-table :global(td.col-name),
	.ticketsync-table :global(th.col-name) {
		min-width: 18ch;
	}
	.ticketsync-table :global(.time) {
		white-space: nowrap;
	}
	.shown {
		grid-template-columns: minmax(0, 1fr);
		margin-top: var(--space-4);
	}
	.shown > dt {
		min-height: 0;
		padding-bottom: 0;
		border-bottom: 0;
	}
	.shown > dd {
		padding-top: var(--space-1);
	}
</style>
