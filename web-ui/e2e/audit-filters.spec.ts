import type { Page } from '@playwright/test';
import { test, expect, entryTab } from './fixtures.ts';
import { UI } from './roles.ts';

/**
 * The audit log's address is the truth: its search, filter and dates are
 * read from it whenever it changes, also when the browser goes Back to it
 * from Server events or from Log forwarding (the same page under another
 * entry of the menu).
 */

test.use({ role: 'super_admin' });

/** The search of the audit log the page asks the server for next, after the action */
async function nextSearch(page: Page, action: () => Promise<unknown>): Promise<URL> {
	const [request] = await Promise.all([
		page.waitForRequest((r) => new URL(r.url()).pathname === '/api/settings/audit/search'),
		action()
	]);
	return new URL(request.url());
}

const show = (page: Page) => page.locator('#main-content label.filter select').filter({ visible: true });

test('Back from Server events brings the filtered audit log back', async ({ page }) => {
	await page.goto(`${UI}/security-audit?type=failed&q=e2e`);
	await expect(show(page)).toHaveValue('failed');
	await entryTab(page, 'Server events').click();
	await expect(page).toHaveURL(/[?&]tab=events/);
	await expect(page).not.toHaveURL(/[?&]type=/);
	const back = await nextSearch(page, () => page.goBack());
	await expect(page).toHaveURL(/[?&]type=failed/);
	expect(back.searchParams.get('type')).toBe('failed');
	await expect(show(page)).toHaveValue('failed');
	await expect(page.locator('#main-content').getByRole('searchbox')).toHaveValue('e2e');
});

test('Back from Log forwarding brings the filtered audit log back', async ({ page }) => {
	await page.goto(`${UI}/security-audit?type=signins`);
	await expect(show(page)).toHaveValue('signins');
	// Log forwarding is the same page under Settings, Integrations & mail: open it from the search
	await page.keyboard.press('Control+k');
	await page.getByRole('dialog', { name: 'Search' }).getByRole('combobox').fill('log forwarding');
	await page
		.getByRole('group', { name: /^Pages/ })
		.getByRole('option', { name: /^Log forwarding/ })
		.click();
	await expect(page).toHaveURL(/[?&]tab=forwarding/);
	const back = await nextSearch(page, () => page.goBack());
	await expect(page).toHaveURL(/\/security-audit\?type=signins$/);
	expect(back.searchParams.get('type')).toBe('signins');
	await expect(show(page)).toHaveValue('signins');
});

test.describe('a page outside the account menu', () => {
	test.use({ role: 'viewer' });

	// A viewer may read Log forwarding (audit.view) but the menu has it only for server.config
	test('keeps its own title in the page, the browser tab and the phone top bar', async ({ page }) => {
		await page.goto(`${UI}/security-audit?tab=forwarding`);
		const main = page.locator('#main-content');
		await expect(main.getByRole('heading', { level: 1 })).toHaveText('Log forwarding');
		await expect(page.locator('.shell-entry-head')).toHaveCount(0);
		await expect(page).toHaveTitle(/^(\(\d+\) )?Log forwarding - /);
		await page.setViewportSize({ width: 390, height: 844 });
		await expect(page.locator('.phone-topbar .trigger-text')).toHaveText('Log forwarding');
	});
});
