/**
 * The appearance (POST /api/settings/branding) as a settings draft, shared
 * by Settings › Appearance and Settings › Branding: each tab edits its
 * part, and Save sends the whole appearance, as the server stores it in
 * one piece. One field per setting (appearance.ts flatBranding), so the
 * save bar names each change.
 *
 * Pictures: a background picture uploads when it is picked and becomes the
 * field's value, unsaved like any other change; Save waits for uploads that
 * still run. A logo file, and the files of the other pictures of the
 * branding (PICTURES: dark logo, icon, mail logo), are kept until Save
 * uploads them (the draft has their names as `logoUpload` and so on).
 *
 * The branding mode is a field of the draft too (`branding_mode`), saved
 * with the appearance, so the Branding tab's one save bar names it.
 *
 * One set of fields for both stores (console/branding/storage.md): a tab
 * that adds the client app's part (`client.` fields) gets the product
 * name, the accent colour and a new logo that fits the client with its
 * save, when they changed (MergedClient).
 *
 * The values the server would refuse are said at their row before anything
 * is sent (appearanceProblems), and the server's own refusal lands there
 * too (`refusedAt`).
 */

import { formatNumber, formatPercent } from '#lib/i18n/format.ts';
import {
	getBranding,
	saveBranding,
	uploadBackground,
	uploadLogo,
	type BrandingAnswer,
	type Readability
} from '#lib/api/settings.ts';
import { checkLogo, fitsClientIcon, logoFromDataUrl } from '#lib/clients/branding.ts';
import { SvelteSet } from 'svelte/reactivity';
import { ApiError } from '#lib/api/client.ts';
import { t, tf } from '#lib/i18n/i18n.svelte.ts';
import { session } from '#lib/state/session.svelte.ts';
import { applyTheme, theme } from '#lib/state/theme.svelte.ts';
import {
	SettingsDraft,
	inWords,
	saveAndConfirm,
	type Change,
	type FieldSpec
} from '#lib/ui/settings/draft.svelte.ts';
import {
	COLOR_GROUPS,
	PICTURES,
	PICTURE_FIELDS,
	appearanceProblems,
	brandingFromServer,
	brandingPayload,
	flatBranding,
	nestBranding,
	slideNames,
	valueAt,
	type BrandingMode,
	type BrandingValues,
	type FlatBranding,
	type PictureField
} from './appearance.ts';
import { errorText } from '#lib/util/error-text.ts';

/**
 * The draft: the appearance, the names of picture files waiting for Save,
 * the branding mode, and fields a tab adds (the client app's)
 */
export type AppearanceValues = FlatBranding & {
	logoUpload: string;
	logoDarkUpload: string;
	iconUpload: string;
	mailLogoUpload: string;
	branding_mode: BrandingMode;
} & Record<string, unknown>;

const NO_UPLOADS = { logoUpload: '', logoDarkUpload: '', iconUpload: '', mailLogoUpload: '' };

/**
 * What the client app's part takes from the appearance's fields: the
 * product name and the accent colour when they changed, a new logo when
 * it fits the client (PNG, JPEG or WebP of at most 512 KiB), a new icon
 * when it does (PNG of at most 512 KiB), and the removal of the logo and
 * of the icon.
 */
export interface MergedClient {
	company_name?: string;
	accent_color?: string;
	logo?: { mime: string; data_base64: string };
	clear_logo?: true;
	icon?: { mime: string; data_base64: string };
	clear_icon?: true;
}

/** Whether a logo file can be the client app's logo too (the client branding's own limits) */
export function fitsClient(file: { size: number; type: string }): boolean {
	return checkLogo(file) === null;
}

function readDataUrl(file: File): Promise<string> {
	return new Promise((resolve, reject) => {
		const reader = new FileReader();
		reader.onload = () => resolve(String(reader.result ?? ''));
		reader.onerror = () => reject(reader.error ?? new Error('read'));
		reader.readAsDataURL(file);
	});
}

