/**
 * The theme this browser shows: the console default (Settings › Appearance)
 * or its own choice (light, dark or the system's) from the account menu.
 * The choice never changes the console-wide setting, so every role may use
 * it, and it stays in this browser (nd-theme-choice), where /console-boot.js
 * reads it before the first paint. A choice other than the default also
 * takes that theme's palette (the admin's custom colours for light or dark),
 * which the boot script set inline at the start; this module keeps both in
 * step afterwards, also when another tab changes the choice.
 */

import {
	applyTheme,
	choiceOf,
	initTheme,
	setTheme,
	theme,
	type ThemeChoice
} from '#lib/state/theme.svelte.ts';
import { readPref, writePref } from '#lib/util/storage.ts';

/** The key /console-boot.js reads (neodesk-server/console/routes/console/boot.go) */
export const THEME_KEY = 'nd-theme-choice';

type Palette = Record<string, string> | null;

/** The custom property a palette member sets, as the boot script names them */
const cssVar = (key: string) => `--${key.replaceAll('_', '-')}`;

/** This browser's choice; anything else follows the console */
export function storedTheme(): ThemeChoice {
	return choiceOf(readPref(THEME_KEY));
}

/**
 * The palette of the theme shown, inline on <html>, while the browser's own
 * choice is in force; the console default's palette is in /css/branding.css
 */
export function applyPalette(): void {
	const root = document.documentElement;
	for (const p of [theme.palettes.light, theme.palettes.dark])
		for (const key of Object.keys(p ?? {})) root.style.removeProperty(cssVar(key));
	if (theme.choice === 'default') {
		root.removeAttribute('data-theme-default');
		return;
	}
	root.setAttribute('data-theme-default', theme.consoleMode);
	for (const [key, value] of Object.entries(theme.palettes[theme.shown] ?? {}))
		if (value) root.style.setProperty(cssVar(key), value);
}

/** Show a choice and keep it in this browser; the account menu calls it through setupKit */
export async function chooseTheme(choice: ThemeChoice): Promise<boolean> {
	setTheme(choice);
	writePref(THEME_KEY, choice === 'default' ? null : choice);
	applyPalette();
	return true;
}

let started = false;

/** Start with the console's default and its palettes, and this browser's choice */
export function startTheme(consoleMode: string, palettes: { light: Palette; dark: Palette }): void {
	initTheme(consoleMode, palettes, readPref(THEME_KEY));
	applyPalette();
	if (started) return;
	started = true;
	// Another tab changed the choice
	window.addEventListener('storage', (e) => {
		if (e.key !== THEME_KEY) return;
		theme.choice = storedTheme();
		applyTheme();
		applyPalette();
	});
	// "System" follows the system's light and dark, palette included
	window.matchMedia?.('(prefers-color-scheme: dark)').addEventListener('change', () => applyPalette());
}
