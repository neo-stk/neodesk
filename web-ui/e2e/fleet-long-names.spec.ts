/**
 * Fleet tasks with long names: a task and a resource whose name is one
 * long word wrap inside their column, so the other columns and the row
 * actions stay on the screen. Before, the name column grew to the whole
 * word and pushed the rest out of view.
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

test.describe('long names on Fleet tasks', () => {
	test.use({ role: 'admin', viewport: { width: 1280, height: 900 } });

	test('the task and resource lists keep their columns on the screen', async ({ page }) => {
		const headers = await csrfHeaders(page);
		const word = 'Lagerhalle'.repeat(12);
		const task = await page.request.post('/api/panel/fleet/tasks', {
			headers,
			data: {
				name: word,
				type: 'script',
				script: 'hostname',
				targets: '900100012',
				schedule_type: 'cron',
				schedule_value: '0 3 * * *'
			}
		});
		test.skip(task.status() === 404, 'this API server has no fleet tasks');
		expect(task.status(), await task.text()).toBe(201);
		const taskId = ((await task.json()) as { id: number }).id;
		const orgs = await page.request.get('/api/panel/org', { headers });
		const org = ((await orgs.json()) as { organizations: { id: string }[] }).organizations[0]?.id;
		expect(org, 'the instance has an organization').toBeTruthy();
		const res = await page.request.post(`/api/panel/fleet/resources/${org}`, {
			headers,
			data: { name: word, type: 'dns', address: '10.0.0.53', scope: 'org', scope_value: '' }
		});
		expect(res.status(), await res.text()).toBe(201);
		const resId = ((await res.json()) as { id: number }).id;
		try {
			await page.goto(`${UI}/fleet?tab=tasks`);
			await expect(page.getByRole('rowheader', { name: new RegExp(word) })).toBeVisible();
			expect(await overflow(page), 'the tasks table scrolls sideways').toBeLessThanOrEqual(1);
			await expect(page.getByRole('columnheader', { name: 'Last run' })).toBeInViewport();

			await page.goto(`${UI}/fleet?tab=resources`);
			await page.getByLabel('Organization').selectOption(org!);
			await expect(page.getByRole('rowheader', { name: new RegExp(word) })).toBeVisible();
			expect(await overflow(page), 'the resources table scrolls sideways').toBeLessThanOrEqual(1);
		} finally {
			await page.request.delete(`/api/panel/fleet/tasks/${taskId}`, { headers });
			await page.request.delete(`/api/panel/fleet/resources/${org}/${resId}`, { headers });
		}
	});
});
