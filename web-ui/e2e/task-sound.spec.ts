/**
 * A first-time admin's task: "turn off sound for all sessions", by
 * keyboard alone. Before the settings rework the search found nothing for
 * "sound" and the Policies page let the admin untick a box that no app
 * applies. Now the search leads to the policy setting, and its group says
 * that NeoDesk Desktop and NeoDesk Companion apply every switch of it, from
 * which versions, and that RustDesk apps from rustdesk.com don't. With
 * several organizations the page first asks which one, and keeps the
 * setting in the address.
 */
import { test, expect, tabTo } from './fixtures.ts';
import { UI } from './roles.ts';

test.use({ role: 'super_admin' });

const APPLIED =
	"NeoDesk Desktop and NeoDesk Companion apply Allow file transfer, Allow copy and paste between the computers, Allow sound from the device, Allow session recording, and Allow printing to the operator's printer, NeoDesk Desktop only when it's enrolled and the console is on HTTPS.";

test('the search finds the sound setting and its group says which apps turn sound off', async ({ page }) => {
	await page.goto(`${UI}/`);
	await expect(page.locator('.search-trigger')).toBeVisible();
	await page.keyboard.press('Control+k');
	const box = page.getByRole('combobox');
	await expect(box).toBeFocused();
	await box.fill('sound');
	const option = page.getByRole('option', { name: /Allow sound from the device/ }).first();
	await expect(option).toContainText('Policies');
	const id = await option.getAttribute('id');
	for (let i = 0; i < 20 && (await box.getAttribute('aria-activedescendant')) !== id; i++)
		await page.keyboard.press('ArrowDown');
	await expect(box).toHaveAttribute('aria-activedescendant', id ?? '');
	await page.keyboard.press('Enter');

	await expect(page).toHaveURL(/\/policies(\/[^#]*)?#pol-features-allow-audio$/, { timeout: 30_000 });
	// Policies belong to one organization: with several, the page asks which first and keeps the setting
	const firstOrg = page.locator('a[href*="/policies/"][href$="#pol-features-allow-audio"]').first();
	const row = page.locator('#pol-features-allow-audio');
	// isVisible does not wait: wait for the list or the setting, whichever the page shows
	await expect(firstOrg.or(row)).toBeVisible({ timeout: 30_000 });
	if (await firstOrg.isVisible()) {
		await tabTo(page, firstOrg, { max: 100 });
		await page.keyboard.press('Enter');
	}
	await expect(row).toBeVisible({ timeout: 30_000 });
	await expect(row).toBeInViewport();

	const features = page.locator('section', {
		has: page.getByRole('heading', { level: 2, name: 'Features' })
	});
	await expect(features.getByText(APPLIED, { exact: false })).toBeVisible();
	await expect(
		features.getByText(/from version 1\.6\.0-rc\.2 on, NeoDesk Companion from version 0\.0\.15 on/)
	).toBeVisible();
	await expect(features.getByText(/RustDesk apps from rustdesk\.com don't read the policy/)).toBeVisible();
	await expect(features.getByText(/aren't applied by any app yet/)).toHaveCount(0);
});