const BG_KIND: Record<string, string> = {
	none: 'branding.bg_type_none',
	inherit: 'branding.login_bg_inherit',
	color: 'branding.bg_type_color',
	gradient: 'branding.bg_type_gradient',
	image: 'branding.bg_type_image'
};
const BG_SIZE: Record<string, string> = {
	cover: 'branding.bg_size_cover',
	contain: 'branding.bg_size_contain',
	auto: 'branding.bg_size_auto'
};
const LOGO_KIND: Record<string, string> = {
	default: 'branding.logo_type_default',
	text: 'branding.logo_type_text',
	icon: 'branding.logo_type_icon',
	svg: 'branding.logo_type_svg',
	image: 'branding.logo_type_image'
};
const PROMO: Record<string, string> = {
	classic: 'branding.login_promo_classic',
	single: 'branding.login_promo_single',
	slides: 'branding.login_promo_slides'
};
const MODE: Record<string, string> = {
	system: 'theme.auto',
	light: 'theme.light',
	dark: 'theme.dark',
	custom: 'theme.custom'
};

const word = (table: Record<string, string>) => (v: unknown) => {
	const key = table[String(v)];
	return key ? t(key) : inWords(v);
};

/** The names and wording of the appearance's fields in the save bar and the toast */
export function appearanceSpecs(): Record<string, FieldSpec> {
	const specs: Record<string, FieldSpec> = {
		branding_mode: {
			label: t('branding.mode_title'),
			format: (v) => (v === 'custom' ? t('branding.mode_custom') : 'NeoDesk')
		},
		theme_mode: { label: tf('settings.appearance.theme_default', 'Default theme'), format: word(MODE) },
		app_name: { label: t('branding.app_name') },
		app_description: { label: t('branding.description') },
		logo_dark_url: { label: t('branding.logo_dark') },
		logoDarkUpload: { label: t('branding.logo_dark') },
		icon_url: { label: t('branding.icon') },
		iconUpload: { label: t('branding.icon') },
		mail_logo_url: { label: t('branding.mail_logo') },
		mailLogoUpload: { label: t('branding.mail_logo') },
		logo_type: { label: t('branding.logo_title'), format: word(LOGO_KIND) },
		logo_text: { label: t('branding.logo_text') },
		logo_text_accent: { label: t('branding.logo_text_accent') },
		logo_icon: { label: t('branding.logo_icon_name') },
		logo_svg: {
			label: t('branding.logo_svg_code'),
			format: (v) =>
				v
					? tf('settings.appearance.n_characters', '{count} characters', {
							count: formatNumber(String(v).length)
						})
					: inWords(v)
		},
		logo_url: { label: t('branding.logo_image_url') },
		logoUpload: { label: tf('settings.appearance.logo_file', 'Logo file to upload') },
		font_heading: {
			label: t('branding.font_heading'),
			format: (v) => String(v || t('branding.font_system_default'))
		},
		font_body: {
			label: t('branding.font_body'),
			format: (v) => String(v || t('branding.font_system_default'))
		},
		footer_text: { label: t('branding.footer_text') },
		show_powered_by: { label: t('branding.show_powered') },
		login_title: { label: t('branding.login_heading') },
		login_subtitle: { label: t('branding.login_subheading') },
		login_promo_mode: { label: t('branding.login_promo_mode'), format: word(PROMO) },
		login_slides: {
			label: t('branding.login_slides_title'),
			format: (v) => (Array.isArray(v) ? slideNames(v).join(', ') : inWords(v))
		},
		agent_show_powered_by: { label: t('branding.companion_page_show_powered') },
		custom_css: {
			label: t('branding.custom_css_title'),
			format: (v) =>
				v
					? tf('settings.appearance.n_characters', '{count} characters', {
							count: formatNumber(String(v).length)
						})
					: inWords(v)
		}
	};
	for (const group of COLOR_GROUPS)
		for (const [key, labelKey] of group.colors)
			specs[`colors.${key}`] = { label: t(`settings.appearance.${labelKey}`) };
	const backgrounds: [string, string][] = [
		['bg', t('settings.appearance.console_background')],
		['login_bg', t('settings.appearance.login_background')],
		['agent_bg', t('branding.companion_page_title')],
		['rdclient_bg', t('settings.appearance.viewer')]
	];
	const px = (v: unknown) => `${String(v)} px`;
	const pct = (v: unknown) => formatPercent(v);
	for (const [p, where] of backgrounds) {
		const of = (what: string) => `${where}: ${what}`;
		specs[`${p}_type`] = { label: of(t('settings.appearance.background_type')), format: word(BG_KIND) };
		specs[`${p}_color`] = { label: of(t('branding.bg_color')) };
		specs[`${p}_gradient`] = { label: of(t('branding.bg_gradient')) };
		specs[`${p}_image_url`] = { label: of(t('branding.bg_image_url')) };
		specs[`${p}_size`] = { label: of(t('branding.bg_size')), format: word(BG_SIZE) };
		specs[`${p}_overlay`] = { label: of(t('branding.bg_overlay')), format: pct };
		specs[`${p}_blur`] = { label: of(t('branding.bg_blur')), format: px };
	}
	return specs;
}

