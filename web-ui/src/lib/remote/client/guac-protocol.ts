/**
 * The text form of the Guacamole protocol: an instruction is a list of
 * fields, each `length.value`, with ',' between them and ';' at the end. The
 * length counts Unicode characters.
 */

/** A Guacamole instruction: the opcode, then its arguments */
export type GuacamoleInstruction = string[];

/** The status codes of guacd's error instruction that the viewer tells apart */
export const GUAC_UNAUTHORIZED = 0x0301;
/** The answer to a stream the viewer has no use for */
export const GUAC_UNSUPPORTED = 0x0100;

/** Reads instructions from the text received so far */
export class GuacamoleParser {
	buffer = '';

	feed(data: string): GuacamoleInstruction[] {
		this.buffer += data;
		const output: GuacamoleInstruction[] = [];
		let offset = 0;
		while (offset < this.buffer.length) {
			const fields: string[] = [];
			let index = offset;
			let complete = false;
			while (index < this.buffer.length) {
				const dot = this.buffer.indexOf('.', index);
				if (dot < 0) break;
				const length = Number(this.buffer.slice(index, dot));
				if (!Number.isInteger(length) || length < 0) throw new Error('Invalid Guacamole field');
				const start = dot + 1;
				const end = fieldEnd(this.buffer, start, length);
				if (end >= this.buffer.length) break;
				const separator = this.buffer[end];
				fields.push(this.buffer.slice(start, end));
				index = end + 1;
				if (separator === ';') {
					complete = true;
					break;
				}
				if (separator !== ',') throw new Error('Invalid Guacamole separator');
			}
			if (!complete) break;
			output.push(fields);
			offset = index;
		}
		this.buffer = this.buffer.slice(offset);
		return output;
	}
}

/** The index after `length` Unicode characters from `start`, or the text's length when it holds fewer */
function fieldEnd(text: string, start: number, length: number): number {
	if (length >= text.length - start) return text.length;
	let end = start;
	for (let i = 0; i < length && end < text.length; i++) end += (text.codePointAt(end) ?? 0) > 0xffff ? 2 : 1;
	return end;
}

export function encodeInstruction(fields: unknown[]): string {
	return (
		fields
			.map((value) => {
				const text = String(value ?? '');
				return `${Array.from(text).length}.${text}`;
			})
			.join(',') + ';'
	);
}

/** The bytes of a stream; each blob is base64 of its own */
export function blobBytes(chunks: string[]): Uint8Array<ArrayBuffer> {
	const parts = chunks.map((chunk) => atob(chunk));
	const bytes = new Uint8Array(parts.reduce((sum, part) => sum + part.length, 0));
	let at = 0;
	for (const part of parts) for (let i = 0; i < part.length; i++) bytes[at++] = part.charCodeAt(i);
	return bytes;
}

/** How many bytes of a stream one blob carries: guacd takes no instruction over 32 KB */
const BLOB_BYTES = 6000;

/** Text as the blobs of a stream */
export function textBlobs(text: string): string[] {
	const bytes = new TextEncoder().encode(text);
	const blobs: string[] = [];
	for (let i = 0; i < bytes.length; i += BLOB_BYTES)
		blobs.push(btoa(Array.from(bytes.subarray(i, i + BLOB_BYTES), (b) => String.fromCharCode(b)).join('')));
	return blobs;
}
