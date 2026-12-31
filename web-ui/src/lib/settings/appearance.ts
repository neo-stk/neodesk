/**
 * Settings › Appearance without a DOM: the stored appearance as the form
 * holds it, and back as the server takes it (old settings.js
 * populateBrandingForm / collectBrandingData), plus the preview's colour
 * helpers.
 */
import { LIMITS } from '#lib/limits.ts';
import { pick } from '#lib/util/lists.ts';

export const COLOR_GROUPS = [
	{
		legend: 'branding.colors_backgrounds',
		colors: [
			['bg_primary', 'color_bg'],
			['bg_secondary', 'color_bg_subtle'],
			['bg_tertiary', 'color_hover'],
			['bg_elevated', 'color_float']
		]
	},
	{
		legend: 'branding.colors_text',
		colors: [
			['text_primary', 'color_text'],
			['text_secondary', 'color_text_muted']
		]
	},
	{
		legend: 'settings.appearance.colors_accents',
		colors: [
			['accent_blue', 'color_accent'],
			['accent_green', 'color_success'],
			['accent_red', 'color_danger'],
			['accent_yellow', 'color_warning'],
			['accent_purple', 'color_info']
		]
	},
	{
		legend: 'settings.appearance.colors_lines',
		colors: [
			['border_primary', 'color_border'],
			['border_secondary', 'color_rule']
		]
	}
] as const;

export type ColorKey = (typeof COLOR_GROUPS)[number]['colors'][number][0];
export const COLOR_KEYS: readonly ColorKey[] = COLOR_GROUPS.flatMap((g) => g.colors.map((c) => c[0]));

export type ThemeMode = 'system' | 'light' | 'dark' | 'custom';
export type LogoType = 'default' | 'text' | 'icon' | 'svg' | 'image';
export type BgType = 'none' | 'inherit' | 'color' | 'gradient' | 'image';
export type PromoMode = 'classic' | 'single' | 'slides';

export interface Slide {
	id: string;
	slide_key: string;
	image_url: string;
	title: string;
	body: string;
	overlay: number;
}

export const MAX_SLIDES = 10;

export const DEFAULT_SLIDES: readonly Slide[] = ['free', 'remote', 'secure', 'platforms'].map((key) => ({
	id: key,
	slide_key: key,
	image_url: `/img/login-slides/${key}.jpg`,
	title: '',
	body: '',
	overlay: 45
}));

export interface BrandingValues {
	app_name: string;
	app_description: string;
	logo_type: LogoType;
	logo_icon: string;
	logo_svg: string;
	logo_url: string;
	logo_text: string;
	logo_text_accent: string;
	/** The pictures of a custom branding next to the logo, uploads like the logo (PICTURES) */
	logo_dark_url: string;
	icon_url: string;
	mail_logo_url: string;
	font_heading: string;
	font_body: string;
	colors: Record<ColorKey, string>;
	theme_mode: ThemeMode;
	bg_type: BgType;
	bg_color: string;
	bg_gradient: string;
	bg_image_url: string;
	bg_blur: number;
	bg_overlay: number;
	bg_size: string;
	login_title: string;
	login_subtitle: string;
	login_promo_mode: PromoMode;
	login_slides: Slide[];
	login_bg_type: BgType;
	login_bg_color: string;
	login_bg_gradient: string;
	login_bg_image_url: string;
	login_bg_overlay: number;
	agent_bg_type: BgType;
	agent_bg_color: string;
	agent_bg_gradient: string;
	agent_bg_image_url: string;
	agent_show_powered_by: boolean;
	rdclient_bg_type: BgType;
	rdclient_bg_color: string;
	rdclient_bg_gradient: string;
	rdclient_bg_image_url: string;
	rdclient_bg_overlay: number;
	rdclient_bg_size: string;
	footer_text: string;
	show_powered_by: boolean;
	custom_css: string;
}

const s = (v: unknown, fallback = ''): string =>
	v === null || v === undefined || v === '' ? fallback : String(v);
const n = (v: unknown, fallback: number): number => {
	const x = Number(v);
	return v === '' || v === null || v === undefined || !Number.isFinite(x) ? fallback : x;
};
const BG4: readonly BgType[] = ['none', 'color', 'gradient', 'image'];
const BG_LOGIN: readonly BgType[] = ['inherit', 'none', 'color', 'gradient', 'image'];
const HEX = /^#[0-9a-fA-F]{6}$/;
/** A colour the form takes: #rgb or #rrggbb */
const HEX_COLOR = /^#(?:[0-9a-f]{3}|[0-9a-f]{6})$/i;

