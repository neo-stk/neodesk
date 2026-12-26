/**
 * Accessibility details that need a real layout or a remote session:
 * - The rail's areas, the entry list's links and the tabs under the title
 *   are 24 px targets (WCAG 2.5.8).
 * - A remote session tab says in its description that Delete closes it
 *   (the × next to it is pointer only: a button may not sit in a tablist),
 *   so keyboard, screen reader and voice control users learn the way.
 *   Needs the console with ND_DEV_MOCK_REMOTE=1; skipped without it.
 */
import { test, expect } from './fixtures.ts';
import { UI } from './roles.ts';

test('the rail, the entry list and the tabs under the title are at least 24 px targets', async ({ page }) => {
	await page.setViewportSize({ width: 1400, height: 900 });
	await page.goto(`${UI}/devices`);
	const targets = [
		page.locator('.rail').getByRole('link'),
		page.locator('.rail').getByRole('button'),
		page.locator('.area-nav .area-list').getByRole('link'),
		page.locator('.page-tabs').getByRole('link')
	];
	for (const group of targets) {
		await expect(group.first()).toBeVisible();
		for (const box of await group.evaluateAll((els) => els.map((e) => e.getBoundingClientRect().toJSON())))
			expect(Math.min(box.width, box.height)).toBeGreaterThanOrEqual(24);
	}
});

test('a session tab says that Delete closes it', async ({ page }) => {
	const mock = await page.request.get('/api/remote/viewer/900100012?mock=1');
	test.skip(!(mock.ok() && (await mock.json()).mock_remote), 'the console runs without ND_DEV_MOCK_REMOTE=1');
	await page.goto(`${UI}/remote/900100012?mock=1`);
	const tab = page.getByRole('tab', { selected: true });
	await expect(tab).toBeVisible({ timeout: 60_000 });
	await expect(tab).toHaveAccessibleDescription(/Delete/);
	await tab.focus();
	await page.keyboard.press('Delete');
	await expect(page.getByRole('tab')).toHaveCount(0);
});
