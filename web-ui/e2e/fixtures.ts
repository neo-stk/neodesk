import { test as base, expect, type Locator, type Page, type TestInfo } from '@playwright/test';
import AxeBuilder from '@axe-core/playwright';
import fs from 'node:fs';
import { keepHeadersPrivate } from './private-requests.ts';
import { authFile, type Role } from './roles.ts';

/** The port the apps talk to: ND_API_URL, else the console's host on 21121 */
export function apiURL(baseURL: string): string {
	if (process.env.ND_API_URL) return process.env.ND_API_URL;
	const u = new URL(baseURL);
	u.port = '21121';
	return u.origin;
}

/** Skips the test when the e2e run has no saved session for the role */
export function skipWithoutSession(role: Role, info: TestInfo): void {
	const available: string[] = fs.existsSync('e2e/.auth/available.json')
		? JSON.parse(fs.readFileSync('e2e/.auth/available.json', 'utf8'))
		: [];
	info.skip(!available.includes(role), `no e2e session for ${role}`);
}

/**
 * Every test fails on a console error, an uncaught exception, a CSP
 * violation, a failed request or an HTTP error response, unless the test
 * lists it in `allowProblems` (for tests that mock failures on purpose).
 */
export type Problems = { list: string[]; allow: RegExp[] };

export const test = base.extend<{ problems: Problems; role: Role; allowProblems: RegExp[] }>({
	role: ['admin', { option: true }],
	allowProblems: [[], { option: true }],
	storageState: async ({ role }, use, info) => {
		skipWithoutSession(role, info);
		await use(authFile(role));
	},
	problems: [
		async ({ page, allowProblems }, use) => {
			keepHeadersPrivate(page.request);
			const problems: Problems = { list: [], allow: allowProblems };
			await page.addInitScript(() => {
				document.addEventListener('securitypolicyviolation', (e) => {
					console.error(`CSP violation: ${e.violatedDirective} ${e.blockedURI}`);
				});
			});
			page.on('console', (m) => {
				if (m.type() !== 'error') return;
				// Firefox also logs a font download that a navigation away aborted
				// (status NS_BINDING_ABORTED); like the aborted request below, no failure
				if (/downloadable font: download failed .*status=2152398850\b/.test(m.text())) return;
				// The init script above runs in every frame; in a frame sandboxed
				// without scripts (the mail preview) Chromium blocks it and says so
				if (
					/^Blocked script execution in 'about:srcdoc' because the document's frame is sandboxed/.test(
						m.text()
					)
				)
					return;
				problems.list.push('console: ' + m.text());
			});
			page.on('pageerror', (e) => problems.list.push('pageerror: ' + e.message));
			page.on('requestfailed', (r) => {
				const err = r.failure()?.errorText ?? '';
				// Navigations away and closed sockets abort requests; they are not failures
				if (/ERR_ABORTED|NS_BINDING_ABORTED|aborted/i.test(err)) return;
				problems.list.push(`failed: ${r.method()} ${r.url()} ${err}`);
			});
			page.on('response', (r) => {
				if (r.status() >= 400) problems.list.push(`http ${r.status()}: ${r.request().method()} ${r.url()}`);
			});
			await use(problems);
			// A request a spec's route still answers when the test ends fails nothing
			if (!page.isClosed()) await page.unrouteAll({ behavior: 'ignoreErrors' });
			const left = problems.list.filter((p) => !problems.allow.some((re) => re.test(p)));
			expect(left, 'console errors, CSP violations or failed requests').toEqual([]);
		},
		{ auto: true }
	]
});

export { expect };

/** An area of the account's menu, as the server sends it */
export interface Area {
	id: string;
	text: string;
	entries: { text: string; tabs: { page: string }[] }[];
}

/** What the specs read of the answer the console starts with */
interface Boot {
	user: { username: string; role: string };
	permissions: string[];
	is_super_admin: boolean;
	nav: Area[];
	csrf_token: string;
	branding: { mode?: string };
	session_policy?: { max_sessions_per_user?: number };
}

