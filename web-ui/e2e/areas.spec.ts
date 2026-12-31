import type { Page } from '@playwright/test';
import { test, expect, boot, type Area } from './fixtures.ts';
import { UI } from './roles.ts';

/**
 * The rail and the bottom bar follow the areas an account has: with one
 * area (the technician) no area buttons and no bottom bar, and then the
 * bar takes no room either (Chat runs down to the screen's edge, a save
 * bar sits on it); with two areas (the viewer: Support and Manage) both,
 * with the entry list of the open area complete.
 */

/** The areas the server sends this account; n is how many it must have */
async function areas(page: Page, n: number): Promise<Area[]> {
	await page.goto(`${UI}/`);
	await expect(page.locator('#main-content').getByRole('heading', { level: 1 })).toBeVisible();
	const kept = (await boot(page)).nav;
	expect(kept).toHaveLength(n);
	return kept;
}

test.describe('one area', () => {
	test.use({ role: 'operator' });

	test('no rail; Help and the account at the end of the entry list, which holds every entry', async ({
		page
	}) => {
		await page.setViewportSize({ width: 1440, height: 900 });
		const [support] = await areas(page, 1);
		await expect(page.locator('.rail')).toHaveCount(0);
		await expect(
			page.locator('.area-nav-foot').getByRole('button', { name: 'Help', exact: true })
		).toBeVisible();
		await expect(page.locator('.area-nav-foot').locator('button').last()).toHaveAttribute(
			'aria-haspopup',
			'menu'
		);
		await expect(page.locator('.area-nav .area-list').getByRole('link')).toHaveText(
			support!.entries.map((e) => new RegExp(`^${e.text}`))
		);
	});

	test.describe('on a phone', () => {
		test.use({ viewport: { width: 390, height: 844 }, hasTouch: true });

		test('no bottom bar, and Chat runs down to the edge of the screen', async ({ page }) => {
			await areas(page, 1);
			await expect(page.locator('.phone-bottom-rail')).toHaveCount(0);
			await page.goto(`${UI}/chat`);
			const chat = page.locator('.chat-page');
			await expect(chat).toBeVisible();
			const bottom = await chat.evaluate((el) => el.getBoundingClientRect().bottom);
			expect(Math.abs(bottom - 844), 'gap under the chat').toBeLessThanOrEqual(2);
		});

		test('a save bar on Your account sits on the edge of the screen', async ({ page }) => {
			await areas(page, 1);
			await page.goto(`${UI}/account`);
			await page.locator('input[type="password"]').first().fill('not-saved-1');
			const bar = page.locator('.save-bar').first();
			await expect(bar).toBeVisible();
			// It sticks to the bottom edge, not 58 px above it where a bottom bar would be
			expect(await bar.evaluate((el) => getComputedStyle(el).bottom)).toBe('0px');
		});
	});
});

test.describe('two areas', () => {
	test.use({ role: 'viewer' });

	test('two area buttons on the rail, the open one marked', async ({ page }) => {
		await page.setViewportSize({ width: 1440, height: 900 });
		const kept = await areas(page, 2);
		const buttons = page.locator('.rail .rail-areas').getByRole('link');
		await expect(buttons).toHaveText(kept.map((a) => new RegExp(`${a.text}$`)));
		await expect(buttons.first()).toHaveAttribute('aria-current', 'true');
		await buttons.nth(1).click();
		await expect(buttons.nth(1)).toHaveAttribute('aria-current', 'true');
		await expect(page.locator('.area-nav .area-list').getByRole('link')).toHaveText(
			kept[1]!.entries.map((e) => new RegExp(`^${e.text}`))
		);
	});

	test.describe('on a phone', () => {
		test.use({ viewport: { width: 390, height: 844 }, hasTouch: true });

		test('a bottom bar with the two areas, and the bar keeps its room', async ({ page }) => {
			const kept = await areas(page, 2);
			const bar = page.locator('.phone-bottom-rail');
			await expect(bar.getByRole('link')).toHaveCount(2);
			for (const a of kept) await expect(bar.getByRole('link', { name: a.text, exact: true })).toBeVisible();
			await page.goto(`${UI}/chat`);
			const chat = await page.locator('.chat-page').evaluate((el) => el.getBoundingClientRect().bottom);
			const top = await bar.evaluate((el) => el.getBoundingClientRect().top);
			expect(Math.abs(chat - top), 'the chat ends at the bottom bar').toBeLessThanOrEqual(2);
		});
	});
});