/** The fields of a settings tab outside the appearance (the client app's), saved by the tab */
export interface ExtraPart {
	/** Field names start with this ("client.") */
	prefix: string;
	/** Why the part's values cannot be saved, before anything is sent; null when they can */
	check?: (values: Record<string, unknown>, merged: MergedClient) => string | null;
	save: (
		values: Record<string, unknown>,
		loaded: Record<string, unknown>,
		merged: MergedClient
	) => Promise<void>;
}

export class AppearanceForm {
	readonly draft: SettingsDraft<AppearanceValues>;
	loaded = $state(false);
	loadError = $state('');
	readability = $state.raw<Readability>(null);
	/** Whether this server may hide the "Powered by NeoDesk" badge: only then the two switches show */
	canHidePoweredBy = $state(false);
	/** The picture files picked; each uploaded on Save while its upload field names it */
	files = $state.raw<Partial<Record<PictureField, File | null>>>({});
	/** Background uploads still running; Save waits for them */
	uploading = $state(0);
	/** Save pressed while uploads run */
	waiting = $state(false);
	/**
	 * Values a save refuses, by field path ("bg_color", "colors.accent_blue",
	 * "login_slides.1.image_url"): the reason, shown at the row while its value
	 * is the one refused.
	 */
	refused = $state<Record<string, { message: string; value: string }>>({});

	#uploads = new SvelteSet<Promise<unknown>>();
	#extra: ExtraPart | null = null;

	constructor() {
		this.draft = new SettingsDraft<AppearanceValues>(
			{
				...flatBranding(brandingFromServer({})),
				...NO_UPLOADS,
				branding_mode: 'neodesk'
			} as AppearanceValues,
			appearanceSpecs()
		);
	}

	/** The appearance as the form has it now, and as saved */
	get values(): BrandingValues {
		return nestBranding(this.draft.values);
	}
	get saved(): BrandingValues {
		return nestBranding(this.draft.loaded);
	}

	/** A tab's own fields, saved with the appearance by the same Save */
	addPart(part: ExtraPart, values: Record<string, unknown>, specs: Record<string, FieldSpec>): void {
		this.#extra = part;
		this.draft.describe(specs);
		this.#replace(values, (k) => k.startsWith(part.prefix));
	}

