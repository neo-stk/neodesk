<!--
  Address books (/address-books): the shared address books the apps show
  next to each account's own one. The list of the books the account owns
  or is a member of (every book for the server-level roles), and the open
  book below it (?book=<guid>): its details and its members, each with a
  rule (read only, read and write, full control).

  Reading needs device.view, making a book device.edit. The server decides
  who may change a book (the answer's manage and remove): the owner and
  full-control members rename it and change its members, the owner
  deletes it. The devices in a book are added and changed in the apps.
-->
<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { replaceState } from '$app/navigation';
	import { page } from '$app/state';
	import {
		deleteBook,
		listBookAccounts,
		listBooks,
		saveMembers,
		type BookAccount,
		type BookList,
		type BookMember,
		type SharedBook
	} from '#lib/api/address-books.ts';
	import { formatNumber } from '#lib/i18n/format.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import NoAccess from '#lib/shell/NoAccess.svelte';
	import { can, canWrite } from '#lib/state/session.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Facts, { type Fact } from '#lib/ui/Facts.svelte';
	import Select from '#lib/ui/Select.svelte';
	import States from '#lib/ui/States.svelte';
	import Table from '#lib/ui/Table.svelte';
	import Time from '#lib/ui/Time.svelte';
	import { confirm } from '#lib/ui/dialogs.svelte.ts';
	import type { Column } from '#lib/ui/table.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import { ICONS } from '#lib/util/icons.ts';
	import BookDialog from './BookDialog.svelte';
	import { ruleKey, ruleOptions, sortMembers } from '#lib/devices/address-books.ts';

	const allowed = $derived(can('device.view'));
	/* Sign-ins that only look (impersonation, read-only sections) change nothing */
	const writes = $derived(canWrite('device.view'));

	/* ── Data ── */

	let data = $state.raw<BookList | null>(null);
	let error = $state<string | null>(null);
	let accounts = $state.raw<BookAccount[]>([]);
	let accountsError = $state('');

	async function load() {
		try {
			data = await listBooks();
			error = null;
		} catch (err) {
			error = err instanceof Error && err.message ? err.message : t('address_books.load_failed');
		}
	}

	async function loadAccounts() {
		try {
			accounts = await listBookAccounts();
			accountsError = '';
		} catch (err) {
			accountsError = err instanceof Error && err.message ? err.message : t('address_books.load_failed');
		}
	}

	$effect(() => {
		if (!allowed) return;
		untrack(() => {
			void load();
			void loadAccounts();
		});
	});

	/* ── The open book ── */

	let wanted = $state<string | null>(page.url.searchParams.get('book'));
	const books = $derived(data?.books ?? []);
	const book = $derived(books.find((b) => b.guid === wanted) ?? null);
	const manages = $derived(!!book && book.manage && writes);
	let detailHeading = $state<HTMLElement | null>(null);

	async function show(b: SharedBook) {
		wanted = b.guid;
		const url = new URL(location.href);
		url.searchParams.set('book', b.guid);
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- this page's own URL with ?book=
		replaceState(url, page.state);
		await tick();
		detailHeading?.focus();
	}

	/* ── Changes ── */

	let dialog = $state<{ book: SharedBook | null } | null>(null);
	let busy = $state(false);
	const message = (err: unknown) => (err instanceof Error ? err.message : String(err));

	function replaced(saved: SharedBook) {
		if (!data) return;
		data = { ...data, books: data.books.map((b) => (b.guid === saved.guid ? saved : b)) };
	}

	async function setMembers(b: SharedBook, members: { id: number; rule: number }[]) {
		busy = true;
		try {
			replaced(await saveMembers(b.guid, members));
			toast.success(t('address_books.members_saved', { name: b.name }));
		} catch (err) {
			toast.error(t('address_books.members_failed', { error: message(err) }));
			await load();
		} finally {
			busy = false;
		}
	}

	const asList = (members: BookMember[]) => members.map((m) => ({ id: m.id, rule: m.rule }));

	function changeRule(b: SharedBook, m: BookMember, rule: string) {
		void setMembers(
			b,
			b.members.map((x) => ({ id: x.id, rule: x.id === m.id ? Number(rule) : x.rule }))
		);
	}

	async function removeMember(b: SharedBook, m: BookMember) {
		const ok = await confirm({
			title: t('address_books.remove_member_title', { name: m.username }),
			message: t('address_books.remove_member_message', { book: b.name }),
			confirmLabel: t('address_books.remove_member'),
			danger: true
		});
		if (!ok) return;
		await setMembers(b, asList(b.members.filter((x) => x.id !== m.id)));
	}

	let newMember = $state('');
	let newRule = $state('1');
	/* The accounts that can still join the open book */
	const joinable = $derived(
		book ? accounts.filter((a) => a.id !== book.owner?.id && !book.members.some((m) => m.id === a.id)) : []
	);
	const joinOptions = $derived([
		{ value: '', label: t('address_books.pick_account') },
		...joinable.map((a) => ({ value: String(a.id), label: a.username }))
	]);

	async function addMember(b: SharedBook) {
		const id = Number(newMember);
		if (!id) return;
		await setMembers(b, [...asList(b.members), { id, rule: Number(newRule) }]);
		newMember = '';
	}

	async function remove(b: SharedBook) {
		const ok = await confirm({
			title: t('address_books.delete_title', { name: b.name }),
			message: t('address_books.delete_message'),
			confirmLabel: t('address_books.delete'),
			confirmIcon: ICONS.delete,
			danger: true
		});
		if (!ok) return;
		try {
			await deleteBook(b.guid);
			toast.success(t('address_books.book_deleted', { name: b.name }));
			wanted = null;
		} catch (err) {
			toast.error(t('address_books.delete_failed', { error: message(err) }));
		}
		await load();
	}

	/* ── Tables and facts ── */

	const columns = $derived<Column<SharedBook>[]>([
		{
			id: 'name',
			label: t('address_books.col_book'),
			cell: nameCell,
			primary: true,
			sortValue: (b) => b.name.toLowerCase()
		},
		{
			id: 'owner',
			label: t('address_books.col_owner'),
			cell: ownerCell,
			sortValue: (b) => b.owner?.username ?? ''
		},
		{
			id: 'entries',
			label: t('address_books.col_entries'),
			cell: entriesCell,
			align: 'num',
			sortValue: (b) => b.entries
		},
		{
			id: 'members',
			label: t('address_books.col_members'),
			cell: membersCountCell,
			align: 'num',
			sortValue: (b) => b.members.length
		},
		{ id: 'access', label: t('address_books.col_access'), cell: accessCell, sortValue: (b) => b.rule }
	]);

	const members = $derived(book ? sortMembers(book.members) : []);
	const memberColumns = $derived<Column<BookMember>[]>([
		{ id: 'account', label: t('address_books.col_account'), cell: accountCell, primary: true },
		{ id: 'rule', label: t('address_books.col_rule'), cell: ruleCell },
		...(manages
			? [
					{
						id: 'actions',
						label: t('address_books.col_actions'),
						labelHidden: true,
						cell: memberActionsCell,
						align: 'actions' as const
					}
				]
			: [])
	]);

	const facts = $derived<Fact[]>(
		book
			? [
					{
						label: t('address_books.owner'),
						value: book.owner?.username,
						empty: t('address_books.no_owner')
					},
					{ label: t('address_books.note'), value: book.note, empty: t('address_books.no_note') },
					{ label: t('address_books.col_entries'), value: formatNumber(book.entries) },
					{ label: t('address_books.col_access'), value: t(ruleKey(book.rule)) },
					{
						label: t('address_books.self_join'),
						value: book.self_join ? t('common.yes') : t('common.no')
					},
					{ label: t('address_books.created'), value: createdValue }
				]
			: []
	);
</script>

{#snippet nameCell(b: SharedBook)}
	<span class="strong">{b.name}</span>{#if b.note}<span class="cell-sub">{b.note}</span>{/if}
{/snippet}
{#snippet ownerCell(b: SharedBook)}
	{#if b.owner}{b.owner.username}{:else}<span class="muted">{t('address_books.no_owner')}</span>{/if}
{/snippet}
{#snippet entriesCell(b: SharedBook)}{formatNumber(b.entries)}{/snippet}
{#snippet membersCountCell(b: SharedBook)}{formatNumber(b.members.length)}{/snippet}
{#snippet accessCell(b: SharedBook)}{t(ruleKey(b.rule))}{/snippet}
{#snippet createdValue()}{#if book}<Time value={book.created_at} relative={false} />{/if}{/snippet}

{#snippet accountCell(m: BookMember)}<span class="strong">{m.username}</span>{/snippet}
{#snippet ruleCell(m: BookMember)}
	{#if manages && book}
		{@const b = book}
		<Select
			small
			width="medium"
			aria-label={t('address_books.rule_of', { name: m.username })}
			options={ruleOptions(t)}
			value={String(m.rule)}
			disabled={busy}
			onchange={(e) => changeRule(b, m, e.currentTarget.value)}
		/>
	{:else}
		{t(ruleKey(m.rule))}
	{/if}
{/snippet}
{#snippet memberActionsCell(m: BookMember)}
	{#if book}
		{@const b = book}
		<Button
			size="sm"
			variant="danger-quiet"
			disabled={busy}
			aria-label={t('address_books.remove_member_named', { name: m.username })}
			onclick={() => void removeMember(b, m)}>{t('address_books.remove_member')}…</Button
		>
	{/if}
{/snippet}

{#if !allowed}
	<NoAccess />
{:else}
	<div class="page page-wide books-page">
		<div class="page-head">
			<h1>{t('nav.address_books')}</h1>
			<p class="page-description">{t('address_books.page_description')}</p>
			{#if data?.can_create && writes}
				<div class="page-actions">
					<Button
						class="book-add"
						variant="primary"
						icon={ICONS.add}
						onclick={() => (dialog = { book: null })}>{t('address_books.add_book')}</Button
					>
				</div>
			{/if}
		</div>

		{#if !data && !error}
			<States kind="loading" message={t('address_books.loading')} />
		{:else if !data}
			<States kind="error" message={error ?? ''} onretry={() => void load()} />
		{:else}
			<section class="section" aria-labelledby="books-title">
				<div class="section-head"><h2 id="books-title">{t('address_books.list_title')}</h2></div>
				<Table
					rows={books}
					{columns}
					key={(b) => b.guid}
					label={t('address_books.list_title')}
					onrowclick={(b) => void show(b)}
					rowClass={(b) => b.guid === book?.guid && 'is-selected'}
					emptyText={data.can_create && writes ? t('address_books.empty_create') : t('address_books.empty')}
				/>
			</section>

			{#if book}
				{@const b = book}
				<section class="section book-detail" aria-labelledby="book-title">
					<div class="section-head">
						<h2 id="book-title" tabindex="-1" bind:this={detailHeading}>{b.name}</h2>
						{#if manages || (b.remove && writes)}
							<span class="head-actions">
								{#if manages}
									<Button size="sm" onclick={() => (dialog = { book: b })}>{t('address_books.edit')}…</Button>
								{/if}
								{#if b.remove && writes}
									<Button size="sm" variant="danger-quiet" onclick={() => void remove(b)}
										>{t('address_books.delete')}…</Button
									>
								{/if}
							</span>
						{/if}
					</div>
					<Facts items={facts} label={t('address_books.book_facts', { name: b.name })} />

					<div class="sub">
						<h3 id="members-title">{t('address_books.members')}</h3>
						<p class="section-note">{t('address_books.members_note')}</p>
						<Table
							rows={members}
							columns={memberColumns}
							key={(m) => String(m.id)}
							label={t('address_books.members_of', { name: b.name })}
							emptyText={t('address_books.no_members')}
						/>
						{#if manages}
							<form
								class="member-add"
								aria-label={t('address_books.add_member')}
								onsubmit={(e) => {
									e.preventDefault();
									void addMember(b);
								}}
							>
								{#if joinable.length}
									<Select
										width="medium"
										aria-label={t('address_books.col_account')}
										options={joinOptions}
										bind:value={newMember}
										disabled={busy}
									/>
									<Select
										width="medium"
										aria-label={t('address_books.col_rule')}
										options={ruleOptions(t)}
										bind:value={newRule}
										disabled={busy}
									/>
									<Button type="submit" icon={ICONS.add} disabled={busy || !newMember}
										>{t('address_books.add_member')}</Button
									>
								{:else if accountsError}
									<States kind="error" message={accountsError} onretry={() => void loadAccounts()} />
								{:else}
									<p class="section-note">{t('address_books.no_accounts')}</p>
								{/if}
							</form>
						{/if}
					</div>
				</section>
			{/if}
		{/if}
	</div>
{/if}

{#if dialog && data}
	<BookDialog
		book={dialog.book}
		manageAll={data.manage_all}
		{accounts}
		{accountsError}
		onretry={() => void loadAccounts()}
		onclose={() => (dialog = null)}
		onsaved={(saved) => {
			dialog = null;
			wanted = saved.guid;
			void load();
		}}
	/>
{/if}

<style>
	.strong {
		font-weight: var(--strong);
	}
	.cell-sub {
		display: block;
		color: var(--text-muted);
		font-size: var(--text-sm);
		overflow-wrap: anywhere;
	}
	.muted {
		color: var(--text-muted);
	}
	.head-actions {
		display: inline-flex;
		flex-wrap: wrap;
		gap: var(--space-2);
	}
	.book-detail h2 {
		overflow-wrap: anywhere;
	}
	.book-detail h2:focus {
		outline: none;
	}
	.book-detail h2:focus-visible {
		outline: var(--focus-ring);
		outline-offset: 2px;
	}
	.sub {
		margin-top: var(--space-5);
	}
	.sub h3 {
		margin: 0 0 var(--space-1);
		font-size: var(--text-md, 1rem);
	}
	.member-add {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
		margin-top: var(--space-3);
	}
</style>
