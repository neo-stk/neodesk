// @vitest-environment node
/**
 * The shade of a brand accent the previews show for the light and the dark
 * theme. The values are the ones the server gives for the same colours
 * (readableAccent in console/branding/css.go, read from /css/branding.css
 * of a test console), so the preview and the console agree.
 */
import { describe, expect, test } from 'vitest';
import { readableAccent } from '../../../src/lib/settings/appearance.ts';

describe('a brand accent on a theme', () => {
	test.each([
		// accent, dark theme, shade
		['#58a6ff', false, '#396ca6'],
		['#58a6ff', true, '#58a6ff'],
		['#1e3a8a', false, '#1e3a8a'],
		['#1e3a8a', true, '#7889b9'],
		['#facc15', false, '#7d660b'],
		['#facc15', true, '#facc15'],
		['#ff5500', false, '#bf4000'],
		['#1b62cf', false, '#1b62cf']
	])('%s, dark %s, shows as %s', (accent, dark, shade) => {
		expect(readableAccent(accent, dark)).toBe(shade);
	});

	test('takes the surface of the palette, and its own for anything else', () => {
		expect(readableAccent('#58a6ff', false, '#f3f4f4')).toBe('#396ca6');
		expect(readableAccent('#58a6ff', false, 'not a colour')).toBe('#396ca6');
		// On black the light blue reads as it is
		expect(readableAccent('#58a6ff', false, '#000000')).toBe('#58a6ff');
	});

	test('leaves what is no colour alone', () => {
		expect(readableAccent('teal', false)).toBe('teal');
		expect(readableAccent('', true)).toBe('');
	});
});
