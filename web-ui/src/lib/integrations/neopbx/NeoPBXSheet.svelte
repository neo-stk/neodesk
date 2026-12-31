<!--
  Change the link to NeoPBX: the console address, the API token
  (write-only: left empty it keeps the stored one, and a new host needs it
  again), whether the link is on, whether accounts find their extension by
  e-mail address, and the extensions set by hand: a field for each account
  that has one, emptied to take it away, and a list to add another.
-->
<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { ApiError } from '#lib/api/client.ts';
	import { listConsoleUsers, type ConsoleUser } from '#lib/api/users.ts';
	import { saveNeoPBXLink, type NeoPBXLink, type NeoPBXLinkInput } from '#lib/api/neopbx.ts';
	import { t } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FormSection from '#lib/ui/FormSection.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Select from '#lib/ui/Select.svelte';
	import Sheet from '#lib/ui/Sheet.svelte';
	import Switch from '#lib/ui/Switch.svelte';
	import { createForm, FormError } from '#lib/ui/form.svelte.ts';
	import { extensionValid, linkBody, linkProblems, type LinkValues } from './link.ts';

	let {
		link,
		onclose,
		onsaved
	}: { link: NeoPBXLink; onclose: () => void; onsaved: (saved: NeoPBXLink) => void } = $props();

	const PROBLEM: Record<string, string> = {
		address: 'neopbx.address_invalid',
		token: 'neopbx.token_required',
		extension: 'neopbx.extension_invalid'
	};

	/** The console's accounts, null until known and for who may not list them */
	let accounts = $state.raw<ConsoleUser[] | null>(null);
	$effect(() => {
		const ctrl = new AbortController();
		listConsoleUsers(ctrl.signal).then(
			(list) => (accounts = list),
			() => {}
		);
		return () => ctrl.abort();
	});
	const names = $derived(new Map((accounts ?? []).map((a) => [String(a.id), a.username ?? ''])));
	const nameOf = (id: string) => names.get(id) || t('neopbx.account_unknown', { id });

	const form = createForm<LinkValues>({
		id: 'neopbx-form',
		initial: untrack(() => ({
			url: link.url,
			token: '',
			enabled: link.enabled,
			matchEmail: link.match_email,
			extensions: { ...link.extensions }
		})),
		validate: (v) => {
			const out: Record<string, string> = {};
			for (const [field, code] of Object.entries(linkProblems(v, link)))
				out[field] = t(PROBLEM[code] ?? code);
			return Object.keys(out).length ? out : null;
		},
		submit: async (v) => {
			const body: NeoPBXLinkInput = linkBody(v, link);
			try {
				onsaved(await saveNeoPBXLink(body));
			} catch (err) {
				if (
					err instanceof ApiError &&
					(err.code === 'address' || err.code === 'token' || err.code === 'incomplete')
				)
					throw new FormError(err.message, err.code === 'address' ? 'url' : 'token');
				throw err;
			}
		}
	});

	/** The accounts with a field: those with an extension by name, then the ones added here */
	let added = $state.raw<string[]>([]);
	const rows = $derived([
		...Object.keys(link.extensions).sort((a, b) => nameOf(a).localeCompare(nameOf(b))),
		...added
	]);
	const free = $derived(
		(accounts ?? [])
			.filter((a) => !rows.includes(String(a.id)))
			.map((a) => ({ value: String(a.id), label: nameOf(String(a.id)) }))
			.sort((a, b) => a.label.localeCompare(b.label))
	);
	let chosen = $state('');

	async function add() {
		const id = chosen;
		chosen = '';
		if (!id) return;
		form.values.extensions[id] = '';
		added = [...added, id];
		await tick();
		document.getElementById(`neopbx-extension-${id}`)?.focus();
	}
</script>

<Sheet
	title={t('neopbx.change_title')}
	subtitle={t('neopbx.sheet_description')}
	status={form.status.message}
	statusTone={form.status.state === 'error' ? 'error' : 'neutral'}
	class="neopbx-sheet"
	{onclose}
>
	<form id={form.id} onsubmit={form.onsubmit} novalidate>
		<Field label={t('neopbx.address')} hint={t('neopbx.address_hint')} error={form.errors.url}>
			{#snippet children(f)}<Input
					{...f}
					type="url"
					inputmode="url"
					spellcheck="false"
					data-autofocus
					bind:value={form.values.url}
				/>{/snippet}
		</Field>
		<Field
			label={t('neopbx.token')}
			hint={link.token_set ? t('neopbx.token_keep_hint') : t('neopbx.token_hint')}
			error={form.errors.token}
		>
			{#snippet children(f)}<Input
					{...f}
					type="password"
					autocomplete="new-password"
					bind:value={form.values.token}
				/>{/snippet}
		</Field>
		<Switch label={t('neopbx.enabled')} hint={t('neopbx.enabled_hint')} bind:checked={form.values.enabled} />
		<Switch
			label={t('neopbx.match_email')}
			hint={t('neopbx.match_email_hint')}
			bind:checked={form.values.matchEmail}
		/>
		{#if rows.length || free.length}
			<FormSection title={t('neopbx.extensions')}>
				{#each rows as id (id)}
					{@const wrong = !!form.errors.extensions && !extensionValid(form.values.extensions[id] ?? '')}
					<div class="extension">
						<label for="neopbx-extension-{id}">{nameOf(id)}</label>
						<Input
							id="neopbx-extension-{id}"
							width="short"
							inputmode="numeric"
							maxlength={15}
							autocomplete="off"
							placeholder="201"
							aria-label={t('neopbx.extension_of', { name: nameOf(id) })}
							invalid={wrong}
							describedby={wrong ? 'neopbx-extension-error' : undefined}
							bind:value={form.values.extensions[id]}
						/>
					</div>
				{/each}
				{#if form.errors.extensions}
					<p class="refused" id="neopbx-extension-error">{form.errors.extensions}</p>
				{/if}
				{#if free.length}
					<Select
						id="neopbx-extension-add"
						width="medium"
						aria-label={t('neopbx.extension_add')}
						options={[{ value: '', label: t('neopbx.extension_add') }, ...free]}
						bind:value={chosen}
						onchange={() => void add()}
					/>
				{/if}
			</FormSection>
		{/if}
	</form>
	{#snippet footer()}
		<Button class="sheet-footer-start" onclick={onclose}>{t('actions.cancel')}</Button>
		<Button variant="primary" type="submit" form={form.id} busy={form.busy}>{t('actions.save')}</Button>
	{/snippet}
</Sheet>

<style>
	.extension {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-3);
	}
	.extension label {
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.refused {
		margin: 0;
		color: var(--danger);
		font-size: var(--text-sm);
	}
</style>
