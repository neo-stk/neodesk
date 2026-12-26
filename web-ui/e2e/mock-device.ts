import type { Page } from '@playwright/test';
import { expect } from './fixtures.ts';
import { UI } from './roles.ts';

/** The first of the dev mock's devices (ND_DEV_MOCK_REMOTE=1) */
export const MOCK_DEVICE = '900100012';

/** The server has the dev mock on: the viewer's data of the mock device names it */
export async function mockOn(page: Page): Promise<boolean> {
	const r = await page.request.get(`/api/remote/viewer/${MOCK_DEVICE}?mock=1`);
	return r.ok() && !!(await r.json()).mock_remote;
}

/** The viewer streams from the mock device; false when the console runs without the mock */
export async function streaming(page: Page, query = ''): Promise<boolean> {
	if (!(await mockOn(page))) return false;
	await page.goto(`${UI}/devices`);
	await page.waitForLoadState('networkidle');
	await page.goto(`${UI}/remote/${MOCK_DEVICE}?mock=1${query}`);
	await expect(page.locator('.session-panel.streaming')).toBeVisible({ timeout: 60_000 });
	return true;
}
