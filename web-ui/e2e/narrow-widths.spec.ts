/**
 * Layouts at the widths where the menu beside the page takes its share of
 * a laptop's window: Home keeps no empty column at 1024, 1280 and 1440 px
 * (#1111) and keeps Client setup addresses readable (#1124). Devices
 * fits beside the menu (#1119), and the viewer's bar at 720 px keeps the device's tab and
 * Disconnect in the window on a device with a support package (#1112).
 *
 * The viewer test needs the console with ND_DEV_MOCK_REMOTE=1, like the
 * viewer tests in remote.spec.ts; skipped without it.
 */
import type { Locator, Page } from '@playwright/test';
import { test, expect } from './fixtures.ts';
import { UI } from './roles.ts';

const MOCK_DEVICE = '900100012';
const MESH_DEVICE = '900100001';
/** The package line: the name and the time left (written in the browser's locale) */
const PACKAGE = /^Business Care, 15 hrs? 40 min/;

async function box(l: Locator) {
	const b = await l.boundingBox();
	expect(b, 'the element is drawn').not.toBeNull();
	return b!;
}

test.describe('Devices', () => {
	test.use({ role: 'super_admin' });

	for (const width of [1280, 1024]) {
		test(`at ${width} px keeps the row and its tools in view`, async ({ page }) => {
			await page.setViewportSize({ width, height: 900 });
			await page.route(/\/api\/devices(\?|$)/, async (route) => {
				const response = await route.fetch();
				const body = await response.json();
				const devices = (body.data.devices as { id: string }[]).map((device) => {
					if (device.id === MOCK_DEVICE) {
						return { ...device, response_blocked: true, tags: ['office'], platform: 'Windows 11 Pro' };
					}
					if (width === 1280 && device.id === MESH_DEVICE) return { ...device, device_type: 'mesh_agent' };
					return device;
				});
				await route.fulfill({ response, json: { ...body, data: { ...body.data, devices } } });
			});
			await page.goto(`${UI}/devices`);
			const table = page.locator('.devices-table .table-scroll');
			const row = table.locator(`tr[data-key="${MOCK_DEVICE}"]`);
			await expect(row.locator('.col-status')).toContainText('New sessions blocked');
			await page.evaluate(() => document.fonts.ready);
			const platform = row.locator('.col-platform .platform-name');
			if (width === 1280) {
				await expect(platform).toHaveText('Windows 11');
				await expect(platform).toBeVisible();
				expect
					.soft(await platform.evaluate((el) => el.scrollWidth - el.clientWidth), 'Windows 11 fits')
					.toBe(0);
				await expect(row.locator('.col-type')).toHaveCount(0);
				const warning = row.locator('.col-status .status').filter({ hasText: 'New sessions blocked' });
				expect(
					await warning.evaluate((el) =>
						Math.round(el.getBoundingClientRect().height / parseFloat(getComputedStyle(el).lineHeight))
					),
					'the warning takes at most two lines'
				).toBeLessThanOrEqual(2);
			}

			const toolbar = page.locator('.devices-toolbar');
			const lines = await toolbar
				.locator('.toolbar-search, .status-filter, .toolbar-end > *')
				.evaluateAll((controls) => {
					const centers = controls
						.map((control) => control.getBoundingClientRect())
						.filter((rect) => rect.height > 0)
						.map((rect) => Math.round(rect.top + rect.height / 2));
					return new Set(centers).size;
				});
			expect.soft(lines, 'tools fit on at most two lines').toBeLessThanOrEqual(2);
			expect
				.soft(await table.evaluate((el) => el.scrollWidth - el.clientWidth), 'no sideways scroll')
				.toBe(0);
			const columns = ['id', 'name', 'platform', 'seen', 'status', 'tags', 'actions'];
			if (width === 1024) columns.push('type');
			for (const column of columns) {
				const cell = row.locator(`.col-${column}`);
				await expect.soft(cell, `${column} is present`).toBeVisible();
				expect.soft(await cell.evaluate((el) => el.scrollWidth - el.clientWidth), `${column} fits`).toBe(0);
			}
			const menu = row.getByRole('button', { name: /^Actions:/ });
			const frame = await box(table);
			const button = await box(menu);
			expect
				.soft(button.x + button.width, 'the row menu ends inside the table')
				.toBeLessThanOrEqual(frame.x + frame.width);
			await menu.click();
			await expect(page.getByRole('menu')).toBeVisible();
			expect(await table.evaluate((el) => el.scrollLeft)).toBe(0);

			if (width === 1280) {
				await page.keyboard.press('Escape');
				const chooser = page.getByRole('button', { name: 'Columns', exact: true });
				await chooser.click();
				const type = page.getByRole('checkbox', { name: 'Type', exact: true });
				await expect(type).not.toBeChecked();
				await page.getByRole('checkbox', { name: 'Full OS details' }).check();
				await expect(platform).toHaveText('Windows 11 Pro');
				await expect(platform).toBeVisible();
				expect(await platform.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
				expect(await table.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);

				await type.check();
				await expect(row.locator('.col-type')).toHaveText('RustDesk');
				await page.reload();
				await expect(row.locator('.col-type')).toHaveText('RustDesk');
				await chooser.click();
				await type.uncheck();
				await expect(row.locator('.col-type')).toHaveCount(0);
				await page.keyboard.press('Escape');

				await row.locator('.col-name .row-open').click();
				const panel = page.getByRole('dialog');
				await expect(panel.getByText('RustDesk', { exact: true })).toBeVisible();
				await page.keyboard.press('Escape');
				await page.getByRole('button', { name: 'Mesh agents', exact: true }).click();
				await expect(row).toHaveCount(0);
				await expect(table.locator(`tr[data-key="${MESH_DEVICE}"]`)).toBeVisible();
			}
		});
	}
});

test.describe('Home', () => {
	test.use({ role: 'super_admin' });

	/** The widget of the board with this heading */
	const widget = (page: Page, name: string) =>
		page.locator('.board-item').filter({ has: page.getByRole('heading', { name, exact: true }) });

	test('at 1280 px shows the whole Client setup addresses', async ({ page }) => {
		await page.setViewportSize({ width: 1280, height: 900 });
		const relay = 'desk.fernhill-it.example:21117';
		const api = 'https://desk.fernhill-it.example';
		await page.route('**/api/dashboard/client-config**', async (route) => {
			const response = await route.fetch();
			const body = await response.json();
			await route.fulfill({
				response,
				json: { ...body, data: { ...body.data, relay_server: relay, api_url: api } }
			});
		});
		await page.goto(`${UI}/`);
		const setup = widget(page, 'Client setup');
		await setup.locator('details summary').click();
		for (const address of [relay, api]) {
			const value = setup.locator('code').filter({ hasText: address });
			await expect(value).toHaveText(address);
			await expect(value).toBeVisible();
			await expect
				.poll(() => value.evaluate((el) => el.scrollWidth - el.clientWidth), `${address} fits`)
				.toBe(0);
		}
	});

	for (const width of [1024, 1280, 1440]) {
		test(`at ${width} px fills its columns without an empty one`, async ({ page }) => {
			await page.setViewportSize({ width, height: 900 });
			await page.goto(`${UI}/`);
			const attention = widget(page, 'Needs attention');
			const devices = widget(page, 'Devices');
			const setup = widget(page, 'Client setup');
			const trends = widget(page, 'Trends');
			for (const w of [attention, devices, setup, trends]) await expect(w).toBeVisible();
			// The widgets measure their height after the first frame
			await page.waitForTimeout(300);
			const [a, d, s, t] = [await box(attention), await box(devices), await box(setup), await box(trends)];
			// From 1280 px (the board about 900 px wide) the three short widgets share the first row
			if (width >= 1280) {
				expect(Math.abs(s.y - a.y), 'Client setup beside Needs attention').toBeLessThan(2);
				expect(new Set([a.x, d.x, s.x].map(Math.round)).size, 'three columns').toBe(3);
			}
			// Trends starts beside Client setup, not after its end: no column stays empty under the others
			expect(t.y, 'Trends begins before Client setup ends').toBeLessThan(s.y + s.height);
		});
	}
});

test.describe('viewer bar', () => {
	test.use({ role: 'admin', viewport: { width: 720, height: 700 } });

	test('at 720 px with a support package keeps the tab and Disconnect in the window', async ({ page }) => {
		const mock = await page.request.get(`/api/remote/viewer/${MOCK_DEVICE}?mock=1`);
		test.skip(
			!(mock.ok() && (await mock.json()).mock_remote),
			'the console runs without ND_DEV_MOCK_REMOTE=1'
		);
		test.slow();
		await page.route('**/api/panel/billing/check**', (r) =>
			r.fulfill({
				json: {
					allowed: true,
					contract_id: 7,
					package_name: 'Business Care',
					remaining_minutes: 940,
					org_name: 'Fernhill IT',
					device_name: 'Reception'
				}
			})
		);
		await page.goto(`${UI}/devices`);
		await page.waitForLoadState('networkidle');
		const checked = page.waitForResponse((r) => r.url().includes('/api/panel/billing/check'));
		await page.goto(`${UI}/remote/${MOCK_DEVICE}?mock=1`);
		await expect(page.locator('.session-panel.streaming')).toBeVisible({ timeout: 60_000 });
		await checked;
		const controls = page.getByRole('group', { name: 'Session controls' });
		const disconnect = controls.getByRole('button', { name: 'Disconnect', exact: true });
		const more = controls.getByRole('button', { name: 'More', exact: true });
		// Disconnect keeps its word and sits whole inside the window, and so does the device's tab
		await expect
			.poll(async () => {
				const b = await disconnect.boundingBox();
				return b ? b.x + b.width : Infinity;
			}, 'Disconnect ends inside the window')
			.toBeLessThanOrEqual(720);
		const d = await box(disconnect);
		expect(d.x, 'Disconnect starts inside the window').toBeGreaterThanOrEqual(0);
		await expect(disconnect).toContainText('Disconnect');
		const tb = await box(page.getByRole('tab', { selected: true }));
		expect(tb.x, 'the device tab starts inside the window').toBeGreaterThanOrEqual(0);
		expect(tb.width, 'the device tab shows').toBeGreaterThan(40);
		expect(tb.x + tb.width, 'the device tab ends before the controls').toBeLessThanOrEqual(d.x);
		// The package line has no room in the bar: it heads the session's items in More
		await more.click();
		await expect(page.getByRole('menu').getByRole('group', { name: PACKAGE })).toBeVisible();
		await page.keyboard.press('Escape');
		// A wide window has room for the package line again
		await page.setViewportSize({ width: 1600, height: 900 });
		await expect(controls.getByText(PACKAGE)).toBeVisible();
		await page.setViewportSize({ width: 720, height: 700 });
		await expect(controls.getByText(PACKAGE)).toHaveCount(0);
		// Reachable by keyboard and by mouse: the session ends
		await disconnect.focus();
		await expect(disconnect).toBeFocused();
		await disconnect.click();
		await expect(page.locator('.overlay-status')).toHaveText(/You ended the session/);
	});
});
