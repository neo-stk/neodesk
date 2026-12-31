/**
 * Settings › Translations in the one page template (PATTERN.md rules 5
 * and 10): it says that it only shows the files, where to change the
 * language you see (Your account › Preferences, with a link), and what
 * the statuses mean.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';

const pageState = vi.hoisted(() => ({ url: new URL('http://localhost/languages'), state: {} }));
vi.mock('$app/state', () => ({ page: pageState }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p, base: '' }));
vi.mock('$app/navigation', () => ({
	goto: vi.fn(),
	beforeNavigate: vi.fn(),
	pushState: vi.fn(),
	replaceState: vi.fn()
}));

import Page from '../../../src/routes/(console)/languages/+page.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';

beforeEach(() => {
	session.isSuperAdmin = true;
	vi.stubGlobal('fetch', async (input: string) => {
		const url = new URL(input, location.origin);
		const data = {
			success: true,
			languages: [
				{ code: 'en', name: 'English', native: 'English', coverage_percent: 100, is_reference: true },
				{ code: 'pl', name: 'Polish', native: 'Polski', coverage_percent: 100, is_reference: true },
				{
					code: 'de',
					name: 'German',
					native: 'Deutsch',
					coverage_percent: 100,
					needs_review: true,
					missing_keys: 0
				},
				{
					code: 'fr',
					name: 'French',
					native: 'Français',
					coverage_percent: 52,
					missing_keys: 0,
					untranslated_keys: 1150
				}
			],
			ref_key_count: 10
		};
		return {
			ok: true,
			status: 200,
			redirected: false,
			url: url.href,
			headers: new Headers({ 'content-type': 'application/json' }),
			json: async () => data,
			text: async () => JSON.stringify(data)
		} as unknown as Response;
	});
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.isSuperAdmin = false;
});

test('the page uses the settings template at full width', () => {
	render(Page);
	expect(document.querySelector('[data-page="languages"]')!.classList).toContain('is-wide');
});

test('it says it only shows the files and where to change your own language', () => {
	render(Page);
	expect(
		screen.getByText(
			/This page only shows the language files\. They are built into the console, unless CONSOLE_LANG_DIR or CONSOLE_STATIC_DIR points to a folder of your own\./
		)
	).toBeTruthy();
	expect(screen.getByRole('link', { name: 'Your account › Preferences' }).getAttribute('href')).toBe(
		'/account#preferences-language'
	);
});

test('it says what the statuses mean, and names the reference languages the server compares with', async () => {
	render(Page);
	// Polish is a reference next to English on the server (console/i18n/languages.go): its keys
	// count for every other file and it can't be deleted
	expect(
		await screen.findByText(
			"Reference language: English and Polish. Every other file is checked against their texts, and they can't be deleted. Needs review: the file is marked as not yet checked by a person."
		)
	).toBeTruthy();
});

test('the counts come first, the status words under the table they explain', async () => {
	render(Page);
	const legend = await screen.findByText(/^Reference language: English and Polish/);
	await vi.waitFor(() => expect(document.querySelector('.count-line-row')).not.toBeEmptyDOMElement());
	const count = document.querySelector('.count-line-row')!;
	const note = screen.getByText(/This page only shows the language files/);
	const table = document.querySelector('.languages-table')!;
	const before = (a: Node, b: Node) => !!(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
	expect(before(count, note)).toBe(true);
	expect(before(note, table)).toBe(true);
	expect(before(table, legend)).toBe(true);
});

test('a language with every key but texts still in English is incomplete and says how many', async () => {
	render(Page);
	const row = (await screen.findByText('Français')).closest('tr')!;
	expect(row.textContent).toContain('languages.status_incomplete');
	expect(row.textContent).toContain('languages.untranslated_count');
	const de = screen.getByText('Deutsch').closest('tr')!;
	expect(de.textContent).not.toContain('languages.untranslated_count');
});

test('the coverage comes from coverage_percent (#793)', async () => {
	render(Page);
	const fr = (await screen.findByText('Français')).closest('tr')!;
	expect(fr.querySelector('.col-coverage')!.textContent).toMatch(/52\s?%/);
	const de = screen.getByText('Deutsch').closest('tr')!;
	expect(de.querySelector('.col-coverage')!.textContent).toMatch(/100\s?%/);
});

test('while the server answers with an error, the list is asked for once', async () => {
	const failing: ReturnType<typeof vi.fn> = vi.fn(async (input: string) => {
		// No answer ends a loop of requests, so the test fails instead of hanging
		if (failing.mock.calls.length > 3) await new Promise(() => {});
		return {
			ok: false,
			status: 500,
			redirected: false,
			url: new URL(input, location.origin).href,
			headers: new Headers({ 'content-type': 'application/json' }),
			text: async () => '{"success":false,"error":"down"}'
		};
	});
	vi.stubGlobal('fetch', failing);
	render(Page);
	await vi.waitFor(() => expect(failing).toHaveBeenCalled());
	await new Promise((done) => setTimeout(done, 50));
	expect(failing).toHaveBeenCalledTimes(1);
});