export function isHex(v: string): boolean {
	return HEX.test(v.trim());
}

/** The stored appearance as the form holds it */
export function brandingFromServer(d: Record<string, unknown>): BrandingValues {
	const colorsIn = d.colors && typeof d.colors === 'object' ? (d.colors as Record<string, unknown>) : {};
	const colors = Object.fromEntries(COLOR_KEYS.map((k) => [k, s(colorsIn[k])])) as Record<ColorKey, string>;
	const rawSlides = Array.isArray(d.login_slides) ? (d.login_slides as Record<string, unknown>[]) : [];
	const slides = rawSlides.length
		? rawSlides.slice(0, MAX_SLIDES).map((x, i) => ({
				id: s(x.id, `slide-${i + 1}`),
				slide_key: s(x.slide_key),
				image_url: s(x.image_url),
				title: s(x.title),
				body: s(x.body),
				overlay: n(x.overlay, 45)
			}))
		: DEFAULT_SLIDES.map((x) => ({ ...x }));
	const mode = d.theme_mode === 'auto' ? 'dark' : d.theme_mode;
	return {
		app_name: s(d.app_name),
		app_description: s(d.app_description),
		logo_type: pick(d.logo_type, ['default', 'text', 'icon', 'svg', 'image'], 'default'),
		logo_icon: s(d.logo_icon, 'dns'),
		logo_svg: s(d.logo_svg),
		logo_url: s(d.logo_url),
		logo_text: s(d.logo_text),
		logo_text_accent: s(d.logo_text_accent),
		logo_dark_url: s(d.logo_dark_url),
		icon_url: s(d.icon_url),
		mail_logo_url: s(d.mail_logo_url),
		font_heading: s(d.font_heading),
		font_body: s(d.font_body),
		colors,
		theme_mode: pick(mode, ['system', 'light', 'dark', 'custom'], 'system'),
		bg_type: pick(d.bg_type, BG4, 'none'),
		bg_color: s(d.bg_color),
		bg_gradient: s(d.bg_gradient),
		bg_image_url: s(d.bg_image_url),
		bg_blur: n(d.bg_blur, 0),
		bg_overlay: n(d.bg_overlay, 0),
		bg_size: s(d.bg_size, 'cover'),
		login_title: s(d.login_title),
		login_subtitle: s(d.login_subtitle),
		login_promo_mode: pick(d.login_promo_mode, ['classic', 'single', 'slides'], 'slides'),
		login_slides: slides,
		login_bg_type: pick(d.login_bg_type, BG_LOGIN, 'inherit'),
		login_bg_color: s(d.login_bg_color),
		login_bg_gradient: s(d.login_bg_gradient),
		login_bg_image_url: s(d.login_bg_image_url),
		login_bg_overlay: n(d.login_bg_overlay, 0),
		agent_bg_type: pick(d.agent_bg_type, BG4, 'none'),
		agent_bg_color: s(d.agent_bg_color),
		agent_bg_gradient: s(d.agent_bg_gradient),
		agent_bg_image_url: s(d.agent_bg_image_url),
		agent_show_powered_by: d.agent_show_powered_by !== 'false' && d.agent_show_powered_by !== false,
		rdclient_bg_type: pick(d.rdclient_bg_type, BG_LOGIN, 'inherit'),
		rdclient_bg_color: s(d.rdclient_bg_color),
		rdclient_bg_gradient: s(d.rdclient_bg_gradient),
		rdclient_bg_image_url: s(d.rdclient_bg_image_url),
		rdclient_bg_overlay: n(d.rdclient_bg_overlay, 0),
		rdclient_bg_size: s(d.rdclient_bg_size, 'cover'),
		footer_text: s(d.footer_text),
		show_powered_by: d.show_powered_by !== 'false' && d.show_powered_by !== false,
		custom_css: s(d.custom_css)
	};
}

/**
 * The appearance as the fields of a settings draft: one field per setting,
 * each colour its own ("colors.accent_blue"), so the save bar names what
 * changed. The slides stay one field, a list.
 */
export type FlatBranding = Omit<BrandingValues, 'colors'> & { [K in `colors.${ColorKey}`]: string };

export function flatBranding(v: BrandingValues): FlatBranding {
	const { colors, ...rest } = v;
	const out = { ...rest } as FlatBranding;
	for (const k of COLOR_KEYS) out[`colors.${k}`] = colors[k] ?? '';
	return out;
}

const BRANDING_KEYS = Object.keys(brandingFromServer({})).filter((k) => k !== 'colors') as Exclude<
	keyof BrandingValues,
	'colors'
