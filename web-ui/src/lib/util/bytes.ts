/** Byte arrays: joining them, and base64 */

export function concat(parts: readonly Uint8Array[]): Uint8Array<ArrayBuffer> {
	const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
	let at = 0;
	for (const p of parts) {
		out.set(p, at);
		at += p.length;
	}
	return out;
}

/** Throws on text that is no base64 */
export function fromBase64(text: string): Uint8Array<ArrayBuffer> {
	const raw = atob(text);
	const out = new Uint8Array(raw.length);
	for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
	return out;
}

export function toBase64(bytes: Uint8Array): string {
	let raw = '';
	for (const b of bytes) raw += String.fromCharCode(b);
	return btoa(raw);
}
