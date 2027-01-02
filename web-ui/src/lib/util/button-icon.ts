/**
 * The icon of a single sign-on button (button_icon of the OIDC and SAML
 * settings and of their sign-in status): a data URL of an SVG, PNG or
 * WebP image. The server (auth.NormalizeButtonIcon) checks the bytes and
 * names the type; this side checks the same before a save, for a quick
 * answer, and draws only data URLs of those types.
 */
import { toBase64 } from './bytes.ts';

/** The largest icon, as the server's MaxButtonIconBytes */
export const BUTTON_ICON_MAX = 64_000;

/** What the file picker offers */
export const BUTTON_ICON_TYPES = ['image/svg+xml', 'image/png', 'image/webp'] as const;

const SHAPE = /^data:image\/(svg\+xml|png|webp);base64,[A-Za-z0-9+/]+={0,2}$/;

/** The icon to draw: a data URL of one of the types, '' for anything else */
export function buttonIconSrc(value: unknown): string {
	return typeof value === 'string' && SHAPE.test(value) ? value : '';
}

/** The type of an icon by its first bytes, '' when it is none of them */
export function buttonIconType(bytes: Uint8Array): string {
	const ascii = (from: number, to: number) => String.fromCharCode(...bytes.subarray(from, to));
	if (bytes.length >= 8 && ascii(0, 8) === '\x89PNG\r\n\x1a\n') return 'image/png';
	if (bytes.length >= 16 && ascii(0, 4) === 'RIFF' && ascii(8, 12) === 'WEBP') return 'image/webp';
	// The decoder drops a byte order mark
	const text = new TextDecoder('utf-8').decode(bytes.subarray(0, 4096));
	return /^\s*(<\?xml[^>]*>\s*)?(<!--[\s\S]*?-->\s*)*<svg[\s>]/i.test(text) ? 'image/svg+xml' : '';
}

/** A picked file as an icon: its data URL, or why it can't be one */
export async function readButtonIcon(
	file: Blob
): Promise<{ value: string; problem: '' } | { value: ''; problem: 'size' | 'type' }> {
	if (file.size > BUTTON_ICON_MAX) return { value: '', problem: 'size' };
	const bytes = new Uint8Array(await file.arrayBuffer());
	const type = buttonIconType(bytes);
	if (!type || bytes.length === 0) return { value: '', problem: 'type' };
	return { value: `data:${type};base64,${toBase64(bytes)}`, problem: '' };
}
