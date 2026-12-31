<!--
  Settings › Email, "Tickets by email": the mailboxes the server reads
  over IMAP to open tickets from mails (console/mailintake). Each row
  names the mailbox and its address and says whether the last read
  worked, with the mail server's words when it failed. Add mailbox and a
  click on a row open MailboxSheet (fields, Test connection, Read now,
  Delete, the log of its mails). The mails to the senders go out through
  the mail server above: without one the section says that none can go.
-->
<script lang="ts">
	import { listMailboxes, type Mailbox } from '#lib/api/mail-intake.ts';
	import { errorText } from '#lib/util/error-text.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import { onRefresh } from '#lib/shell/page.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Disclosure from '#lib/ui/Disclosure.svelte';
	import ListRow from '#lib/ui/ListRow.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import RowList from '#lib/ui/RowList.svelte';
	import States from '#lib/ui/States.svelte';
	import Status from '#lib/ui/Status.svelte';
	import Time from '#lib/ui/Time.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import { ICONS } from '#lib/util/icons.ts';
	import { mailboxState } from '../mail-intake.ts';
	import MailboxSheet from './MailboxSheet.svelte';

	/** A mail server is set up above: the mails to the senders can go out */
	let { smtpReady }: { smtpReady: boolean } = $props();

	let mailboxes = $state.raw<Mailbox[]>([]);
	let loaded = $state(false);
	let loadError = $state('');
	/** The mailbox open in the sheet: null for a new one, undefined while closed */
	let open = $state.raw<Mailbox | null | undefined>(undefined);

	async function load() {
		try {
			mailboxes = await listMailboxes();
			loadError = '';
			loaded = true;
		} catch (err) {
			loadError = errorText(err, t('errors.server_error'));
		}
	}

	$effect(() => {
		void load();
		return onRefresh(() => void load());
	});

	/** The sheet saved or deleted: the list follows, and a new mailbox stays open as the saved one */
	function changed(m: Mailbox | null) {
		void load();
		if (m) open = m;
	}
</script>

{#snippet sub(m: Mailbox)}
	{@const state = mailboxState(m)}
	<span class="mi-sub">
		<span class="mono">{m.address}</span>
		<span class="mi-state">
			{#if state === 'off'}
				<Status tone="neutral" label={t('mailintake.state_off')} />
			{:else if state === 'new'}
				<Status tone="waiting" label={t('mailintake.state_new')} />
			{:else if state === 'error'}
				<Status tone="danger" label={t('mailintake.state_error')} /><Time value={m.last_poll_at} />
			{:else}
				<Status tone="good" label={t('mailintake.state_ok')} /><Time value={m.last_poll_at} />
			{/if}
		</span>
		{#if m.enabled && m.last_error}<span class="mi-error">{m.last_error}</span>{/if}
	</span>
{/snippet}

<SettingsGroup id="email-mail-intake" title={t('mailintake.title')} description={t('mailintake.note')}>
	{#snippet actions()}
		<Button id="email-mail-intake-add" icon={ICONS.add} onclick={() => (open = null)}
			>{t('mailintake.add')}</Button
		>
	{/snippet}
	<!-- No setting rows here: the content takes the rows' side padding itself, so it lines up with the heading -->
	<div class="mi-body">
		{#if !smtpReady}
			<Notice tone="warning" message={t('mailintake.no_smtp')} />
		{/if}
		{#if loadError && !loaded}
			<States kind="error" message={loadError} onretry={() => void load()} />
		{:else if !loaded}
			<States kind="loading" />
		{:else if !mailboxes.length}
			<p class="hint">{t('mailintake.empty')}</p>
		{:else}
			<RowList label={t('mailintake.title')}>
				{#each mailboxes as m (m.id)}
					{#snippet rowSub()}{@render sub(m)}{/snippet}
					<ListRow title={m.name} sub={rowSub} onclick={() => (open = m)} />
				{/each}
			</RowList>
		{/if}
		<Disclosure title={t('mailintake.how_title')} level={3} class="mi-how">
			<ul class="mi-how-list">
				<li>{t('mailintake.how_read')}</li>
				<li>{t('mailintake.how_ticket')}</li>
				<li>{t('mailintake.how_mails')}</li>
				<li>{t('mailintake.how_left_alone')}</li>
			</ul>
		</Disclosure>
	</div>
</SettingsGroup>

{#if open !== undefined}
	<MailboxSheet
		mailbox={open}
		onclose={() => (open = undefined)}
		onchanged={changed}
		ondeleted={() => {
			open = undefined;
			void load();
		}}
	/>
{/if}

<style>
	.mi-body {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		min-width: 0;
		padding: var(--space-3) var(--row-pad-x) 0;
	}
	.hint {
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.mi-sub {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
		min-width: 0;
	}
	.mi-sub .mono {
		overflow-wrap: anywhere;
	}
	.mi-state {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-1) var(--space-2);
	}
	.mi-error {
		color: var(--danger);
		overflow-wrap: anywhere;
	}
	.mi-how-list {
		display: grid;
		gap: var(--space-2);
		margin: 0;
		padding-inline-start: var(--space-5);
		max-width: var(--measure);
	}
</style>
