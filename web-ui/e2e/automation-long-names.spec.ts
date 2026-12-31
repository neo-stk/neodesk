/**
 * Alerts and automation with long names: a rule and a maintenance window
 * whose name or description is one long word wrap inside their column, so
 * the other columns and the row actions stay on the screen. Before, the
 * name column grew to the whole word and pushed the rest out of view.
 */
import type { Page } from '@playwright/test';
import { test, expect, csrfHeaders } from './fixtures.ts';
import { UI } from './roles.ts';

/** How far the tab's table reaches past its scroll box, in pixels */
async function overflow(page: Page): Promise<number> {
	return page.evaluate(() => {
		const scroll = document.querySelector('[role="tabpanel"]:not([hidden]) .table-scroll');
		return scroll ? scroll.scrollWidth - scroll.clientWidth : -1;
	});
}

test.describe('long names on Alerts and automation', () => {
	test.use({ role: 'admin', viewport: { width: 1280, height: 900 } });

	test('the rule and window lists keep their columns on the screen', async ({ page }) => {
		const headers = await csrfHeaders(page);
		const word = 'Lagerhalle'.repeat(12);
		const rule = await page.request.post('/api/automation/rules', {
			headers,
			data: {
				name: word,
				description: 'x'.repeat(300),
				condition_type: 'cpu_usage',
				condition_op: 'gt',
				condition_value: 99,
				enabled: false
			}
		});
		expect(rule.status()).toBe(201);
		const ruleId = ((await rule.json()) as { rule: { id: number } }).rule.id;
		const win = await page.request.post('/api/maintenance/windows', {
			headers,
			data: { name: 'W'.repeat(120), note: 'n'.repeat(300), scope: 'all', minutes: 30 }
		});
		expect(win.status()).toBe(201);
		const winId = ((await win.json()) as { data: { window: { id: string } } }).data.window.id;
		try {
			await page.goto(`${UI}/automation?tab=rules`);
			await expect(page.getByRole('rowheader', { name: new RegExp(word) })).toBeVisible();
			expect(await overflow(page), 'the rules table scrolls sideways').toBeLessThanOrEqual(1);
			await expect(page.getByRole('columnheader', { name: 'Status' })).toBeInViewport();

			await page.goto(`${UI}/automation?tab=maintenance`);
			await expect(page.getByRole('rowheader', { name: /WWWW/ })).toBeVisible();
			expect(await overflow(page), 'the maintenance table scrolls sideways').toBeLessThanOrEqual(1);
			await expect(page.getByRole('columnheader', { name: 'Created by' })).toBeInViewport();
		} finally {
			await page.request.delete(`/api/automation/rules/${ruleId}`, { headers });
			await page.request.delete(`/api/maintenance/windows/${winId}`, { headers });
		}
	});
});