/** The signed-in account: its role, menu and CSRF token, and can(permission) */
export async function boot(page: Page) {
	const r = await page.request.get('/api/console/bootstrap', {
		headers: { Accept: 'application/json' },
		// A keep-alive connection the console closed after 5 s of quiet: send again (ECONNRESET)
		maxRetries: 1
	});
	const b = (await r.json()) as Boot;
	return { ...b, can: (p: string) => b.is_super_admin || b.permissions.includes(p) };
}

/** The CSRF token of the page's session */
export const csrf = async (page: Page): Promise<string> => (await boot(page)).csrf_token;

/** The headers of a write with the page's session */
export const csrfHeaders = async (page: Page): Promise<Record<string, string>> => ({
	Accept: 'application/json',
	'X-CSRF-Token': await csrf(page)
});

/** Press Tab (or Shift+Tab) until the target has focus; fails when it never gets it */
export async function tabTo(page: Page, target: Locator, { max = 120, back = false } = {}): Promise<void> {
	await expect(target).toBeVisible({ timeout: 15_000 });
	for (let i = 0; i < max; i++) {
		if (await target.evaluate((el) => el === document.activeElement)) return;
		await page.keyboard.press(back ? 'Shift+Tab' : 'Tab');
	}
	expect(
		await target.evaluate((el) => el === document.activeElement),
		`${target} reached with the keyboard`
	).toBe(true);
}

/** The shell's row of tabs under the entry's title */
export const entryTabs = (page: Page) => page.locator('.page-tabs').getByRole('link');

/** One tab of the shell's row, by its name */
export const entryTab = (page: Page, name: string) =>
	page.locator('.page-tabs').getByRole('link', { name, exact: true });

/**
 * The page is open in its place in the menu: the title is the menu entry
 * and, when given and the entry shows a tab row, the open tab of the row
 * is the page's name
 */
export async function expectPlace(page: Page, entry: string, tab?: string): Promise<void> {
	await expect(
		page.locator('#main-content').getByRole('heading', { level: 1, name: entry, exact: true })
	).toBeVisible();
	if (tab === undefined) return;
	// An entry the account sees one tab of has no row: the title says it all
	const row = page.locator('#main-content .page-tabs');
	if ((await row.count()) === 0) return;
	await expect(row.locator('[aria-current="page"]').first()).toHaveText(tab);
}

/**
 * The page has no row of tabs from the menu (outside the account's menu,
 * or an entry with one tab of its own name) and shows its own title
 */
export async function expectOwnTitle(page: Page, title: string): Promise<void> {
	await expect(
		page.locator('#main-content').getByRole('heading', { level: 1, name: title, exact: true })
	).toBeVisible();
	await expect(page.locator('.shell-entry-head')).toHaveCount(0);
}

/** axe with the WCAG 2.2 AA rules (2.0 and 2.1 included); fails the test on any violation */
export async function expectNoAxeViolations(page: Page, include?: string): Promise<void> {
	await settledMotion(page);
	let builder = new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa']);
	if (include) builder = builder.include(include);
	// A frame sandboxed without scripts (the mail preview) can't run axe:
	// entering it stalls the run. The mails' own checks are in brandmail.
	builder = builder.exclude('iframe[sandbox]');
	const result = await builder.analyze();
	const summary = result.violations.map(
		(v) => `${v.id}: ${v.nodes.map((n) => n.target.join(' ')).join(', ')}`
	);
	expect(summary, 'axe violations').toEqual([]);
}

/**
 * Waits until transitions and animations that end have ended (a dialog
 * fades in over 120 ms): axe measures colours, and half-way through a fade
 * a button's text has less contrast than it ends with. Spinners and other
 * endless animations are not waited for.
 */
async function settledMotion(page: Page): Promise<void> {
	await page.evaluate(async () => {
		const ending = document
			.getAnimations()
			.filter((a) => a.playState === 'running' && a.effect?.getComputedTiming().iterations !== Infinity)
			.map((a) => a.finished.catch(() => undefined));
		await Promise.race([Promise.all(ending), new Promise((done) => setTimeout(done, 2_000))]);
	});
}
