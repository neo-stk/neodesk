<!--
  Settings › Branding (?tab=brand): first the branding mode (NeoDesk's own
  or the hoster's, console/branding/storage.md). In custom mode: your name,
  description, logos, icon and accent colour, the footer, the sign-in page
  with its slides and background, the download page, the remote viewer's
  background, and the client app's support contact (ClientAppBranding). In
  NeoDesk mode the other groups are hidden and one line says the branding
  is kept. One save model (PATTERN.md rule 1): every change, the mode and
  the client app's too, collects in the save bar and goes out with Save.
  The appearance part is saved whole with the Appearance tab's settings
  (AppearanceForm), the client app's to its own address; the product name,
  the accent colour and a logo that fits go to both (MergedClient). The
  preview shows name and logo before they are saved.

  The two "Powered by NeoDesk" switches show only on a server that may
  hide the badge (can_hide_powered_by, the server's gate).

  Everyone may look; branding.edit may change (the rows are read-only
  otherwise, and the client app is left out). Element ids are the old
  page's, for links and the settings search.

  Nothing can be changed before the appearance has loaded, or after it
  failed to: the form then holds the defaults, loading replaces what it
  holds, and a save would store the defaults over the branding.
-->
<script lang="ts">
	import { formatBytes, formatNumber } from '#lib/i18n/format.ts';
	import { LIMITS } from '#lib/limits.ts';
	import { t, tf } from '#lib/i18n/i18n.svelte.ts';
	import { can } from '#lib/state/session.svelte.ts';
	import { theme } from '#lib/state/theme.svelte.ts';
	import Button from '#lib/ui/Button.svelte';
	import Field from '#lib/ui/Field.svelte';
	import FilePicker from '#lib/ui/FilePicker.svelte';
	import Input from '#lib/ui/Input.svelte';
	import Notice from '#lib/ui/Notice.svelte';
	import Radio from '#lib/ui/Radio.svelte';
	import ReadOnlyHint from '#lib/ui/ReadOnlyHint.svelte';
	import Select from '#lib/ui/Select.svelte';
	import ShowWhen from '#lib/ui/ShowWhen.svelte';
	import States from '#lib/ui/States.svelte';
	import Textarea from '#lib/ui/Textarea.svelte';
	import { toast } from '#lib/ui/toasts.svelte.ts';
	import ChangesBar from '#lib/ui/settings/ChangesBar.svelte';
	import SettingRow from '#lib/ui/settings/SettingRow.svelte';
	import SettingsBody from '#lib/ui/settings/SettingsBody.svelte';
	import SettingsGroup from '#lib/ui/settings/SettingsGroup.svelte';
	import { SettingsFilter } from '#lib/ui/settings/filter.svelte.ts';
	import { AppearanceForm } from '../appearance-form.svelte.ts';
	import { DEFAULT_ACCENT, expandHex, isHex as isClientHex } from '#lib/clients/branding.ts';
	import ColorField from '#lib/ui/ColorField.svelte';
	import {
		DEFAULT_SLIDES,
		LOGO_ICONS,
		LOGO_MAX,
		LOGO_TYPES,
		MAX_SLIDES,
		fileProblem,
		isHex,
		readableAccent,
		type BrandingMode,
		type LogoType,
		type PromoMode
	} from '../appearance.ts';
	import BackgroundFields from '../BackgroundFields.svelte';
	import ClientAppBranding from '../ClientAppBranding.svelte';
	import ClientAppPreview from '../ClientAppPreview.svelte';
	import PictureRow from '../PictureRow.svelte';
	import RangeField from '../RangeField.svelte';
	import ThemePreview from '../ThemePreview.svelte';
	import { readabilityText } from '../readability.ts';
	import '../side-rows.css';
	import { moved } from '#lib/util/lists.ts';

	const canEdit = can('branding.edit');
	const form = new AppearanceForm();
	const draft = form.draft;
	$effect(() => draft.track());
	const filter = new SettingsFilter();

	const v = $derived(form.values);
	const values = $derived(draft.values as Record<string, unknown>);
	const setValue = (field: string, value: unknown) =>
		((draft.values as Record<string, unknown>)[field] = value);
	const text = (field: string) => String(values[field] ?? '');
	const undo = $derived(tf('settings.appearance.undo_change', 'Undo change'));
	const edit = (field: string) => ({
		changed: draft.isChanged(field),
		onreset: draft.isChanged(field) ? () => draft.reset(field) : undefined,
		resetLabel: undo
	});

	/* ── Mode ── */

	const custom = $derived(values.branding_mode === 'custom');
	const MODES: { value: BrandingMode; label: string; hint: string; noTranslate?: boolean }[] = $derived([
		{ value: 'neodesk', label: 'NeoDesk', hint: t('branding.mode_neodesk_hint'), noTranslate: true },
		{ value: 'custom', label: t('branding.mode_custom'), hint: t('branding.mode_custom_hint') }
	]);
	const canHide = $derived(form.canHidePoweredBy);

	/* ── What the client app shows of the shared fields, while it differs ── */

	const loaded = $derived(draft.loaded as Record<string, unknown>);
	const clientName = $derived(String(loaded['client.company_name'] ?? '').trim());
	const nameDiffers = $derived(
		'client.company_name' in loaded && !!clientName && clientName !== String(loaded.app_name ?? '').trim()
	);
	const colourOf = (v: unknown, fallback: string) => {
		const c = String(v ?? '').trim();
		return isClientHex(c) ? expandHex(c) : fallback;
	};
	const clientAccent = $derived(colourOf(loaded['client.accent_color'], DEFAULT_ACCENT));
	const accentDiffers = $derived(
		'client.accent_color' in loaded && clientAccent !== colourOf(loaded['colors.accent_blue'], DEFAULT_ACCENT)
	);

	/* ── Logo ── */

	const LOGO_TYPES_LIST: readonly LogoType[] = ['default', 'text', 'icon', 'svg', 'image'];
	const LOGO_LABEL: Record<LogoType, string> = {
		default: 'branding.logo_type_default',
		text: 'branding.logo_type_text',
		icon: 'branding.logo_type_icon',
		svg: 'branding.logo_type_svg',
		image: 'branding.logo_type_image'
	};

	let logoFiles = $state<FileList | null>(null);
	let logoPicker = $state<HTMLInputElement | null>(null);
	let logoProblem = $state('');

	/** Empties the file field: the field doesn't notice a value set from here */
	function clearFile() {
		if (logoPicker) logoPicker.value = '';
		logoFiles = null;
	}

	// Picking a file only remembers it; Save uploads it, so the current logo stays until then
	function onLogoFile() {
		const file = logoFiles?.[0];
		logoProblem = '';
		if (!file) {
			form.pickLogo(null);
			return;
		}
		const problem = fileProblem(file, LOGO_TYPES, LOGO_MAX);
		if (problem) {
			logoProblem = t(
				problem === 'size' ? 'branding.logo_image_too_large' : 'branding.logo_image_invalid_type'
			);
			form.pickLogo(null);
			clearFile();
			return;
		}
		form.pickLogo(file);
	}

	// Discard or a save took the waiting file away: so does the picker
	$effect(() => {
		if (!form.pendingLogo) clearFile();
	});

	let pendingLogoUrl = $state('');
	$effect(() => {
		const file = form.pendingLogo;
		if (!file || !file.type.startsWith('image/')) {
			pendingLogoUrl = '';
			return;
		}
		const url = URL.createObjectURL(file);
		pendingLogoUrl = url;
		return () => URL.revokeObjectURL(url);
	});

	/* ── Sign-in page slides ── */

	const slides = $derived(draft.values.login_slides);

	function addSlide() {
		if (slides.length >= MAX_SLIDES) return;
		draft.values.login_slides = [
			...slides,
			{
				id: `slide-${Date.now().toString(36)}`,
				slide_key: '',
				image_url: '',
				title: '',
				body: '',
				overlay: 45
			}
		];
	}

	function restoreSlides() {
		draft.values.login_slides = DEFAULT_SLIDES.map((x) => ({ ...x }));
	}

	function move(i: number, by: -1 | 1) {
		draft.values.login_slides = moved($state.snapshot(draft.values.login_slides), i, by);
		const to = i + by;
		queueMicrotask(() => {
			const btn = document.getElementById(
				`login-slide-${to}-${by < 0 ? 'up' : 'down'}`
			) as HTMLButtonElement | null;
			const other = document.getElementById(`login-slide-${to}-${by < 0 ? 'down' : 'up'}`);
			(btn && !btn.disabled ? btn : other)?.focus();
		});
	}

	function removeSlide(i: number) {
		if (slides.length <= 1) return;
		draft.values.login_slides = slides.filter((_x, j) => j !== i);
	}

	async function onSlideFile(i: number, input: HTMLInputElement) {
		const file = input.files?.[0];
		if (!file) return;
		try {
			await form.uploadSlide(file, i);
		} catch (err) {
			toast.error(err instanceof Error && err.message ? err.message : t('errors.server_error'));
		} finally {
			input.value = '';
		}
	}

	/** What a slide shows when its title or text is empty: the built-in slide's words */
	const builtIn = (key: string, part: 'title' | 'body') => {
		const k = `login_promo.slides.${key}.${part}`;
		const word = key ? t(k) : '';
		return word && word !== k ? word : '';
	};

	const PROMO: { value: PromoMode; label: string }[] = [
		{ value: 'classic', label: 'branding.login_promo_classic' },
		{ value: 'single', label: 'branding.login_promo_single' },
		{ value: 'slides', label: 'branding.login_promo_slides' }
	];

	/* ── Preview ── */

	const previewPalette = $derived.by(() => {
		const dark =
			v.theme_mode === 'dark' ||
			(v.theme_mode !== 'light' &&
				typeof window.matchMedia === 'function' &&
				window.matchMedia('(prefers-color-scheme: dark)').matches);
		const out: Record<string, string> = { ...((dark ? theme.palettes.dark : theme.palettes.light) ?? {}) };
		if (!custom) return out;
		if (v.theme_mode === 'custom') {
			for (const [k, c] of Object.entries(v.colors)) if (isHex(c)) out[k] = c.trim();
		} else if (isHex(v.colors.accent_blue)) {
			// the accent colour is the brand's: it applies in every theme, in a shade that reads there
			out.accent_blue = readableAccent(v.colors.accent_blue, dark, out.bg_secondary);
		}
		return out;
	});

	const readIssues = $derived(form.readability?.issues ?? []);
	const readText = $derived(readabilityText(readIssues));

	$effect(() => {
		void form.load();
	});

	const sections = $derived([
		{ id: 'branding-mode', label: t('branding.mode_title') },
		...(custom
			? [
					{ id: 'branding-identity', label: t('settings.appearance.identity') },
					{ id: 'branding-footer', label: t('branding.footer_title') },
					{ id: 'branding-login', label: t('branding.login_title') },
					{ id: 'branding-agent', label: t('branding.companion_page_title') },
					{ id: 'branding-viewer', label: t('settings.appearance.viewer') },
					...(canEdit ? [{ id: 'client-app', label: t('settings.branding.client_app') }] : [])
				]
			: [])
	]);
	const consolePreview = $derived(tf('settings.brand.console_preview', 'Console preview'));
</script>

<!-- Below 1200 px the console preview comes first: at the end it would sit
     right after the client app's own preview. From 1200 px the client app
     preview joins it in the side column, beside the fields -->
{#snippet preview()}
	<h2 class="preview-title" id="branding-preview-title">{consolePreview}</h2>
	<p class="preview-note">
		{tf(
			'settings.side.preview_note_all',
			'The console with the choices on this page. After you save, everyone sees them the next time they load a page.'
		)}
	</p>
	<!-- In NeoDesk mode the console shows NeoDesk's own branding -->
	<ThemePreview
		palette={previewPalette}
		mode={v.theme_mode}
		name={custom ? v.app_name : 'NeoDesk'}
		logoType={custom ? v.logo_type : 'default'}
		logoSrc={custom ? pendingLogoUrl || v.logo_url : ''}
		fontHeading={custom ? v.font_heading : ''}
		fontBody={custom ? v.font_body : ''}
	/>
	{#if canEdit && custom}<ClientAppPreview {form} place="side" />{/if}
{/snippet}

{#snippet top()}
	<ReadOnlyHint writes={['branding.edit']} />
	{#if readText}
		<Notice
			tone={readIssues.some((i) => i.severity === 'error') ? 'danger' : 'warning'}
			id="branding-readability-alert"
			title={t('branding.readability_check')}
			message={readText}
		/>
	{/if}
	{#if form.loadError}<States kind="error" message={form.loadError} onretry={() => void form.load()} />{/if}
{/snippet}

{#snippet bar()}
	{#if canEdit}<ChangesBar {draft} onsave={() => form.save()} />{/if}
{/snippet}

<SettingsBody
	{filter}
	filterLabel={tf('settings.brand.filter', 'Filter branding settings')}
	{sections}
	summary={preview}
	summaryLabel={consolePreview}
	{top}
	{bar}
	class="branding-tab side-rows side-sticky"
>
	<fieldset class="branding-form" disabled={!canEdit || !form.loaded} aria-busy={!form.loaded}>
		<legend class="sr-only">{t('settings.tab_brand')}</legend>
		<!-- The groups are not children of the fieldset itself. Chromium (seen in
		     156) loses the box of a row when a node inside a size container (a
		     group's rows) is removed in the same frame in which another child of
		     the same fieldset gets display: none: the mode's row lost its
		     "Changed, not saved" line while the custom groups were hidden, and was
		     gone until the next load. Inside a plain block the same change is laid
		     out as it should be. e2e/settings.spec.ts walks the case. -->
		<div class="branding-form-body">
			<SettingsGroup
				id="branding-mode"
				title={t('branding.mode_title')}
				description={t('branding.mode_desc')}
			>
				<SettingRow
					id="branding-mode-choice"
					label={t('settings.tab_brand')}
					group
					{...edit('branding_mode')}
				>
					{#snippet control(f)}
						<div
							class="mode-choice"
							role="radiogroup"
							id={f.id}
							aria-labelledby={f.labelledby}
							aria-describedby={f.describedby}
						>
							{#each MODES as mode (mode.value)}
								<Radio
									name="branding-mode"
									value={mode.value}
									group={values.branding_mode as BrandingMode}
									onchange={() => setValue('branding_mode', mode.value)}
									label={mode.label}
									hint={mode.hint}
									noTranslateLabel={mode.noTranslate}
									aria-controls={mode.value === 'custom' ? 'branding-custom' : undefined}
								/>
							{/each}
						</div>
					{/snippet}
				</SettingRow>
				{#if !custom}<p class="mode-kept" id="branding-mode-kept">{t('branding.mode_kept')}</p>{/if}
			</SettingsGroup>

			<div class="branding-custom" id="branding-custom" hidden={!custom}>
				<SettingsGroup
					id="branding-identity"
					title={t('settings.appearance.identity')}
					description={t('branding.identity_desc')}
				>
					<SettingRow
						id="brand-name"
						label={t('branding.app_name')}
						help={tf(
							'settings.brand.product_name_help',
							'Shown in the console, in mails, on the pages your customers see, in NeoDesk Desktop and in the Companion. Empty uses NeoDesk.'
						)}
						{...edit('app_name')}
					>
						{#snippet control(f)}<Input
								id={f.id}
								describedby={f.describedby}
								maxlength={50}
								bind:value={() => text('app_name'), (x) => setValue('app_name', x)}
							/>
							{#if nameDiffers && !draft.isChanged('app_name')}<p class="row-line" id="brand-name-client">
									{tf(
										'settings.brand.client_name_differs',
										'NeoDesk Desktop and the Companion still show "{name}" until you save a name here.',
										{ name: clientName }
									)}
								</p>{/if}{/snippet}
					</SettingRow>
					<SettingRow
						id="brand-description"
						label={t('branding.description')}
						help={t('branding.description_hint')}
						{...edit('app_description')}
					>
						{#snippet control(f)}<Input
								id={f.id}
								describedby={f.describedby}
								maxlength={120}
								bind:value={() => text('app_description'), (x) => setValue('app_description', x)}
							/>{/snippet}
					</SettingRow>
					<SettingRow
						id="logo-type"
						label={t('branding.logo_title')}
						help={t('branding.logo_desc')}
						group
						{...edit('logo_type')}
					>
						{#snippet control(f)}
							<div
								class="radio-row"
								role="radiogroup"
								id={f.id}
								aria-labelledby={f.labelledby}
								aria-describedby={f.describedby}
							>
								{#each LOGO_TYPES_LIST as kind (kind)}
									<Radio
										name="logo-type"
										value={kind}
										group={v.logo_type}
										onchange={() => setValue('logo_type', kind)}
										label={t(LOGO_LABEL[kind])}
										aria-controls={kind === 'default' ? undefined : `logo-${kind}-panel`}
									/>
								{/each}
							</div>
						{/snippet}
					</SettingRow>
					<ShowWhen id="logo-text-panel" when={v.logo_type === 'text'}>
						<SettingRow
							id="logo-text-input"
							label={t('branding.logo_text')}
							help={t('branding.logo_text_hint')}
							error={form.refusedAt('logo_text')}
							{...edit('logo_text')}
						>
							{#snippet control(f)}<Input
									id={f.id}
									describedby={f.describedby}
									invalid={f.invalid}
									maxlength={30}
									bind:value={() => text('logo_text'), (x) => setValue('logo_text', x)}
								/>{/snippet}
						</SettingRow>
						<SettingRow
							id="logo-text-accent"
							label={t('branding.logo_text_accent')}
							help={t('branding.logo_text_accent_hint')}
							{...edit('logo_text_accent')}
						>
							{#snippet control(f)}<Input
									id={f.id}
									describedby={f.describedby}
									maxlength={30}
									bind:value={() => text('logo_text_accent'), (x) => setValue('logo_text_accent', x)}
								/>{/snippet}
						</SettingRow>
					</ShowWhen>
					<ShowWhen id="logo-icon-panel" when={v.logo_type === 'icon'}>
						<SettingRow
							id="logo-icon-name"
							label={t('branding.logo_icon_name')}
							help={t('branding.logo_icon_hint')}
							error={form.refusedAt('logo_icon')}
							{...edit('logo_icon')}
						>
							{#snippet control(f)}<Select
									id={f.id}
									describedby={f.describedby}
									invalid={f.invalid}
									bind:value={() => text('logo_icon'), (x) => setValue('logo_icon', x)}
									options={[
										// A stored name the icon font lacks stays visible, so the refusal can name it
										...(LOGO_ICONS.includes(v.logo_icon) ? [] : [{ value: v.logo_icon, label: v.logo_icon }]),
										...LOGO_ICONS.map((name) => ({ value: name, label: name }))
									]}
								/>{/snippet}
						</SettingRow>
					</ShowWhen>
					<ShowWhen id="logo-svg-panel" when={v.logo_type === 'svg'}>
						<SettingRow
							id="logo-svg-input"
							class="is-wide"
							label={t('branding.logo_svg_code')}
							help={t('branding.logo_svg_hint')}
							error={form.refusedAt('logo_svg')}
							{...edit('logo_svg')}
						>
							{#snippet control(f)}<Textarea
									id={f.id}
									describedby={f.describedby}
									invalid={f.invalid}
									class="mono"
									rows={6}
									bind:value={() => text('logo_svg'), (x) => setValue('logo_svg', x)}
								/>{/snippet}
						</SettingRow>
					</ShowWhen>
					<ShowWhen id="logo-image-panel" when={v.logo_type === 'image'}>
						<SettingRow
							id="logo-image-file"
							label={t('branding.logo_image_upload')}
							help="{t('branding.logo_image_hint', { size: formatBytes(LOGO_MAX) })} {t(
								'settings.appearance.logo_upload_effect'
							)}"
							error={logoProblem || undefined}
							{...edit('logoUpload')}
						>
							{#snippet control(f)}
								<FilePicker
									id={f.id}
									accept="image/png,image/jpeg,image/gif,image/webp,image/svg+xml"
									bind:files={logoFiles}
									bind:element={logoPicker}
									describedby={f.describedby}
									onchange={onLogoFile}
								/>
								{#if form.pendingLogo}<p class="row-line" id="logo-file-name">
										{t('settings.appearance.logo_pending', { name: form.pendingLogo.name })}
									</p>{/if}
								{#if form.logoUnfitForClient}<p class="row-line" id="logo-client-unfit">
										{t('branding.client_logo_unfit', { size: formatBytes(LIMITS.clientLogoBytes) })}
									</p>{/if}
							{/snippet}
						</SettingRow>
						<SettingRow
							id="logo-image-url"
							label={t('branding.logo_image_url')}
							help={t('branding.logo_image_url_hint')}
							error={form.refusedAt('logo_url')}
							{...edit('logo_url')}
						>
							{#snippet control(f)}<Input
									id={f.id}
									describedby={f.describedby}
									invalid={f.invalid}
									bind:value={() => text('logo_url'), (x) => setValue('logo_url', x)}
								/>{/snippet}
						</SettingRow>
					</ShowWhen>
					<!-- A picture logo can have a second picture for dark backgrounds -->
					<ShowWhen id="logo-dark-panel" when={v.logo_type === 'image' || v.logo_type === 'svg'}>
						<PictureRow
							{form}
							field="logo_dark_url"
							id="logo-dark"
							label={t('branding.logo_dark')}
							help={t('branding.logo_dark_hint')}
							disabled={!canEdit}
							dark
						/>
					</ShowWhen>
					<PictureRow
						{form}
						field="icon_url"
						id="brand-icon"
						label={t('branding.icon')}
						help={t('branding.icon_hint', { size: formatBytes(LIMITS.clientLogoBytes) })}
						disabled={!canEdit}
						note={form.iconUnfitForClient
							? t('branding.client_icon_unfit', { size: formatBytes(LIMITS.clientLogoBytes) })
							: ''}
					/>
					<PictureRow
						{form}
						field="mail_logo_url"
						id="mail-logo"
						label={t('branding.mail_logo')}
						help={t('branding.mail_logo_hint')}
						disabled={!canEdit}
					/>
					<SettingRow
						id="brand-accent"
						label={t('client_branding.accent_color')}
						help={tf(
							'settings.brand.accent_help',
							'Buttons, links and highlights in the console, the mails, NeoDesk Desktop and the Companion. Empty uses the NeoDesk colors.'
						)}
						error={form.refusedAt('colors.accent_blue')}
						{...edit('colors.accent_blue')}
					>
						{#snippet control(f)}
							<ColorField
								id={f.id}
								describedby={f.describedby}
								invalid={f.invalid}
								disabled={!canEdit}
								label={t('client_branding.accent_color')}
								fallback={previewPalette.accent_blue}
								bind:value={() => text('colors.accent_blue'), (c) => setValue('colors.accent_blue', c)}
							/>
							{#if accentDiffers && !draft.isChanged('colors.accent_blue')}<p
									class="row-line"
									id="brand-accent-client"
								>
									{tf(
										'settings.brand.client_accent_differs',
										'NeoDesk Desktop and the Companion still use {color} until you save an accent color here.',
										{ color: clientAccent }
									)}
								</p>{/if}
						{/snippet}
					</SettingRow>
				</SettingsGroup>

				<SettingsGroup
					id="branding-footer"
					title={t('branding.footer_title')}
					description={t('branding.footer_desc')}
				>
					<SettingRow
						id="footer-text"
						label={t('branding.footer_text')}
						help={tf(
							'settings.brand.footer_help',
							'For example a copyright notice or your company name. Empty shows no text.'
						)}
						{...edit('footer_text')}
					>
						{#snippet control(f)}<Input
								id={f.id}
								describedby={f.describedby}
								maxlength={200}
								bind:value={() => text('footer_text'), (x) => setValue('footer_text', x)}
							/>{/snippet}
					</SettingRow>
					{#if canHide}
						<SettingRow
							id="show-powered"
							label={t('branding.show_powered')}
							help={t('branding.show_powered_hint')}
							checked={v.show_powered_by}
							onchange={(on) => setValue('show_powered_by', on)}
							disabled={!canEdit}
							{...edit('show_powered_by')}
						/>
					{/if}
				</SettingsGroup>

				<SettingsGroup
					id="branding-login"
					title={t('branding.login_title')}
					description={t('branding.login_desc')}
				>
					<SettingRow
						id="login-title"
						label={t('branding.login_heading')}
						help={tf(
							'settings.brand.login_title_help',
							'The big line on the sign-in page. Empty shows "{text}".',
							{
								text: t('auth.login_title')
							}
						)}
						{...edit('login_title')}
					>
						{#snippet control(f)}<Input
								id={f.id}
								describedby={f.describedby}
								maxlength={80}
								bind:value={() => text('login_title'), (x) => setValue('login_title', x)}
							/>{/snippet}
					</SettingRow>
					<SettingRow
						id="login-subtitle"
						label={t('branding.login_subheading')}
						help={tf('settings.brand.login_subtitle_help', 'A line under the heading. Empty shows none.')}
						{...edit('login_subtitle')}
					>
						{#snippet control(f)}<Input
								id={f.id}
								describedby={f.describedby}
								maxlength={160}
								bind:value={() => text('login_subtitle'), (x) => setValue('login_subtitle', x)}
							/>{/snippet}
					</SettingRow>
					<SettingRow
						id="login-promo-mode-selector"
						label={t('branding.login_promo_mode')}
						help={t('branding.login_promo_mode_hint')}
						group
						{...edit('login_promo_mode')}
					>
						{#snippet control(f)}
							<div
								class="radio-row"
								role="radiogroup"
								id={f.id}
								aria-labelledby={f.labelledby}
								aria-describedby={f.describedby}
							>
								{#each PROMO as mode (mode.value)}
									<Radio
										name="login-promo-mode"
										value={mode.value}
										group={v.login_promo_mode}
										onchange={() => setValue('login_promo_mode', mode.value)}
										label={t(mode.label)}
										aria-controls={mode.value === 'slides' ? 'login-slides-panel' : 'login-bg-config'}
									/>
								{/each}
							</div>
						{/snippet}
					</SettingRow>
					<ShowWhen id="login-slides-panel" when={v.login_promo_mode === 'slides'}>
						<SettingRow
							id="login-slides-list"
							class="is-wide"
							label={t('branding.login_slides_title')}
							help="{t('branding.login_slides_desc')} {t('branding.login_slides_max')}"
							group
							{...edit('login_slides')}
						>
							{#snippet control(f)}
								<ol
									class="slides"
									role="list"
									id={f.id}
									aria-labelledby={f.labelledby}
									aria-describedby={f.describedby}
								>
									{#each slides as slide, i (slide.id)}
										{@const p = `login-slide-${i}`}
										{@const shownTitle = builtIn(slide.slide_key, 'title')}
										{@const shownBody = builtIn(slide.slide_key, 'body')}
										<li class="slide">
											<div class="slide-head">
												<h4>{t('settings.appearance.slide_n', { n: formatNumber(i + 1) })}</h4>
												<div class="inline-controls">
													<Button size="sm" id="{p}-up" disabled={i === 0} onclick={() => move(i, -1)}
														>{t('branding.login_slide_move_up')}</Button
													>
													<Button
														size="sm"
														id="{p}-down"
														disabled={i >= slides.length - 1}
														onclick={() => move(i, 1)}>{t('branding.login_slide_move_down')}</Button
													>
													<Button
														size="sm"
														variant="danger-quiet"
														disabled={slides.length <= 1}
														onclick={() => removeSlide(i)}>{t('branding.login_slides_remove')}</Button
													>
												</div>
											</div>
											<!-- Two fields a line where there is room: picture and its address, then title and text -->
											<div class="slide-fields">
												<Field
													id="{p}-file"
													label={t('branding.login_slide_image')}
													hint={tf(
														'settings.brand.slide_upload_help',
														'Uploaded when you pick it and used once you save.'
													)}
												>
													{#snippet children(ff)}<FilePicker
															id={ff.id}
															describedby={ff.describedby}
															accept="image/png,image/jpeg,image/webp,image/gif"
															onchange={(e) => void onSlideFile(i, e.currentTarget)}
														/>{/snippet}
												</Field>
												<Field
													id="{p}-url"
													label={t('branding.bg_image_url')}
													hint={tf(
														'settings.brand.slide_url_help',
														'Filled in when you upload a picture. An address on this server, for example /img/login-slides/free.jpg.'
													)}
													error={form.refusedAt(`login_slides.${i}.image_url`)}
												>
													{#snippet children(ff)}<Input {...ff} bind:value={slide.image_url} />{/snippet}
												</Field>
												<Field
													id="{p}-title"
													label={t('branding.login_slide_title')}
													hint={shownTitle
														? tf('settings.brand.slide_empty_shows', 'Empty shows "{text}".', {
																text: shownTitle
															})
														: undefined}
													error={form.refusedAt(`login_slides.${i}.title`)}
												>
													{#snippet children(ff)}<Input
															{...ff}
															maxlength={120}
															bind:value={slide.title}
														/>{/snippet}
												</Field>
												<Field
													id="{p}-body"
													label={t('branding.login_slide_body')}
													hint={shownBody
														? tf('settings.brand.slide_empty_shows', 'Empty shows "{text}".', {
																text: shownBody
															})
														: undefined}
													error={form.refusedAt(`login_slides.${i}.body`)}
												>
													{#snippet children(ff)}<Textarea
															{...ff}
															rows={2}
															maxlength={400}
															bind:value={slide.body}
														/>{/snippet}
												</Field>
												<div class="form-group">
													<label class="form-label" for="{p}-overlay">{t('branding.bg_overlay')}</label>
													<RangeField
														id="{p}-overlay"
														unit="%"
														min={0}
														max={90}
														step={5}
														bind:value={slide.overlay}
													/>
												</div>
											</div>
										</li>
									{/each}
								</ol>
								<div class="inline-controls">
									<Button
										flush
										icon="add"
										id="login-slides-add"
										disabled={slides.length >= MAX_SLIDES}
										onclick={addSlide}>{t('branding.login_slides_add')}</Button
									>
									<Button id="login-slides-restore" onclick={restoreSlides}
										>{t('branding.login_slides_restore')}</Button
									>
								</div>
							{/snippet}
						</SettingRow>
					</ShowWhen>
					<ShowWhen id="login-bg-config" when={v.login_promo_mode !== 'slides'}>
						<BackgroundFields
							{form}
							prefix="login-bg"
							field="login_bg"
							types={['inherit', 'color', 'gradient', 'image']}
							typeHelp={tf('settings.brand.login_bg_help', 'What shows behind the sign-in form.')}
							effects={['login-bg-overlay-group']}
							disabled={!canEdit}
						>
							<ShowWhen
								id="login-bg-overlay-group"
								when={v.login_bg_type !== 'inherit' && v.login_bg_type !== 'none'}
							>
								<SettingRow
									id="login-bg-overlay"
									label={t('branding.bg_overlay')}
									help={t('branding.bg_overlay_hint')}
									{...edit('login_bg_overlay')}
								>
									{#snippet control(f)}<RangeField
											{...f}
											unit="%"
											min={0}
											max={90}
											step={5}
											disabled={!canEdit}
											bind:value={
												() => Number(values.login_bg_overlay ?? 0), (n) => setValue('login_bg_overlay', n)
											}
										/>{/snippet}
								</SettingRow>
							</ShowWhen>
						</BackgroundFields>
					</ShowWhen>
				</SettingsGroup>

				<SettingsGroup
					id="branding-agent"
					title={t('branding.companion_page_title')}
					description={t('branding.companion_page_desc')}
				>
					<BackgroundFields
						{form}
						prefix="agent-bg"
						field="agent_bg"
						types={['none', 'color', 'gradient', 'image']}
						typeHelp={tf('settings.brand.companion_page_bg_help', 'What shows behind the download page.')}
						disabled={!canEdit}
					/>
					{#if canHide}
						<SettingRow
							id="agent-show-powered"
							label={t('branding.companion_page_show_powered')}
							help={t('branding.companion_page_show_powered_hint')}
							checked={v.agent_show_powered_by}
							onchange={(on) => setValue('agent_show_powered_by', on)}
							disabled={!canEdit}
							{...edit('agent_show_powered_by')}
						/>
					{/if}
				</SettingsGroup>

				<SettingsGroup
					id="branding-viewer"
					title={t('settings.appearance.viewer')}
					description={t('settings.appearance.viewer_note')}
				>
					<BackgroundFields
						{form}
						prefix="rdclient-bg"
						field="rdclient_bg"
						types={['inherit', 'none', 'color', 'gradient', 'image']}
						typeHelp={tf(
							'settings.brand.viewer_bg_help',
							'What shows behind the device list. "{inherit}" uses the console background.',
							{ inherit: t('branding.login_bg_inherit') }
						)}
						showSize
						effects={['rdclient-bg-overlay-group']}
						disabled={!canEdit}
					>
						<ShowWhen
							id="rdclient-bg-overlay-group"
							when={v.rdclient_bg_type !== 'inherit' && v.rdclient_bg_type !== 'none'}
						>
							<SettingRow
								id="rdclient-bg-overlay"
								label={t('branding.bg_overlay')}
								help={t('branding.bg_overlay_hint')}
								{...edit('rdclient_bg_overlay')}
							>
								{#snippet control(f)}<RangeField
										{...f}
										unit="%"
										min={0}
										max={90}
										step={5}
										disabled={!canEdit}
										bind:value={
											() => Number(values.rdclient_bg_overlay ?? 0), (n) => setValue('rdclient_bg_overlay', n)
										}
									/>{/snippet}
							</SettingRow>
						</ShowWhen>
					</BackgroundFields>
				</SettingsGroup>
			</div>
		</div>
	</fieldset>

	<div class="branding-custom" hidden={!custom}>
		<ClientAppBranding {form} />
	</div>
</SettingsBody>

<style>
	.branding-form {
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 0;
	}
	.branding-form-body {
		display: flex;
		flex-direction: column;
		gap: var(--space-6);
		min-width: 0;
	}
	.preview-note,
	.row-line {
		margin: 0;
		max-width: var(--measure);
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.row-line {
		margin-top: var(--space-1);
	}
	.preview-title {
		margin: 0 0 var(--space-1);
		font-size: var(--text-md);
	}
	.preview-note {
		margin-bottom: var(--space-3);
	}
	.radio-row {
		display: flex;
		flex-wrap: wrap;
		gap: 0 var(--space-5);
	}
	.mode-choice {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
	}
	.branding-custom {
		display: flex;
		flex-direction: column;
		gap: var(--space-6);
	}
	.branding-custom[hidden] {
		display: none;
	}
	.mode-kept {
		margin: 0;
		padding: var(--space-3) var(--row-pad-x, 0);
		max-width: var(--measure);
		color: var(--text-muted);
	}
	.inline-controls {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2);
	}
	h4 {
		margin: 0;
		margin-inline-end: auto;
		font-size: var(--text-base, 1rem);
	}
	.slides {
		margin: 0 0 var(--space-3);
		padding: 0;
		list-style: none;
		border-top: 1px solid var(--rule);
	}
	.slide {
		display: flex;
		flex-direction: column;
		gap: var(--space-3);
		padding: var(--space-4) 0;
		border-bottom: 1px solid var(--rule);
	}
	.slide-fields {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(100%, 18rem), 1fr));
		gap: var(--space-3) var(--space-5);
		align-items: start;
	}
	.slide-fields > :global(.form-group) {
		margin: 0;
	}
	.slide-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-2) var(--space-3);
	}
	.form-group {
		display: flex;
		flex-direction: column;
		gap: var(--space-1);
	}
	.form-label {
		font-weight: var(--strong);
	}
</style>
