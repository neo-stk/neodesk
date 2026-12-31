<!--
  Settings › Branding: one picture of a custom branding beside the logo
  (PICTURES: the logo for dark backgrounds, the square icon, the logo for
  mails). The picture shown now, a file picker and Remove picture. A picked
  file waits for Save like the logo (AppearanceForm.pickPicture): Save
  uploads it to the logo's address with ?for=, under the logo's limit and
  with the types the server takes for this picture.
-->
<script lang="ts">
	import { formatBytes } from '#lib/i18n/format.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import FilePicker from '#lib/ui/FilePicker.svelte';
	import SettingRow from '#lib/ui/settings/SettingRow.svelte';
	import type { AppearanceForm } from './appearance-form.svelte.ts';
	import { LOGO_MAX, PICTURES, fileProblem, type PictureField } from './appearance.ts';

	let {
		form,
		field,
		id,
		label,
		help,
		disabled = false,
		/** The picture's background in the thumbnail: a dark logo shows on dark */
		dark = false,
		/** A line under the picker, such as that the desktop client keeps its own picture */
		note = ''
	}: {
		form: AppearanceForm;
		field: Exclude<PictureField, 'logo_url'>;
		id: string;
		label: string;
		help: string;
		disabled?: boolean;
		dark?: boolean;
		note?: string;
	} = $props();

	const draft = $derived(form.draft);
	const upload = $derived(PICTURES[field].upload);
	const types = $derived(PICTURES[field].types);
	const NAMES: Record<string, string> = {
		'image/png': 'PNG',
		'image/jpeg': 'JPEG',
		'image/gif': 'GIF',
		'image/webp': 'WebP',
		'image/svg+xml': 'SVG'
	};

	let files = $state<FileList | null>(null);
	let picker = $state<HTMLInputElement | null>(null);
	let problem = $state('');

	/** Empties the file field: the field doesn't notice a value set from here */
	function clearFile() {
		if (picker) picker.value = '';
		files = null;
	}

	function onFile() {
		const file = files?.[0];
		problem = '';
		if (!file) {
			form.pickPicture(field, null);
			return;
		}
		const wrong = fileProblem(file, types, LOGO_MAX);
		if (wrong) {
			problem =
				wrong === 'size'
					? t('branding.logo_image_too_large', { size: formatBytes(LOGO_MAX) })
					: tf('settings.brand.picture_type', 'Pick a file of one of these types: {types}.', {
							types: types.map((x) => NAMES[x] ?? x).join(', ')
						});
			form.pickPicture(field, null);
			clearFile();
			return;
		}
		form.pickPicture(field, file);
	}

	function remove() {
		form.pickPicture(field, null);
		(draft.values as Record<string, unknown>)[field] = '';
		problem = '';
		clearFile();
	}

	// Discard or a save took the waiting file away: so does the picker
	$effect(() => {
		if (!form.pending(field)) clearFile();
	});

	let pendingUrl = $state('');
	$effect(() => {
		const file = form.pending(field);
		if (!file) {
			pendingUrl = '';
			return;
		}
		const url = URL.createObjectURL(file);
		pendingUrl = url;
		return () => URL.revokeObjectURL(url);
	});

	const current = $derived(String((draft.values as Record<string, unknown>)[field] ?? ''));
	// Only this server's pictures load (img-src 'self')
	const shown = $derived(pendingUrl || (current.startsWith('/') && !current.startsWith('//') ? current : ''));
	const changed = $derived(draft.isChanged(field) || draft.isChanged(upload));
</script>

<SettingRow
	{id}
	{label}
	{help}
	error={problem || form.refusedAt(field) || undefined}
	{changed}
	onreset={changed
		? () => {
				draft.reset(field);
				form.pickPicture(field, null);
				problem = '';
			}
		: undefined}
	resetLabel={tf('settings.appearance.undo_change', 'Undo change')}
>
	{#snippet control(f)}
		{#if shown}
			<div class="picture-current">
				<img class={['picture-thumb', dark && 'is-dark']} src={shown} alt="" />
				<Button size="sm" {disabled} onclick={remove}>{t('branding.remove_picture')}</Button>
			</div>
		{/if}
		<FilePicker
			id={f.id}
			describedby={f.describedby}
			invalid={f.invalid}
			accept={types.join(',')}
			{disabled}
			bind:files
			bind:element={picker}
			onchange={onFile}
		/>
		{#if form.pending(field)}<p class="row-line">
				{t('settings.appearance.logo_pending', { name: form.pending(field)?.name ?? '' })}
			</p>{/if}
		{#if note}<p class="row-line" id="{id}-note">{note}</p>{/if}
	{/snippet}
</SettingRow>

<style>
	.picture-current {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-3);
		margin-bottom: var(--space-2);
	}
	.picture-thumb {
		display: block;
		max-width: 160px;
		max-height: 64px;
		padding: var(--space-1);
		border: 1px solid var(--rule);
		border-radius: var(--radius);
		background: #ffffff;
		object-fit: contain;
	}
	.picture-thumb.is-dark {
		background: #141616;
	}
	.row-line {
		margin: var(--space-1) 0 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
</style>