	/**
	 * Put fresh values in place of some fields, as loaded; the other fields
	 * keep what they hold, saved or not.
	 */
	#replace(next: Record<string, unknown>, owns: (field: string) => boolean): void {
		const loaded: Record<string, unknown> = {};
		const values: Record<string, unknown> = {};
		const before = $state.snapshot(this.draft.values) as Record<string, unknown>;
		for (const [k, v] of Object.entries(this.draft.loaded)) if (!owns(k)) loaded[k] = v;
		for (const [k, v] of Object.entries(before)) if (!owns(k)) values[k] = v;
		this.draft.load({ ...loaded, ...next } as AppearanceValues);
		for (const [k, v] of Object.entries(values)) (this.draft.values as Record<string, unknown>)[k] = v;
	}

	/** The branding mode as saved: NeoDesk's own, or the hoster's */
	get mode(): BrandingMode {
		return this.draft.loaded.branding_mode;
	}

	/**
	 * Fresh appearance from the server: the appearance's fields as loaded,
	 * waiting pictures dropped; the mode too when the answer has it.
	 */
	fill(next: BrandingValues, answer?: Pick<BrandingAnswer, 'mode' | 'can_hide_powered_by'>): void {
		const extra = this.#extra?.prefix;
		const mode = answer ? { branding_mode: answer.mode === 'custom' ? 'custom' : 'neodesk' } : {};
		this.#replace(
			{ ...flatBranding(next), ...NO_UPLOADS, ...mode },
			(k) => (!extra || !k.startsWith(extra)) && (!!answer || k !== 'branding_mode')
		);
		if (answer) this.canHidePoweredBy = !!answer.can_hide_powered_by;
		this.files = {};
		this.refused = {};
	}

	async load(): Promise<void> {
		try {
			const resp = await getBranding();
			this.fill(brandingFromServer(resp.data), resp);
			this.readability = resp.readability;
			this.loaded = true;
			this.loadError = '';
		} catch (err) {
			this.loadError = errorText(err, t('errors.server_error'));
		}
	}

	/** After something saved the appearance on the server (theme, saved appearance, import, reset) */
	async reloadFromServer(revision?: string | number | null): Promise<void> {
		const resp = await getBranding();
		const next = brandingFromServer(resp.data);
		this.fill(next, resp);
		this.readability = resp.readability;
		this.show(next, revision ?? resp.revision);
	}

	/** Make the console follow an appearance the server has stored, as the server puts it in effect */
	show(next: BrandingValues, revision?: string | number | null): void {
		applyToConsole(inEffect(brandingPayload(next), this.mode, this.canHidePoweredBy), revision);
	}

	refusedAt(path: string): string | undefined {
		const r = this.refused[path];
		return r && JSON.stringify(valueAt(this.values, path) ?? '') === r.value ? r.message : undefined;
	}

	#setRefused(entries: [string, string][], values: BrandingValues): void {
		this.refused = Object.fromEntries(
			entries.map(([field, message]) => [
				field,
				{ message, value: JSON.stringify(valueAt(values, field) ?? '') }
			])
		);
	}

	/** Pick a picture file (PICTURES): Save uploads it; the current picture stays until then */
	pickPicture(field: PictureField, file: File | null): void {
		this.files = { ...this.files, [field]: file };
		this.draft.set(PICTURES[field].upload, file?.name ?? '');
	}

	/** The picture file that still waits for Save (Discard takes the name away) */
	pending(field: PictureField): File | null {
		return this.draft.values[PICTURES[field].upload] ? (this.files[field] ?? null) : null;
	}

	/** Pick a logo file: Save uploads it; the current logo stays until then */
	pickLogo(file: File | null): void {
		this.pickPicture('logo_url', file);
	}

	/** The logo file still waits for Save (Discard takes the name away) */
	get pendingLogo(): File | null {
		return this.pending('logo_url');
	}

	/** A logo file waits for Save that the client app cannot take: it keeps its own logo */
	get logoUnfitForClient(): boolean {
		const logo = this.pendingLogo;
		return !!logo && !!this.#extra && !fitsClient(logo);
	}

	/** An icon file waits for Save that the client app cannot take: it keeps its own icon */
	get iconUnfitForClient(): boolean {
		const picked = this.pending('icon_url');
		return !!picked && !!this.#extra && !fitsClientIcon(picked);
	}

	/**
	 * Upload a background picture. It is stored on the server and becomes
	 * the field's value, saved with the next Save; the picture kind is set
	 * to Picture with it.
	 */
	uploadBackground(
		file: File,
		urlField: keyof AppearanceValues & string,
		typeField: keyof AppearanceValues & string,
		onProgress?: (p: number) => void
	): Promise<unknown> {
		const job = (async () => {
			const r = await uploadBackground(file, '', session.raw?.csrf_token ?? '', onProgress);
			const values = this.draft.values as Record<string, unknown>;
			values[urlField] = r.url;
			values[typeField] = 'image';
		})();
		this.#track(job);
		return job;
	}

	/** Upload a slide's picture; it becomes the slide's picture address */
	uploadSlide(file: File, index: number): Promise<unknown> {
		const job = (async () => {
			const r = await uploadBackground(file, '', session.raw?.csrf_token ?? '');
			const slide = this.draft.values.login_slides[index];
			if (slide) slide.image_url = r.url;
		})();
		this.#track(job);
		return job;
	}

	#track(job: Promise<unknown>): void {
		this.#uploads.add(job);
		this.uploading = this.#uploads.size;
		void job
			.finally(() => {
				this.#uploads.delete(job);
				this.uploading = this.#uploads.size;
			})
			.catch(() => undefined);
	}

	/** Save: waits for uploads, checks the values, uploads a waiting logo, sends the appearance and the tab's own part */
	async save(): Promise<boolean> {
		if (this.waiting || this.draft.busy) return false;
		if (this.#uploads.size) {
			this.waiting = true;
			try {
				await Promise.allSettled([...this.#uploads]);
			} finally {
				this.waiting = false;
			}
		}
		return saveAndConfirm(this.draft, (changes) => this.#send(changes));
	}

	/** What the client app's part takes from the appearance's changed fields (MergedClient) */
	async #merged(changes: Change[]): Promise<MergedClient> {
		const out: MergedClient = {};
		if (!this.#extra) return out;
		const changed = (field: string) => changes.some((c) => c.field === field);
		const values = this.draft.values;
		if (changed('app_name')) out.company_name = String(values.app_name ?? '').trim();
		if (changed('colors.accent_blue')) out.accent_color = String(values['colors.accent_blue'] ?? '').trim();
		const logo = this.pendingLogo;
		// A file picked before the logo became a text, an icon or SVG code is no logo of the brand
		if (logo && fitsClient(logo) && values.logo_type === 'image')
			out.logo = logoFromDataUrl(await readDataUrl(logo), logo.type);
		// The logo was a picture and is none any more (NeoDesk's own, a text, an
		// icon or SVG code again): the client app loses its logo too, when it has
		// one. There is no other place to remove it
		else if (
			changed('logo_type') &&
			this.draft.loaded.logo_type === 'image' &&
			values.logo_type !== 'image' &&
			values[`${this.#extra.prefix}logo`]
		)
			out.clear_logo = true;
		const picked = this.pending('icon_url');
		if (picked && fitsClientIcon(picked)) out.icon = logoFromDataUrl(await readDataUrl(picked), picked.type);
		// Remove picture and Save: the client app loses the icon too, when it has one
		else if (!picked && changed('icon_url') && !values.icon_url && values[`${this.#extra.prefix}icon`])
			out.clear_icon = true;
		return out;
	}

	async #send(changes: Change[]): Promise<void> {
		const prefix = this.#extra?.prefix;
		const own = (field: string) => !prefix || !field.startsWith(prefix);
		const merged = await this.#merged(changes);
		const extraChanged =
			!!prefix && (changes.some((c) => c.field.startsWith(prefix)) || Object.keys(merged).length > 0);
		const brandingChanged = changes.some((c) => own(c.field));
		// What the server would refuse, said at its row before anything is sent
		if (brandingChanged) {
			const problems = Object.entries(
				appearanceProblems(this.values, this.saved, { pendingLogo: !!this.pendingLogo })
			);
			this.#setRefused(
				problems.map(([field, key]) => [field, t(key)]),
				this.values
			);
			if (problems.length) throw new Error(t('settings.appearance.refused_summary'));
		}
		const problem = extraChanged
			? this.#extra?.check?.($state.snapshot(this.draft.values) as Record<string, unknown>, merged)
			: null;
		if (problem) throw new Error(problem);
		if (brandingChanged) {
			const values = this.values;
			let next = values;
			for (const field of PICTURE_FIELDS) {
				const file = this.pending(field);
				if (!file) continue;
				const url = await uploadLogo(file, field);
				next = { ...next, [field]: url };
				(this.draft.values as Record<string, unknown>)[field] = url;
			}
			const payload: Record<string, unknown> = brandingPayload(next);
			if (this.draft.isChanged('branding_mode')) payload.branding_mode = this.draft.values.branding_mode;
			let resp;
			try {
				resp = await saveBranding(payload);
			} catch (err) {
				const fields = refusedFields(err);
				if (!fields.length) throw err;
				this.#setRefused(fields, next);
				throw new Error(t('settings.appearance.refused_summary'), { cause: err });
			}
			this.readability = resp.readability;
			this.canHidePoweredBy = !!resp.can_hide_powered_by;
			this.files = {};
			Object.assign(this.draft.values, NO_UPLOADS);
			applyToConsole(inEffect(payload, resp.mode, this.canHidePoweredBy), resp.revision);
			// Saved: if the tab's own part fails next, these are not unsaved any more
			const saved: Record<string, unknown> = {};
			for (const [k, v] of Object.entries($state.snapshot(this.draft.values))) if (own(k)) saved[k] = v;
			this.draft.loaded = { ...this.draft.loaded, ...saved } as AppearanceValues;
		}
		if (extraChanged && this.#extra) {
			const part = this.#extra.prefix;
			const pick = (o: Record<string, unknown>) =>
				Object.fromEntries(Object.entries(o).filter(([k]) => k.startsWith(part)));
			await this.#extra.save(
				pick($state.snapshot(this.draft.values) as Record<string, unknown>),
				pick(this.draft.loaded as Record<string, unknown>),
				merged
			);
		}
	}
}

