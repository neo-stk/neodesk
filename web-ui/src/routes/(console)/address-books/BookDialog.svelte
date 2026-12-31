<!--
  New shared address book, or edit one: name, note, whether devices may
  add themselves, and for an account
  that manages every book also the owner (a book whose owner was deleted
  gets a new one here). A short form, so a centred dialog.
-->
<script lang="ts">
	import { untrack } from 'svelte';
	import {
		createBook,
		saveMembers,
		updateBook,
		type BookAccount,
		type SharedBook
	} from '#lib/api/address-books.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Checkbox from '#lib/ui/Checkbox.svelte';
	import Dialog from '#lib/ui/Dialog.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormStatus from '#lib/ui/FormStatus.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import States from '#lib/ui/States.svelte';
	import { createForm } from '#lib/ui/form.svelte.ts';
	import { toast } from '#lib/ui/toasts.svelte.ts';

	interface Props {
		/** null: a new book */
		book: SharedBook | null;
		/** The account manages every book, so it may give one another owner */
		manageAll: boolean;
		/** The accounts the account may pick */
		accounts: BookAccount[];
		/** Why the accounts couldn't be read */
		accountsError: string;
		onretry: () => void;
		onclose: () => void;
		onsaved: (book: SharedBook) => void;
	}

	let { book, manageAll, accounts, accountsError, onretry, onclose, onsaved }: Props = $props();

	const choosesOwner = $derived(!!book && manageAll);
	const ownerOptions = $derived([
		...(book?.owner ? [] : [{ value: '', label: t('address_books.no_owner') }]),
		...accounts.map((a) => ({ value: String(a.id), label: a.username }))
	]);

	const form = createForm({
		initial: untrack(() => ({
			name: book?.name ?? '',
			note: book?.note ?? '',
			selfJoin: book?.self_join ?? false,
			owner: book?.owner ? String(book.owner.id) : ''
		})),
		validate: (v) => ({ name: v.name.trim() ? undefined : t('address_books.name_required') }),
		submit: async (v) => {
			let saved = book
				? await updateBook(book.guid, { name: v.name.trim(), note: v.note.trim(), self_join: v.selfJoin })
				: await createBook({ name: v.name.trim(), note: v.note.trim(), self_join: v.selfJoin });
			if (book && choosesOwner && v.owner && v.owner !== String(book.owner?.id ?? '')) {
				saved = await saveMembers(
					book.guid,
					saved.members.map((m) => ({ id: m.id, rule: m.rule })),
					Number(v.owner)
				);
			}
			toast.success(
				book
					? t('address_books.book_saved', { name: saved.name })
					: t('address_books.book_created', { name: saved.name })
			);
			onsaved(saved);
		}
	});
</script>

<Dialog
	title={book ? t('address_books.edit_title', { name: book.name }) : t('address_books.add_book')}
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<Field
			label={t('address_books.name')}
			hint={t('address_books.name_hint')}
			error={form.errors.name}
			required
		>
			{#snippet children(f)}
				<Input {...f} maxlength={100} autocomplete="off" data-autofocus bind:value={form.values.name} />
			{/snippet}
		</Field>
		<Field label={t('address_books.note')} hint={t('address_books.note_hint')}>
			{#snippet children(f)}
				<Textarea {...f} maxlength={500} rows={3} bind:value={form.values.note} />
			{/snippet}
		</Field>
		<Checkbox
			label={t('address_books.self_join')}
			hint={t('address_books.self_join_hint')}
			bind:checked={form.values.selfJoin}
		/>
		{#if choosesOwner}
			<Field label={t('address_books.owner')} hint={t('address_books.owner_hint')} width="medium">
				{#snippet children(f)}
					<Select {...f} options={ownerOptions} bind:value={form.values.owner} />
				{/snippet}
			</Field>
			{#if accountsError}<States kind="error" message={accountsError} {onretry} />{/if}
		{/if}
		<FormStatus status={form.status} />
	</form>
	{#snippet footer()}
		<Button onclick={onclose}>{t('actions.cancel')}</Button>
		<Button variant="primary" type="submit" form={form.id} busy={form.busy}
			>{book ? t('actions.save') : t('address_books.add_book')}</Button
		>
	{/snippet}
</Dialog>
