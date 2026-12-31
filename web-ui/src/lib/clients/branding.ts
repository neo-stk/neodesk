/**
 * Client app branding without a DOM: the accent colour checks, the text
 * colour that reads on it, the logo file checks and what the save sends.
 * Tested in tests/unit/clients/branding.test.ts.
 */

import type { BrandingIcon, BrandingInput, BrandingLogo } from '#lib/api/clientBranding.ts';
import { fileProblem, textOn } from '#lib/settings/appearance.ts';

export const DEFAULT_ACCENT = '#4f6ef7';
export const MAX_LOGO = 512 * 1024;
export const LOGO_TYPES = ['image/png', 'image/jpeg', 'image/jpg', 'image/webp'];
/** The client app's icon: a PNG, at most as large as the logo */
export const MAX_ICON = MAX_LOGO;

const HEX = /^#([0-9a-f]{3}|[0-9a-f]{6})$/i;

export function isHex(value: string): boolean {
	return HEX.test(value.trim());
}

/** #abc → #aabbcc, lower case */
export function expandHex(value: string): string {
	const c = value.trim().toLowerCase();
	return c.length === 4 ? `#${c[1]}${c[1]}${c[2]}${c[2]}${c[3]}${c[3]}` : c;
}

/** The preview button: the accent (or the default while the field is not a colour) and black or white text, whichever reads better */
export function buttonColors(accent: string): { background: string; text: string } {
	const background = isHex(accent) ? expandHex(accent) : DEFAULT_ACCENT;
	return { background, text: textOn(background) };
}

/** What keeps a picked file from being the client app's logo: 512 KiB at most, PNG, JPEG or WebP; null when nothing does */
export function checkLogo(file: { size: number; type: string }): 'size' | 'type' | null {
	return file.size <= 0 ? 'size' : fileProblem(file, LOGO_TYPES, MAX_LOGO);
}

/** Whether a picked icon file can be the client app's icon: a PNG of at most 512 KiB */
export function fitsClientIcon(file: { size: number; type: string }): boolean {
	return file.size > 0 && fileProblem(file, ['image/png'], MAX_ICON) === null;
}

/** A data: URL from FileReader into what the server stores */
export function logoFromDataUrl(dataUrl: string, type: string): { mime: string; data_base64: string } {
	const comma = dataUrl.indexOf(',');
	const mime = type.toLowerCase() === 'image/jpg' ? 'image/jpeg' : type.toLowerCase();
	return { mime, data_base64: comma >= 0 ? dataUrl.slice(comma + 1) : dataUrl };
}

/** What an <img> shows for a logo: its data, or its URL when it is on this server */
export function logoSrc(logo: Partial<BrandingLogo> | null | undefined): string {
	if (!logo) return '';
	if (logo.data_base64 && logo.mime && /^image\/(png|jpeg|webp)$/.test(logo.mime))
		return `data:${logo.mime};base64,${logo.data_base64}`;
	const url = logo.url ?? '';
	// Same-origin paths only: the console's CSP allows images from itself and data: URLs
	return url.startsWith('/') && !url.startsWith('//') ? url : '';
}

export interface BrandingValues {
	company_name: string;
	support_contact: string;
	phone: string;
	email: string;
	website: string;
	accent_color: string;
	logo: Partial<BrandingLogo> | null;
	clearLogo: boolean;
	icon?: Partial<BrandingIcon> | null;
	clearIcon?: boolean;
}

/** The save's body: trimmed text, and the logo and the icon as they are now (kept, new or removed) */
export function brandingPayload(v: BrandingValues): BrandingInput {
	const out: BrandingInput = {
		company_name: v.company_name.trim(),
		phone: v.phone.trim(),
		email: v.email.trim(),
		website: v.website.trim(),
		support_contact: v.support_contact.trim(),
		accent_color: v.accent_color.trim()
	};
	if (v.clearLogo) out.clear_logo = true;
	else if (v.logo && (v.logo.data_base64 || v.logo.url)) {
		out.logo = {
			mime: v.logo.mime ?? '',
			...(v.logo.data_base64 ? { data_base64: v.logo.data_base64 } : {}),
			...(v.logo.url ? { url: v.logo.url } : {})
		};
	}
	if (v.clearIcon) out.clear_icon = true;
	else if (v.icon?.data_base64)
		out.icon = { mime: v.icon.mime || 'image/png', data_base64: v.icon.data_base64 };
	return out;
}

/** "Last saved" from the revision (milliseconds since 1970), or null when it never was */
export function savedAt(revision: string): Date | null {
	const ms = Number(revision);
	return Number.isFinite(ms) && ms > 1e12 ? new Date(ms) : null;
}
