import { test, expect } from './fixtures.ts';
import { UI } from './roles.ts';

/**
 * Settings, Integrations & mail, Wazuh on a server without a Wazuh connection:
 * one sentence says so and one link leads to where the connection is set
 * up (the Wazuh section of Integrations & mail, Notification channels).
 */

test.use({ role: 'super_admin' });

test('says no connection is set up and leads to setting one up', async ({ page }) => {
	await page.route(/\/api\/integrations\/wazuh\/connections(\?|$)/, async (route) => {
		if (route.request().method() !== 'GET') return route.fallback();
		const response = await route.fetch();
		const body = await response.json();
		const data = body.data ?? body;
		data.connections = [];
		await route.fulfill({ response, json: body });
	});
	await page.goto(`${UI}/settings/wazuh`);
	const main = page.locator('#main-content');
	await expect(main.getByText('No Wazuh connection is set up.')).toBeVisible();
	const setUp = main.getByRole('link', { name: 'Set up the Wazuh connection' });
	await expect(setUp).toBeVisible();
	await setUp.click();
	await expect(page).toHaveURL(/\/settings\?tab=integrations#wazuh-section$/);
	await expect(page.locator('#wazuh-section')).toBeVisible();
});
