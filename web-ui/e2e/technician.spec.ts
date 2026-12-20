/**
 * The default technician (operator): the server's menu holds the support
 * pages and nothing else, in one area (no area buttons, no bottom bar),
 * each support page loads without a refused call (the fixture fails on
 * any HTTP error), the shell itself (entry list, search, account menu,
 * help, notifications) asks for nothing the role may not read, and every
 * page the role lost shows the no-access page, also when its address is
 * typed (console menus M8, M9). The viewer gets Support and a read-only
 * Manage: no Settings area, no IoT devices, no Install.
 */
import type { Page } from '@playwright/test';
import { test, expect, expectNoAxeViolations } from './fixtures.ts';
import { UI } from './roles.ts';

/** Support: Home; Devices; Requests; Chat; Sessions with Network tools last */
const SUPPORT_MENU = [
	'dashboard',
	'devices',
	'address-books',
	'sites',
	'help-requests',
	'tickets',
	'quick-support-feedback',
	'chat',
	'remote',
	'toolkit'
];

const SUPPORT_PAGES = [
	'/',
	'/devices',
	'/address-books',
	'/sites',
	'/remote/sessions',
	'/help-requests',
	'/help-requests/feedback',
	'/tickets',
	'/chat',
	'/toolkit',
	'/account'
];

const LOST_PAGES = [
	'/users',
	'/organizations',
	'/inventory',
	'/network',
	'/security-audit',
	'/security-checks',
	'/activity',
	'/reports',
	'/billing',
	'/fleet',
	'/cdap',
	'/cdap-studio',
	'/devices/add',
	'/settings',
	'/settings?tab=branding',
	'/settings?tab=brand',
	'/settings?tab=device-fields',
	'/settings?tab=recordings'
];

interface Area {
	id: string;
	entries: { text: string; tabs: { page: string }[] }[];
}

async function areas(page: Page): Promise<Area[]> {
	return page.evaluate(async () => {
		const r = await fetch('/api/console/bootstrap', {
			credentials: 'same-origin',
			headers: { Accept: 'application/json' }
		});
		return ((await r.json()) as { nav: Area[] }).nav;
	});
}

/** The tabs of the account's menu, in order */
async function menu(page: Page): Promise<string[]> {
	return (await areas(page)).flatMap((a) => a.entries.flatMap((e) => e.tabs.map((t) => t.page)));
}

/** Every 401 or 403 the browser gets while the test runs */
function refusals(page: Page): string[] {
	const refused: string[] = [];
	page.on('response', (r) => {
		if (r.status() === 401 || r.status() === 403)
			refused.push(`${r.status()} ${r.request().method()} ${r.url()}`);
	});
	return refused;
}

/**
 * Uses everything the shell draws itself: each entry of each area, the
 * search, the notifications, Help and the account menu
 */
async function walkShell(page: Page, kept: Area[]): Promise<void> {
	for (const area of kept) {
		if (kept.length > 1)
			await page.locator('.rail .rail-areas').getByRole('link').nth(kept.indexOf(area)).click();
		for (const entry of area.entries) {
			await page
				.locator('.area-nav .area-list')
				.getByRole('link', { name: new RegExp(`^${entry.text}`) })
				.click();
			await settled(page);
		}
	}
	await page.keyboard.press('Control+k');
	await page.getByRole('dialog', { name: 'Search' }).getByRole('combobox').fill('re');
	await page.waitForTimeout(800);
	await page.keyboard.press('Escape');
	await page
		.locator('.topbar')
		.getByRole('button', { name: /^Notifications/ })
		.click();
	await page.waitForTimeout(500);
	await page.keyboard.press('Escape');
	// With one area there is no rail: Help and the account sit at the end of the entry list
	await page.locator('.rail, .area-nav-foot').getByRole('button', { name: 'Help', exact: true }).click();
	await expect(page.locator('.help-panel')).toBeVisible();
	await page.keyboard.press('Escape');
	await page.locator('.rail .rail-foot, .area-nav-foot').locator('button').last().click();
	await expect(page.getByRole('menu', { name: 'Account' })).toBeVisible();
	await page.keyboard.press('Escape');
	await page.waitForTimeout(500);
}

/** Waits for the page's own requests: no loading line is left */
async function settled(page: Page): Promise<void> {
	await expect(page.getByRole('heading', { level: 1 }).first()).toBeVisible({ timeout: 20_000 });
	await expect(page.locator('main [role="status"]', { hasText: /^Loading/ })).toHaveCount(0, {
		timeout: 20_000
	});
	await page.waitForTimeout(500);
}