>[];

/** The draft's fields back into the appearance; fields of the draft that are no appearance setting are left out */
export function nestBranding(flat: Partial<FlatBranding> & Record<string, unknown>): BrandingValues {
	const out = {} as Record<string, unknown>;
	for (const k of BRANDING_KEYS) out[k] = flat[k];
	out.colors = Object.fromEntries(COLOR_KEYS.map((k) => [k, flat[`colors.${k}`] ?? '']));
	return out as unknown as BrandingValues;
}

/** The slides by what people recognise them by: the title, the built-in slide's name, or the picture's file name */
export function slideNames(slides: readonly Slide[]): string[] {
	return slides.map((s) => s.title.trim() || s.slide_key || s.image_url.split('/').pop() || s.id);
}

/** What POST /api/settings/branding takes: the old page's flat keys, numbers and switches as strings */
export function brandingPayload(v: BrandingValues): Record<string, unknown> {
	const colors: Record<string, string> = {};
	for (const k of COLOR_KEYS) {
		const c = (v.colors[k] ?? '').trim();
		if (HEX_COLOR.test(c)) colors[k] = c;
	}
	return {
		app_name: v.app_name || 'NeoDesk',
		app_description: v.app_description.trim(),
		logo_type: v.logo_type,
		logo_icon: v.logo_icon || 'dns',
		logo_svg: v.logo_svg,
		logo_url: v.logo_url,
		logo_text: v.logo_text,
		logo_text_accent: v.logo_text_accent,
		logo_dark_url: v.logo_dark_url,
		icon_url: v.icon_url,
		mail_logo_url: v.mail_logo_url,
		font_heading: v.font_heading,
		font_body: v.font_body,
		colors,
		theme_mode: v.theme_mode,
		bg_type: v.bg_type,
		bg_color: v.bg_color.trim(),
		bg_gradient: v.bg_gradient.trim(),
		bg_image_url: v.bg_image_url.trim(),
		bg_blur: String(v.bg_blur),
		bg_overlay: String(v.bg_overlay),
		bg_size: v.bg_size || 'cover',
		login_bg_type: v.login_bg_type,
		login_bg_color: v.login_bg_color.trim(),
		login_bg_gradient: v.login_bg_gradient.trim(),
		login_bg_image_url: v.login_bg_image_url.trim(),
		login_bg_overlay: String(v.login_bg_overlay),
		login_title: v.login_title.trim(),
		login_subtitle: v.login_subtitle.trim(),
		login_promo_mode: v.login_promo_mode,
		login_slides: v.login_slides.slice(0, MAX_SLIDES).map((x, i) => ({
			id: x.id || `slide-${i + 1}`,
			slide_key: x.slide_key,
			order: i,
			image_url: x.image_url.trim(),
			title: x.title.trim(),
			body: x.body.trim(),
			overlay: String(x.overlay)
		})),
		agent_bg_type: v.agent_bg_type,
		agent_bg_color: v.agent_bg_color.trim(),
		agent_bg_gradient: v.agent_bg_gradient.trim(),
		agent_bg_image_url: v.agent_bg_image_url.trim(),
		agent_show_powered_by: v.agent_show_powered_by ? 'true' : 'false',
		rdclient_bg_type: v.rdclient_bg_type,
		rdclient_bg_color: v.rdclient_bg_color.trim(),
		rdclient_bg_gradient: v.rdclient_bg_gradient.trim(),
		rdclient_bg_image_url: v.rdclient_bg_image_url.trim(),
		rdclient_bg_overlay: String(v.rdclient_bg_overlay),
		rdclient_bg_size: v.rdclient_bg_size || 'cover',
		footer_text: v.footer_text.trim(),
		show_powered_by: v.show_powered_by ? 'true' : 'false',
		custom_css: v.custom_css
	};
}

/**
 * The logo icons to pick from: names the console's icon font has (the font
 * is a subset, scripts/icon-names.ts), so each draws its symbol.
 */
export const LOGO_ICONS: readonly string[] = [
	'dns',
	'cloud',
	'security',
	'shield',
	'verified_user',
	'support_agent',
	'desktop_windows',
	'devices',
	'monitor',
	'router',
	'storage',
	'settings_ethernet',
	'cell_tower',
	'home',
	'business',
	'workspaces',
	'apps',
	'dashboard',
	'lock',
	'key',
	'language',
	'build',
	'code',
	'terminal',
	'developer_board',
	'electrical_services',
	'favorite',
	'volunteer_activism'
];

