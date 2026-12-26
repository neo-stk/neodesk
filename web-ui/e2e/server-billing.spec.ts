/**
 * Billing (/billing; /commercialization leads there), once per role: the
 * page needs billing.view; New package, Assign package and the row menus
 * need billing.manage; Write report billing.reports; Export billing.export.
 * Deep links: ?tab=sessions opens the Sessions tab, ?settings=1 opens the
 * billing settings. axe on both tabs, the month preview, the session details and the report dialog. An
 * admin creates a package and deletes it again.
 */
import type { Page } from '@playwright/test';
import {
	test,
	expect,
	entryTab,
	expectNoAxeViolations,
	expectPlace,
	type Problems,
	boot
} from './fixtures.ts';
import { UI, type Role } from './roles.ts';

const ROLES: Role[] = ['admin', 'super_admin', 'server_admin', 'global_admin', 'operator', 'viewer'];

/**
 * The admin run creates a package and deletes it again while the other
 * runs (the other roles, the other browser) load the same list. A page
 * that listed that package asks for its month after it is gone, and the
 * server rightly answers 404 (Chromium logs the failed load too). Those
 * answers are allowed for the e2e packages of other runs, by their IDs
 * from the list: a 404 for any other package, or for this run's own,
 * still fails the test.
 */
function allowGonePackages(page: Page, problems: Problems, own: () => string): void {
	page.on('response', async (r) => {
		if (
			r.request().method() !== 'GET' ||
			!r.ok() ||
			!new URL(r.url()).pathname.endsWith('/api/panel/billing/packages')
		) {
			return;
		}
		const body = (await r.json().catch(() => null)) as {
			packages?: { id?: unknown; name?: unknown }[];
		} | null;
		for (const p of body?.packages ?? []) {
			if (typeof p.name !== 'string' || !p.name.startsWith('e2e package ') || p.name === own()) continue;
			const id = String(p.id).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
			problems.allow.push(
				new RegExp(`^http 404: GET \\S+/api/panel/billing/packages/${id}/preview(\\?|$)`),
				/^console: Failed to load resource: the server responded with a status of 404 \(Not Found\)$/
			);
		}
	});
}

for (const role of ROLES) {
	test.describe(`billing as ${role}`, () => {
		test.use({ role });

		test('packages follow billing.view and billing.manage', async ({ page, problems }) => {
			let own = '';
			allowGonePackages(page, problems, () => own);
			await page.goto(`${UI}/billing?tab=packages`);
			// The console's start (session, strings) can take more than 5 s on a busy server
			await expect(page.getByRole('heading', { level: 1 })).toBeVisible({ timeout: 20_000 });
			const { can } = await boot(page);
			if (!can('billing.view')) {
				await expect(page.locator('.package-new')).toHaveCount(0);
				return;
			}
			await expect(page.locator('.package-new')).toHaveCount(can('billing.manage') ? 1 : 0);
			await expect(page.locator('.contract-new')).toHaveCount(can('billing.manage') ? 1 : 0);
			// The admin run's package may be deleted meanwhile: look at a lasting one
			const pkg = page
				.locator('.packages-table tbody tr[data-key]')
				.filter({ hasNotText: /e2e package/ })
				.first();
			await expect(pkg).toBeVisible({ timeout: 15_000 });
			await expect(pkg.getByRole('button', { name: /^Actions for/ })).toHaveCount(
				can('billing.manage') ? 1 : 0
			);
			await expectNoAxeViolations(page);

			// The month preview from a click on the row
			await pkg.locator('.row-open').click();
			const sheet = page.getByRole('dialog');
			await expect(sheet).toBeVisible();
			await expect(sheet.locator('.facts')).toBeVisible();
			await expectNoAxeViolations(page);
			await page.keyboard.press('Escape');
			await expect(sheet).toBeHidden();

			// ?settings=1 opens the billing settings
			await page.goto(`${UI}/billing?settings=1`);
			await expect(page.locator('#billing-settings-panel details')).toHaveAttribute('open', '');
			// The options can be changed with billing.manage; a change brings the save bar
			const helpMail = page.getByRole('checkbox', { name: 'Send email for new help requests' });
			if (can('billing.manage')) {
				await expect(helpMail).toBeEnabled();
				await helpMail.click();
				const bar = page.getByRole('region', { name: 'Unsaved changes' });
				await expect(bar).toBeVisible();
				await bar.getByRole('button', { name: 'Discard' }).click();
				await expect(bar).toBeHidden();
			} else {
				await expect(helpMail).toBeDisabled();
			}
			// The page itself was checked above. Scrolled down to the settings, the
			// buttons at the top sit under the sticky top bar, and axe's target-size
			// rule counts a covered button as too small: here only the settings
			await expectNoAxeViolations(page, '#billing-settings-panel');

			if (role !== 'admin') return;
			await page.evaluate(() => window.scrollTo(0, 0));
			const name = (own = `e2e package ${Date.now()}`);
			await page.locator('.package-new').click();
			await expect(sheet).toBeVisible();
			await expectNoAxeViolations(page);
			await sheet.getByLabel('Name', { exact: true }).fill(name);
			await sheet.locator('.package-save').click();
			await expect(sheet).toBeHidden();
			const row = page.locator('.packages-table tbody tr', { hasText: name });
			await expect(row).toHaveCount(1);
			await row.getByRole('button', { name: /^Actions for/ }).click();
			await page.getByRole('menu').locator('.act-delete').click();
			await page.getByRole('dialog').getByRole('button', { name: 'Delete package' }).click();
			await expect(row).toHaveCount(0);
		});

		test('sessions follow billing.reports and billing.export', async ({ page }) => {
			// The old address leads to the Billing page with its tab
			await page.goto(`${UI}/commercialization?tab=sessions`);
			await expect(page).toHaveURL(/\/billing\?tab=sessions$/, { timeout: 20_000 });
			await expect(page.getByRole('heading', { level: 1 })).toBeVisible({ timeout: 20_000 });
			const { can } = await boot(page);
			if (!can('billing.view')) return;
			await expectPlace(page, 'Billing', 'Sessions');
			await expect(entryTab(page, 'Sessions')).toHaveAttribute('aria-current', 'page');
			await expect(page.locator('.sessions-refresh')).toBeVisible();
			await expect(page.getByRole('button', { name: 'Export' })).toHaveCount(can('billing.export') ? 1 : 0);
			const rows = page.locator('.sessions-table tbody tr[data-key]');
			await expect(rows.first()).toBeVisible({ timeout: 15_000 });
			if (!can('billing.reports')) await expect(page.locator('.write-report')).toHaveCount(0);
			await expectNoAxeViolations(page);

			await rows.first().locator('.session-details').click();
			await expect(page.getByRole('dialog')).toBeVisible();
			await expectNoAxeViolations(page);
			await page.keyboard.press('Escape');

			const write = page.locator('.write-report').first();
			if (can('billing.reports') && (await write.count())) {
				await write.click();
				const dialog = page.getByRole('dialog');
				await expect(dialog.locator('textarea')).toBeVisible();
				await expectNoAxeViolations(page);
				await dialog.getByRole('button', { name: 'Cancel' }).click();
				await expect(dialog).toBeHidden();
			}
		});
	});
}