/**
 * What the console shows of saved settings, as the server puts them in
 * effect (inEffect in console/branding/mode.go): in NeoDesk mode NeoDesk's
 * branding with the theme that was saved (system for the custom theme); in
 * custom mode the settings, with
 * the "Powered by NeoDesk" line on whatever is stored unless this server
 * may hide it.
 */
function inEffect(
	payload: Record<string, unknown>,
	mode: BrandingMode,
	canHide: boolean
): Record<string, unknown> {
	if (mode !== 'custom') {
		// The custom theme is the hoster's colours: NeoDesk mode shows the system theme for it
		const theme_mode = payload.theme_mode === 'custom' ? 'system' : payload.theme_mode;
		return { ...brandingPayload(brandingFromServer({})), theme_mode };
	}
	return canHide ? payload : { ...payload, show_powered_by: 'true', agent_show_powered_by: 'true' };
}

/** The fields and reasons of a refused save ({fields: [{field, message}]}) */
function refusedFields(err: unknown): [string, string][] {
	if (!(err instanceof ApiError) || !err.data || typeof err.data !== 'object') return [];
	const list = (err.data as { fields?: unknown }).fields;
	if (!Array.isArray(list)) return [];
	return list.flatMap((x: unknown) => {
		const f = x as { field?: unknown; message?: unknown };
		return typeof f.field === 'string' && typeof f.message === 'string'
			? [[f.field, f.message] as [string, string]]
			: [];
	});
}

