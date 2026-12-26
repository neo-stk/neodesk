/**
 * What differs between Chromium and Firefox in the viewer, on a secure
 * page (local-origin.ts) with the dev mock device: Firefox has no
 * Keyboard Lock, so full screen says once which shortcuts stay with the
 * browser (Chromium hands them to the remote and says nothing); Keys
 * sends the Windows key and Alt+Tab in both.
 *
 * Needs the console with ND_DEV_MOCK_REMOTE=1; skipped without it.
 */
import { test, expect } from './local-origin.ts';
import { streaming } from './mock-device.ts';
import { UI } from './roles.ts';

test('full screen: a browser without Keyboard Lock says which shortcuts stay with it', async ({
	page,
	browserName
}) => {
	test.skip(!(await streaming(page, '&standalone=1')), 'the console runs without ND_DEV_MOCK_REMOTE=1');
	const lock = await page.evaluate(
		() => typeof (navigator as { keyboard?: { lock?: unknown } }).keyboard?.lock
	);
	expect(lock).toBe(browserName === 'chromium' ? 'function' : 'undefined');
	await page.getByRole('button', { name: /^Full screen/ }).click();
	await expect.poll(() => page.evaluate(() => !!document.fullscreenElement)).toBe(true);
	// The toast; its text is also in the live region screen readers hear
	const note = page.locator('.toast').getByText('This browser keeps some shortcuts for itself');
	if (browserName === 'firefox') await expect(note).toBeVisible();
	else {
		await page.waitForTimeout(500);
		await expect(note).toHaveCount(0);
	}
});

test('Keyboard sends the Windows key and Alt+Tab', async ({ page }) => {
	test.skip(!(await streaming(page, '&standalone=1')), 'the console runs without ND_DEV_MOCK_REMOTE=1');
	await page.locator('.session-canvas').focus();
	await page.keyboard.press('F8');
	const controls = page.getByRole('group', { name: 'Session controls' });
	await controls.getByRole('button', { name: 'Keyboard', exact: true }).click();
	const menu = page.getByRole('menu');
	await expect(menu.getByRole('menuitem', { name: 'Windows key' })).toBeVisible();
	await expect(menu.getByRole('menuitem', { name: 'Alt+Tab' })).toBeVisible();
	await menu.getByRole('menuitem', { name: 'Windows key' }).click();
	await expect(menu).toHaveCount(0);
});
