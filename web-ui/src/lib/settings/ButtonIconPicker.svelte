<!--
  The icon of a single sign-on button (OIDC in SsoTab, SAML in SamlPanel):
  a preview of the button as the sign-in page draws it, Remove icon, and a
  file picker for an SVG, PNG or WebP image of at most BUTTON_ICON_MAX.
  The picked file becomes a data URL in `value`, saved with the other
  settings; the server checks the bytes again and stores the type they
  have. The icon is only ever drawn through an img element, so an SVG runs
  nothing. Goes inside a Field or a SettingRow and takes its wiring (id,
  describedby, invalid); `onproblem` reports a file this side refuses, for
  the row's error line.
-->
<script lang="ts">
	import { formatBytes } from '#lib/i18n/format.ts';
	import { tf } from '#lib/i18n/i18n.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import FilePicker from '#lib/ui/FilePicker.svelte';
	import {
		BUTTON_ICON_MAX,
		BUTTON_ICON_TYPES,
		buttonIconSrc,
		readButtonIcon
	} from '#lib/util/button-icon.ts';

	let {
		value,
		label,
		id,
		describedby,
		invalid = false,
		disabled = false,
		onchange,
		onproblem
	}: {
		/** The icon as a data URL, '' for none */
		value: string;
		/** The button's text in the preview */
		label: string;
		id: string;
		describedby?: string | undefined;
		invalid?: boolean;
		disabled?: boolean;
		onchange: (value: string) => void;
		onproblem: (message: string) => void;
	} = $props();

	let picker = $state<HTMLInputElement | null>(null);
	let files = $state<FileList | null>(null);

	/** Empties the file field: the field doesn't notice a value set from here */
	function clearFile() {
		if (picker) picker.value = '';
		files = null;
	}

	const src = $derived(buttonIconSrc(value));

	async function onFile(input: HTMLInputElement) {
		const file = input.files?.[0];
		if (!file) return;
		onproblem('');
		const read = await readButtonIcon(file);
		clearFile();
		if (read.problem === 'size') {
			onproblem(
				tf('settings.signin.check_icon_size', 'Pick an image of at most {text}.', {
					text: formatBytes(BUTTON_ICON_MAX)
				})
			);
			return;
		}
		if (read.problem) {
			onproblem(tf('settings.signin.check_icon_type', 'Pick an SVG, PNG or WebP image.'));
			return;
		}
		onchange(read.value);
	}

	function remove() {
		onproblem('');
		onchange('');
		clearFile();
	}
</script>

<div class="button-icon">
	{#if src}
		<div class="button-icon-current">
			<!-- What the sign-in page shows; the row's label names it already -->
			<span class="button-icon-preview" aria-hidden="true"
				><img class="button-icon-img" {src} alt="" /><span class="button-icon-label">{label}</span></span
			>
			<Button size="sm" {disabled} onclick={remove}
				>{tf('settings.sso.button_icon_remove', 'Remove icon')}</Button
			>
		</div>
	{/if}
	<FilePicker
		{id}
		{describedby}
		{invalid}
		{disabled}
		accept={BUTTON_ICON_TYPES.join(',')}
		bind:files
		bind:element={picker}
		onchange={(e) => void onFile(e.currentTarget as HTMLInputElement)}
	/>
</div>

<style>
	.button-icon-current {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-3);
		margin-bottom: var(--space-2);
	}
	/* The sign-in page's secondary button, without its behaviour */
	.button-icon-preview {
		display: inline-flex;
		align-items: center;
		gap: var(--space-2);
		min-height: var(--control-h);
		max-width: 100%;
		padding: 0 var(--control-pad-x);
		border: 1px solid var(--border);
		border-radius: var(--control-radius);
		background: var(--bg);
		color: var(--text);
		font-weight: var(--control-weight);
		line-height: var(--control-leading);
	}
	.button-icon-label {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.button-icon-img {
		flex: none;
		width: 24px;
		height: 24px;
		object-fit: contain;
	}
</style>