/** The sidebar, the tab title, the theme and branding.css follow what was saved */
export function applyToConsole(
	p: Record<string, unknown>,
	revision: string | number | null | undefined
): void {
	const rev = encodeURIComponent(String(revision ?? Date.now()));
	for (const el of document.querySelectorAll<HTMLLinkElement>('link[href*="/css/branding.css"]')) {
		const href = el.getAttribute('href') ?? '';
		el.setAttribute('href', `${href.split('?')[0]}?v=${rev}`);
	}
	const icon = document.querySelector<HTMLLinkElement>('link[rel="icon"]');
	if (icon) icon.setAttribute('href', `${(icon.getAttribute('href') ?? '').split('?')[0]}?v=${rev}`);
	const raw = session.raw;
	const name = String(p.app_name || 'NeoDesk');
	session.appName = name;
	if (raw) {
		session.raw = {
			...raw,
			branding: {
				...raw.branding,
				app_name: name,
				theme_mode: String(p.theme_mode ?? 'system'),
				logo_type: String(p.logo_type ?? 'default'),
				logo_icon: String(p.logo_icon ?? ''),
				logo_svg: String(p.logo_svg ?? ''),
				logo_url: String(p.logo_url ?? ''),
				logo_dark_url: String(p.logo_dark_url ?? ''),
				logo_text: String(p.logo_text ?? ''),
				logo_text_accent: String(p.logo_text_accent ?? ''),
				footer_text: String(p.footer_text ?? ''),
				show_powered_by: p.show_powered_by !== 'false',
				revision: revision ?? raw.branding.revision
			}
		};
	}
	theme.consoleMode = String(p.theme_mode ?? 'system');
	applyTheme();
}