const GRADIENT = /^(?:repeating-)?(?:linear|radial|conic)-gradient\(.+\)$/i;
/** What the server keeps of a colour or gradient (sanitizeCSSColorValue) */
const GRADIENT_CHARS = /^[A-Za-z0-9\s#%.,()/-]*$/;
// eslint-disable-next-line no-control-regex -- control characters are what it looks for
const CONTROL = /[\x00-\x1f\x7f]/;

/** Why a picture address is refused: the server's check (validateBrandingURL), and only this server's pictures load (img-src 'self') */
function addressProblem(url: string): string | null {
	const u = url.trim();
	if (!u) return null;
	if (u.startsWith('/') && !u.startsWith('//')) {
		return u.includes('..') || CONTROL.test(u) ? 'refused_address' : null;
	}
	return /^https?:\/\/[^/]/i.test(u) ? 'refused_outside_address' : 'refused_address';
}

/**
 * The values a save would refuse, by field ("bg_color", "colors.accent_blue",
 * "login_slides.1.image_url"), each with the key of its reason: what the
 * server would otherwise clean or drop without a word (server:
 * branding.CheckSettings), and a logo kind without its content. Only what
 * the form shows is checked, and a value that is still the saved one
 * passes, as on the server. SVG code and custom CSS are left to the server.
 */
export function appearanceProblems(
	v: BrandingValues,
	saved: BrandingValues,
	opts: { pendingLogo: boolean }
): Record<string, string> {
	const out: Record<string, string> = {};
	const refuse = (field: string, reason: string | null) => {
		if (reason) out[field] = `settings.appearance.${reason}`;
	};
	const changed = (a: string, b: string | undefined) => a.trim() !== (b ?? '').trim();

	// The accent colour is the brand's (Settings › Branding) and applies in
	// every theme; the other colours only with the custom one
	for (const k of COLOR_KEYS) {
		if (v.theme_mode !== 'custom' && k !== 'accent_blue') continue;
		const c = (v.colors[k] ?? '').trim();
		if (c && !HEX_COLOR.test(c) && changed(c, saved.colors[k])) refuse(`colors.${k}`, 'refused_color');
	}
	const backgrounds = [
		['bg_type', 'bg_color', 'bg_gradient', 'bg_image_url'],
		['login_bg_type', 'login_bg_color', 'login_bg_gradient', 'login_bg_image_url'],
		['agent_bg_type', 'agent_bg_color', 'agent_bg_gradient', 'agent_bg_image_url'],
		['rdclient_bg_type', 'rdclient_bg_color', 'rdclient_bg_gradient', 'rdclient_bg_image_url']
	] as const;
	for (const [typeKey, colorKey, gradientKey, urlKey] of backgrounds) {
		if (typeKey === 'login_bg_type' && v.login_promo_mode === 'slides') continue;
		const type = v[typeKey];
		const color = v[colorKey].trim();
		const gradient = v[gradientKey].trim();
		if (type === 'color' && color && !HEX_COLOR.test(color) && changed(color, saved[colorKey])) {
			refuse(colorKey, 'refused_color');
		}
		const badGradient = !GRADIENT.test(gradient) || !GRADIENT_CHARS.test(gradient) || gradient.length > 400;
		if (type === 'gradient' && gradient && badGradient && changed(gradient, saved[gradientKey])) {
			refuse(gradientKey, 'refused_gradient');
		}
		if (type === 'image' && changed(v[urlKey], saved[urlKey])) refuse(urlKey, addressProblem(v[urlKey]));
	}
	if (v.login_promo_mode === 'slides') {
		v.login_slides.forEach((slide, i) =>
			refuse(`login_slides.${i}.image_url`, addressProblem(slide.image_url))
		);
	}
	switch (v.logo_type) {
		case 'text':
			if (!v.logo_text.trim()) refuse('logo_text', 'refused_logo_text');
			break;
		case 'svg':
			if (!v.logo_svg.trim()) refuse('logo_svg', 'refused_logo_svg');
			break;
		case 'image':
			if (!v.logo_url.trim() && !opts.pendingLogo) refuse('logo_url', 'refused_logo_image');
			else if (changed(v.logo_url, saved.logo_url)) refuse('logo_url', addressProblem(v.logo_url));
			break;
		case 'icon':
			if (!LOGO_ICONS.includes(v.logo_icon.trim())) refuse('logo_icon', 'refused_icon');
			break;
	}
	return out;
}

/** The value at a field path of the form ("colors.accent_blue", "login_slides.1.image_url") */
export function valueAt(values: unknown, path: string): unknown {
	let at: unknown = values;
	for (const part of path.split('.')) {
		if (at === null || typeof at !== 'object') return undefined;
		at = (at as Record<string, unknown>)[part];
	}
	return at;
}

/** The colours a palette (light, dark, or the console's own for system) gives the custom fields */
export function paletteColors(
	palette: Record<string, string> | null | undefined
): Partial<Record<ColorKey, string>> {
	const out: Partial<Record<ColorKey, string>> = {};
	for (const k of COLOR_KEYS) {
		const c = palette?.[k];
		if (c) out[k] = c;
	}
	return out;
}

function rgb(hex: string): [number, number, number] | null {
	const m = /^#?([0-9a-f]{6})$/i.exec(String(hex || '').trim());
	if (!m || !m[1]) return null;
	const v = parseInt(m[1], 16);
	return [(v >> 16) & 255, (v >> 8) & 255, v & 255];
}

/** Relative luminance (WCAG) of a hex colour, null for anything else */
export function luminance(hex: string): number | null {
	const c = rgb(hex);
	if (!c) return null;
	const [r, g, b] = c.map((x) => {
		const v = x / 255;
		return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4);
	}) as [number, number, number];
	return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

/** Black or white, whichever reads better on the colour */
export function textOn(hex: string): string {
	const l = luminance(hex);
	if (l === null) return '';
	return (l + 0.05) / 0.05 >= 1.05 / (l + 0.05) ? '#000000' : '#ffffff';
}

/** The second surface of the built-in themes (tokens.css), where a palette names none */
const SURFACE = { light: '#f3f4f4', dark: '#1b1e1e' };

/**
 * A brand accent as the light or the dark theme shows it, for the
 * previews: the colour itself when it has 4.5:1 as text on the theme's
 * second surface, else the nearest shade that has, mixed toward black on
 * the light theme and toward white on the dark one in twentieths. The
 * server does the same for the console (readableAccent in
 * console/branding/css.go); the custom theme shows the colour as it is.
 */
export function readableAccent(accent: string, dark: boolean, surface = ''): string {
	const from = rgb(accent.trim());
	const ground = luminance(isHex(surface) ? surface.trim() : dark ? SURFACE.dark : SURFACE.light);
	if (!from || ground === null) return accent;
	const toward = dark ? 255 : 0;
	for (let step = 0; step < 20; step++) {
		const shade =
			'#' +
			from
				.map((v) =>
					Math.floor(v + ((toward - v) * step) / 20 + 0.5)
						.toString(16)
						.padStart(2, '0')
				)
				.join('');
		const l = luminance(shade) ?? 0;
		if ((Math.max(l, ground) + 0.05) / (Math.min(l, ground) + 0.05) >= 4.5) return shade;
	}
	return dark ? '#ffffff' : '#000000';
}

/** A font family for CSS: quotes taken out, the console font after it */
export function fontStack(family: string): string {
	const f = family.replace(/["'\\;{}<>]/g, '').trim();
	return f ? `"${f}", var(--font)` : '';
}

/** Logo and background checks the old page made before uploading */
export const LOGO_TYPES = ['image/png', 'image/jpeg', 'image/gif', 'image/webp', 'image/svg+xml'];
export const LOGO_MAX = LIMITS.brandingLogoBytes;

/**
 * The pictures of the branding that upload through the logo's address
 * (?for=), each with the field that names the file waiting for Save and
 * the types the server takes (branding.AcceptPicture), all under LOGO_MAX.
 */
export const PICTURES = {
	logo_url: { upload: 'logoUpload', types: LOGO_TYPES },
	logo_dark_url: { upload: 'logoDarkUpload', types: LOGO_TYPES },
	icon_url: { upload: 'iconUpload', types: ['image/png', 'image/svg+xml'] },
	mail_logo_url: { upload: 'mailLogoUpload', types: ['image/png', 'image/jpeg', 'image/gif'] }
} as const;
export type PictureField = keyof typeof PICTURES;
export const PICTURE_FIELDS = Object.keys(PICTURES) as PictureField[];

/** The branding mode (console/branding/storage.md): NeoDesk's own, or the hoster's */
export type BrandingMode = 'neodesk' | 'custom';
export const BG_TYPES = ['image/png', 'image/jpeg', 'image/gif', 'image/webp'];
export const BG_MAX = LIMITS.brandingBackgroundBytes;

export function fileProblem(
	file: { size: number; type: string },
	types: readonly string[],
	max: number
): 'size' | 'type' | null {
	if (file.size > max) return 'size';
	if (!types.includes(file.type)) return 'type';
	return null;
}
