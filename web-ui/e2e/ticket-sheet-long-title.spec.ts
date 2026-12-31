/**
 * A ticket with a very long title on a phone: the sheet's header takes at
 * most part of the height and scrolls, so the facts below it and the
 * sheet's buttons stay on the screen. Before, the header grew with the
 * title and pushed everything else out of view. The console caps new
 * titles at 200 characters; older tickets can have longer ones, so the
 * page's answer is changed here to give the ticket one.
 */
import { test, expect, csrfHeaders } from './fixtures.ts';
import { UI } from './roles.ts';

test.describe('ticket sheet with a long title', () => {
	test.use({ role: 'admin', viewport: { width: 390, height: 844 } });

	test('the facts and the buttons stay on the screen', async ({ page }) => {
		const headers = await csrfHeaders(page);
		const made = await page.request.post('/api/tickets', {
			headers,
			data: { title: 'e2e long title ticket' }
		});
		expect(made.status()).toBe(201);
		const { ticket } = (await made.json()) as { ticket: { id: number } };
		const long = 'Die Druckerwarteschlange im Lager hängt seit dem Update '.repeat(40);
		try {
			await page.route(new RegExp(`/api/tickets/${ticket.id}$`), async (route) => {
				if (route.request().method() !== 'GET') return route.fallback();
				const response = await route.fetch();
				const body = (await response.json()) as { title?: string; data?: { title?: string } };
				if (body.data) body.data.title = long;
				else body.title = long;
				await route.fulfill({ response, json: body });
			});
			await page.goto(`${UI}/tickets?ticket=${ticket.id}`);
			const sheet = page.getByRole('dialog');
			await expect(sheet.getByRole('heading', { name: /Die Druckerwarteschlange/ })).toBeVisible();
			const header = (await sheet.locator('.sheet-header').boundingBox())!;
			expect(header.height).toBeLessThanOrEqual(844 / 2);
			await expect(sheet.locator('.ticket-facts')).toBeInViewport();
			await expect(sheet.getByRole('button', { name: 'Edit ticket' })).toBeInViewport();
			await expect(sheet.getByRole('button', { name: 'Close' }).first()).toBeInViewport();
		} finally {
			await page.request.delete(`/api/tickets/${ticket.id}`, { headers });
		}
	});
});