test.describe('the technician', () => {
	test.use({ role: 'operator' });

	test('the menu holds the support pages only, in one area', async ({ page }) => {
		await page.setViewportSize({ width: 1440, height: 900 });
		await page.goto(`${UI}/`);
		await settled(page);
		expect(await menu(page)).toEqual(SUPPORT_MENU);
		expect((await areas(page)).map((a) => a.id)).toEqual(['support']);
		// One area: no area buttons on the rail; the entry list holds every entry
		await expect(page.locator('.rail .rail-areas')).toHaveCount(0);
		await expect(page.locator('.area-nav .area-list').getByRole('link')).toHaveText([
			/^Home/,
			/^Devices/,
			/^Requests/,
			/^Chat/,
			/^Sessions/
		]);
		// No bottom bar on a phone
		await page.setViewportSize({ width: 390, height: 844 });
		await expect(page.locator('.phone-bottom-rail')).toHaveCount(0);
		await expect(page.locator('.phone-topbar .phone-menu-trigger')).toBeVisible();
	});

	test('the shell asks for nothing the technician may not read', async ({ page }) => {
		test.slow();
		await page.setViewportSize({ width: 1440, height: 900 });
		const refused = refusals(page);
		await page.goto(`${UI}/`);
		await settled(page);
		await walkShell(page, await areas(page));
		expect(refused).toEqual([]);
	});

	test.describe('with a device panel open', () => {
		// The panel asks for the device's inventory report, and the server
		// answers 404 for a device whose agent never sent one: no failure.
		// Which device is the list's first differs between runs (#1007).
		// One pattern: Playwright takes an array of two objects as a
		// fixture's value and its options, so a second RegExp would be lost
		test.use({
			allowProblems: [/^http 404: GET \S+\/api\/inventory\/[^/?]+$|^console: .*status of 404 \(Not Found\)/]
		});

		test('the support pages load without a refused call', async ({ page }) => {
			// Slow on a busy machine: eleven pages and a device panel
			test.slow();
			const refused = refusals(page);
			for (const path of SUPPORT_PAGES) {
				await page.goto(`${UI}${path}`);
				await settled(page);
				await expect(page.locator('.no-access')).toHaveCount(0);
				if (path === '/devices') {
					// The device panel and its tabs make their own calls
					const row = page.locator('tbody .row-open').first();
					if (await row.count()) {
						await row.click();
						const panel = page.getByRole('dialog');
						await expect(panel).toBeVisible();
						for (const tab of await panel.getByRole('tab').all()) {
							await tab.click();
							await page.waitForTimeout(300);
						}
						await page.keyboard.press('Escape');
					}
				}
			}
			expect(refused).toEqual([]);
		});
	});

	for (const path of LOST_PAGES) {
		test(`${path} is no page of the technician's`, async ({ page }) => {
			await page.goto(`${UI}${path}`);
			await expect(page.locator('.no-access')).toBeVisible({ timeout: 20_000 });
			await expectNoAxeViolations(page);
		});
	}
});

test.describe('the viewer', () => {
	test.use({ role: 'viewer' });

	test('Support and a read-only Manage: no Settings, no IoT devices, no Install', async ({ page }) => {
		await page.goto(`${UI}/`);
		await settled(page);
		expect((await areas(page)).map((a) => a.id)).toEqual(['support', 'manage']);
		const pages = await menu(page);
		expect(
			pages.filter(
				(p) =>
					p.startsWith('settings:') ||
					p.startsWith('devices-add:') ||
					p === 'cdap' ||
					p === 'cdap-studio' ||
					p === 'security-audit:forwarding'
			)
		).toEqual([]);
		for (const kept of [
			'inventory',
			'network',
			'security-checks',
			'activity',
			'reports',
			'security-audit:audit'
		])
			expect(pages).toContain(kept);
		for (const path of ['/settings', '/cdap', '/devices/add']) {
			await page.goto(`${UI}${path}`);
			await expect(page.locator('.no-access')).toBeVisible({ timeout: 20_000 });
		}
	});

	test('the shell asks for nothing the viewer may not read', async ({ page }) => {
		test.slow();
		await page.setViewportSize({ width: 1440, height: 900 });
		const refused = refusals(page);
		await page.goto(`${UI}/`);
		await settled(page);
		await walkShell(page, await areas(page));
		expect(refused).toEqual([]);
	});
});
