/**
 * NeoDesk Viewer - inbound clipboard decode/apply
 * Handles RustDesk Clipboard / MultiClipboards (zstd, text/html/image).
 */
import { RDCompress } from './compress.ts';
import type { IClipboard } from './generated/protos.ts';

/** A clipboard entry from the device, decoded (decodeEntry) */
export interface RDClipboardDecoded {
	format: 'text' | 'html' | 'rtf' | 'image/png' | 'image/svg+xml';
	text?: string;
	html?: string;
	pngBlob?: Blob;
	svgText?: string;
}

/**
 * The bytes as Blob takes them: on an ArrayBuffer.
 * Decoded and inflated bytes always are; bytes on other memory go as a copy.
 */
function blobBytes(data: Uint8Array): Uint8Array<ArrayBuffer> {
	return isOnArrayBuffer(data) ? data : new Uint8Array(data);
}

function isOnArrayBuffer(data: Uint8Array): data is Uint8Array<ArrayBuffer> {
	return data.buffer instanceof ArrayBuffer;
}

/** err.message as the JS read it (undefined when there is none) */
function errorMessage(err: object): unknown {
	return 'message' in err ? err.message : undefined;
}

export const RDClipboard = {
	OWNER_FORMAT: 'dyn.com.rustdesk.owner',
	/**
	 * Largest clipboard entry taken from the device, after decompression:
	 * a 4K screenshot as RGBA (33 MB) fits, more is left out
	 */
	MAX_BYTES: 40_000_000,

	FORMAT: {
		Text: 0,
		Rtf: 1,
		Html: 2,
		ImageRgba: 21,
		ImagePng: 22,
		ImageSvg: 23,
		Special: 31
	},

	formatId(format: number | string | null | undefined): number {
		if (format == null) return RDClipboard.FORMAT.Text;
		if (typeof format === 'number') return format;
		const map: Record<string, number> = {
			Text: RDClipboard.FORMAT.Text,
			Rtf: RDClipboard.FORMAT.Rtf,
			Html: RDClipboard.FORMAT.Html,
			ImageRgba: RDClipboard.FORMAT.ImageRgba,
			ImagePng: RDClipboard.FORMAT.ImagePng,
			ImageSvg: RDClipboard.FORMAT.ImageSvg,
			Special: RDClipboard.FORMAT.Special
		};
		const id = map[format];
		return id != null ? id : RDClipboard.FORMAT.Text;
	},

	shouldSkipEntry(clipboard: IClipboard | null | undefined): boolean {
		if (!clipboard) return true;
		const fmt = RDClipboard.formatId(clipboard.format);
		if (fmt !== RDClipboard.FORMAT.Special) return false;
		const name = clipboard.specialName || '';
		return name === RDClipboard.OWNER_FORMAT;
	},

	normalizeContent(
		content: Uint8Array | ArrayBuffer | ArrayLike<number> | null | undefined
	): Uint8Array | null {
		if (!content) return null;
		if (content instanceof Uint8Array) return content;
		if (content instanceof ArrayBuffer) return new Uint8Array(content);
		if (content.length != null) return new Uint8Array(content);
		return null;
	},

	stripHtml(html: string | null | undefined): string {
		if (!html) return '';
		if (typeof DOMParser === 'undefined') return '';
		try {
			const doc = new DOMParser().parseFromString(html, 'text/html');
			return doc.body && doc.body.textContent ? doc.body.textContent : '';
		} catch {
			return '';
		}
	},

	extractRtfPlain(rtf: string): string {
		if (!rtf) return '';
		const plainMatch = rtf.match(/\\plain[\s\S]*?(?=\\par|\\cell|\\row|\\}|$)/i);
		if (plainMatch) {
			return plainMatch[0]
				.replace(/^\\plain\s*/i, '')
				.replace(/\\[a-z]+\d* ?/gi, '')
				.replace(/[{}]/g, '')
				.replace(/\s+/g, ' ')
				.trim();
		}
		return rtf
			.replace(/\\[a-z]+\d* ?/gi, '')
			.replace(/[{}]/g, '')
			.replace(/\s+/g, ' ')
			.trim();
	},

	rgbaToPngBlob(
		width: number | null | undefined,
		height: number | null | undefined,
		rgbaBytes: Uint8Array
	): Promise<Blob | null> {
		const w = Number(width) || 0;
		const h = Number(height) || 0;
		const expected = w * h * 4;
		if (!w || !h || rgbaBytes.length < expected) {
			return Promise.resolve(null);
		}

		return new Promise((resolve) => {
			try {
				const canvas =
					typeof OffscreenCanvas !== 'undefined'
						? new OffscreenCanvas(w, h)
						: document.createElement('canvas');
				canvas.width = w;
				canvas.height = h;
				// The two canvas kinds' getContext overloads do not combine: one call per kind
				const ctx = 'convertToBlob' in canvas ? canvas.getContext('2d') : canvas.getContext('2d');
				if (!ctx) {
					resolve(null);
					return;
				}
				const slice = rgbaBytes.subarray(0, expected);
				const imgData = new ImageData(new Uint8ClampedArray(slice), w, h);
				ctx.putImageData(imgData, 0, 0);

				if ('convertToBlob' in canvas) {
					canvas
						.convertToBlob({ type: 'image/png' })
						.then(resolve)
						.catch(() => resolve(null));
					return;
				}
				canvas.toBlob((blob) => resolve(blob), 'image/png');
			} catch {
				resolve(null);
			}
		});
	},

	/**
	 * @param clipboard - protobuf Clipboard
	 */
	async decodeEntry(
		clipboard: IClipboard | null | undefined,
		report?: { tooLarge: boolean }
	): Promise<RDClipboardDecoded | null> {
		if (!clipboard || RDClipboard.shouldSkipEntry(clipboard)) return null;

		let bytes = RDClipboard.normalizeContent(clipboard.content);
		if (!bytes || !bytes.length) return null;

		const needsDecompress = !!clipboard.compress || RDCompress.isZstdMagic(bytes);
		if (!needsDecompress && bytes.length > RDClipboard.MAX_BYTES) {
			if (report) report.tooLarge = true;
			return null;
		}
		if (needsDecompress) {
			try {
				bytes = await RDCompress.decompressZstd(bytes, { force: true, maxBytes: RDClipboard.MAX_BYTES });
			} catch (err) {
				if (typeof err === 'object' && err !== null && 'tooLarge' in err && err.tooLarge) {
					console.warn('[RDClipboard] Skipped a clipboard entry from the device:', errorMessage(err));
					if (report) report.tooLarge = true;
				} else RDCompress.reportZstdUnavailable(err);
				return null;
			}
		}

		const fmt = RDClipboard.formatId(clipboard.format);
		const decoder = new TextDecoder('utf-8', { fatal: false });

		switch (fmt) {
			case RDClipboard.FORMAT.Text:
				return { format: 'text', text: decoder.decode(bytes) };
			case RDClipboard.FORMAT.Html: {
				const html = decoder.decode(bytes);
				return { format: 'html', html, text: RDClipboard.stripHtml(html) };
			}
			case RDClipboard.FORMAT.Rtf: {
				const rtf = decoder.decode(bytes);
				return { format: 'rtf', text: RDClipboard.extractRtfPlain(rtf) };
			}
			case RDClipboard.FORMAT.ImagePng:
				return { format: 'image/png', pngBlob: new Blob([blobBytes(bytes)], { type: 'image/png' }) };
			case RDClipboard.FORMAT.ImageRgba: {
				const blob = await RDClipboard.rgbaToPngBlob(clipboard.width, clipboard.height, bytes);
				if (!blob) return null;
				return { format: 'image/png', pngBlob: blob };
			}
			case RDClipboard.FORMAT.ImageSvg: {
				const svg = decoder.decode(bytes);
				return { format: 'image/svg+xml', svgText: svg, text: svg };
			}
			default:
				return null;
		}
	},

	pickBestText(entries: (RDClipboardDecoded | null | undefined)[]): string {
		for (let i = 0; i < entries.length; i++) {
			const e = entries[i];
			if (e && e.format === 'text' && e.text) return e.text;
		}
		for (let i = 0; i < entries.length; i++) {
			const e = entries[i];
			if (e && e.format === 'html' && e.text) return e.text;
		}
		for (let i = 0; i < entries.length; i++) {
			const e = entries[i];
			if (e && e.format === 'rtf' && e.text) return e.text;
		}
		for (let i = 0; i < entries.length; i++) {
			const e = entries[i];
			if (e && e.format === 'image/svg+xml' && e.text) return e.text;
		}
		return '';
	},

	async decodeEntries(
		clipboards: (IClipboard | null | undefined)[] | null | undefined,
		report?: { tooLarge: boolean }
	): Promise<RDClipboardDecoded[]> {
		const list = clipboards || [];
		const out: RDClipboardDecoded[] = [];
		for (let i = 0; i < list.length; i++) {
			const decoded = await RDClipboard.decodeEntry(list[i], report);
			if (decoded) out.push(decoded);
		}
		return out;
	}
};
