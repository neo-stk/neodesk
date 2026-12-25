/**
 * The logic of the NeoPBX sheet: what is wrong before a save, and what a
 * save sends. The token is write-only: an empty field keeps the stored
 * one, unless the address moves to another server, which needs it again.
 */
import type { NeoPBXLink, NeoPBXLinkInput } from '#lib/api/neopbx.ts';

export interface LinkValues {
	url: string;
	token: string;
	enabled: boolean;
	matchEmail: boolean;
	/** An extension number by account id; '' for none */
	extensions: Record<string, string>;
}

/** The scheme, host and port of an address, in lower case; '' when it does not read. */
export function serverOf(url: string): string {
	try {
		return new URL(url.trim()).origin.toLowerCase();
	} catch {
		return '';
	}
}

/** Whether an extension number reads: 1 to 15 digits, or empty for none. */
export function extensionValid(number: string): boolean {
	return /^\d{0,15}$/.test(number.trim());
}

/** What is wrong, by field: address, token or extension. */
export function linkProblems(v: LinkValues, before: NeoPBXLink): Partial<Record<keyof LinkValues, string>> {
	const out: Partial<Record<keyof LinkValues, string>> = {};
	if (!Object.values(v.extensions).every(extensionValid)) out.extensions = 'extension';
	const url = v.url.trim();
	if (url && !/^https?:\/\/[^\s/?#]+[^\s?#]*$/i.test(url)) out.url = 'address';
	if (v.enabled && !url) out.url = 'address';
	const keeps = before.token_set && serverOf(url) === serverOf(before.url);
	if (v.enabled && !v.token.trim() && !keeps) out.token = 'token';
	return out;
}

/**
 * The body of a save: the token only when one was typed, the extensions
 * only when they changed (they replace the stored ones as a whole).
 */
export function linkBody(v: LinkValues, before: NeoPBXLink): NeoPBXLinkInput {
	const body: NeoPBXLinkInput = { url: v.url.trim(), enabled: v.enabled, match_email: v.matchEmail };
	if (v.token.trim()) body.token = v.token.trim();
	const extensions = Object.fromEntries(
		Object.entries(v.extensions)
			.map(([id, number]) => [id, number.trim()] as const)
			.filter(([, number]) => number)
	);
	const ids = Object.keys(extensions);
	if (
		ids.length !== Object.keys(before.extensions).length ||
		ids.some((id) => extensions[id] !== before.extensions[id])
	)
		body.extensions = extensions;
	return body;
}
