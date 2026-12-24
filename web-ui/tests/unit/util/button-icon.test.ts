// @vitest-environment node
/**
 * The icon of a single sign-on button: a picked file becomes a data URL of
 * the type its bytes have, under the server's limit; only data URLs of
 * SVG, PNG and WebP are drawn.
 */
import { describe, expect, test } from 'vitest';
import {
	BUTTON_ICON_MAX,
	buttonIconSrc,
	buttonIconType,
	readButtonIcon
} from '../../../src/lib/util/button-icon.ts';

const bytes = (text: string) => Uint8Array.from(text, (c) => c.charCodeAt(0));
const PNG = bytes('\x89PNG\r\n\x1a\n\0\0\0\rIHDR');
const WEBP = bytes('RIFF\x1a\0\0\0WEBPVP8L\r\0\0\0');
const SVG = '<?xml version="1.0"?>\n<!-- mark --><svg xmlns="http://www.w3.org/2000/svg"/>';

describe('button icon', () => {
	test('the type comes from the bytes, not the file name or its declared type', async () => {
		expect(buttonIconType(PNG)).toBe('image/png');
		expect(buttonIconType(WEBP)).toBe('image/webp');
		expect(buttonIconType(new TextEncoder().encode(SVG))).toBe('image/svg+xml');
		expect(buttonIconType(new TextEncoder().encode('<html><svg/></html>'))).toBe('');
		expect(buttonIconType(bytes('GIF89a'))).toBe('');

		const png = await readButtonIcon(new Blob([PNG], { type: 'image/svg+xml' }));
		expect(png).toEqual({ value: 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUg==', problem: '' });
		const svg = await readButtonIcon(new Blob([SVG], { type: 'text/plain' }));
		expect(svg.value.startsWith('data:image/svg+xml;base64,')).toBe(true);
		expect(atob(svg.value.split(',')[1]!)).toBe(SVG);
	});

	test('a file over the limit or of another type is refused', async () => {
		expect(await readButtonIcon(new Blob([new Uint8Array(BUTTON_ICON_MAX + 1)]))).toEqual({
			value: '',
			problem: 'size'
		});
		expect(await readButtonIcon(new Blob(['<html></html>'], { type: 'image/svg+xml' }))).toEqual({
			value: '',
			problem: 'type'
		});
		expect(await readButtonIcon(new Blob([]))).toEqual({ value: '', problem: 'type' });
	});

	test('only image data URLs of the three types are drawn', () => {
		expect(buttonIconSrc('data:image/png;base64,iVBORw0KGgo=')).toBe('data:image/png;base64,iVBORw0KGgo=');
		expect(buttonIconSrc('data:image/svg+xml;base64,PHN2Zy8+')).toBe('data:image/svg+xml;base64,PHN2Zy8+');
		for (const bad of [
			'',
			null,
			42,
			'https://idp.example.com/icon.png',
			'data:image/gif;base64,R0lGOD==',
			'data:text/html;base64,PGI+',
			'data:image/svg+xml,<svg/>',
			'data:image/png;base64,abc"onerror="x'
		])
			expect(buttonIconSrc(bad), String(bad)).toBe('');
	});
});
