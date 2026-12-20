/**
 * Clients and enrollment pages, once per role: each page opens for exactly
 * the roles its route lets in (the others see the "no access" page instead
 * of failing requests), every visible action matches the permissions, and
 * axe finds nothing in the page or in the sheet and dialogs it opens.
 * Nothing is saved: dialogs and sheets are closed with Cancel or Escape.
 */
import type { Page } from '@playwright/test';
import { test, expect, expectNoAxeViolations, expectPlace } from './fixtures.ts';
import { UI, type Role } from './roles.ts';

const ROLES: Role[] = ['admin', 'super_admin', 'server_admin', 'global_admin', 'operator', 'viewer'];
const ADMIN_ROLES: Role[] = ['admin', 'super_admin', 'server_admin', 'global_admin'];

async function permissions(page: Page): Promise<string[]> {
	return page.evaluate(async () => {
		const res = await fetch('/api/console/bootstrap', { headers: { Accept: 'application/json' } });
		const boot = (await res.json()) as { permissions: string[]; is_super_admin: boolean };
		return boot.is_super_admin ? ['*'] : boot.permissions;
	});
}

const has = (perms: string[], p: string) => perms.includes('*') || perms.includes(p);

/** Add computers is for the accounts that let computers join; technicians and viewers get the no-access page */
const joins = (perms: string[]) => has(perms, 'enrollment.manage') || has(perms, 'enrollment.approve');

async function expectNoAccess(page: Page) {
	await expect(page.getByRole('heading', { level: 1, name: /access/i })).toBeVisible();
	await expectNoAxeViolations(page);
}

for (const role of ROLES) {
	test.describe(`clients and enrollment as ${role}`, () => {
		test.use({ role });

		test('enrollment requests', async ({ page }) => {
			await page.goto(`${UI}/registrations`);
			await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
			const perms = await permissions(page);
			if (!has(perms, 'enrollment.approve')) return expectNoAccess(page);

			const table = page.locator('.registrations-table');
			await expect(table.locator('tbody tr').first()).toBeVisible();
			await expect(page.getByRole('searchbox')).toBeVisible();
			await expectNoAxeViolations(page);

			// All requests, then the first row's sheet: facts, and the approve form for a waiting one
			await page.getByRole('button', { name: 'All', exact: true }).click();
			const first = table.locator('tbody tr[data-key]').first();
			if ((await first.count()) === 0) return;
			const waiting = (await first.getAttribute('class'))?.includes('is-pending');
			await first.locator('.row-open').click();
			const sheet = page.getByRole('dialog');
			await expect(sheet).toBeVisible();
			await expect(sheet.locator('.facts').first()).toContainText(/\d/);
			if (waiting) await expect(sheet.getByRole('button', { name: 'Approve', exact: true })).toBeVisible();
			await expectNoAxeViolations(page);
			await page.keyboard.press('Escape');
			await expect(sheet).toBeHidden();

			// The row menu: Copy ID always; Delete record only with enrollment.manage on decided LAN requests
			await first.getByRole('button', { name: /^Actions:/ }).click();
			const menu = page.getByRole('menu');
			await expect(menu.locator('.act-copy')).toBeVisible();
			if (!has(perms, 'enrollment.manage')) await expect(menu.locator('.act-delete')).toHaveCount(0);
			await page.keyboard.press('Escape');

			// Reject asks first, in a dialog
			if (waiting) {
				await first.locator('.act-reject').click();
				const dialog = page.getByRole('dialog');
				await expect(dialog).toBeVisible();
				await expectNoAxeViolations(page);
				await dialog.getByRole('button', { name: 'Cancel' }).click();
				await expect(dialog).toBeHidden();
			}
		});

		test('client setup', async ({ page }) => {
			await page.goto(`${UI}/devices/add?tab=manual`);
			await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
			const perms = await permissions(page);
			if (!joins(perms)) return expectNoAccess(page);
			// Every role that lets computers join reads the values
			await expect(page.locator('.keys-facts').first().locator('.value-field').first()).toBeVisible();
			await expect(page.getByRole('img', { name: /QR/i })).toBeVisible();
			await expectNoAxeViolations(page);

			await page.locator('.keys-scripts summary').click();
			await expect(page.locator('.keys-scripts .api-key')).not.toHaveText('…');
			// Only a super admin sees the whole key: it acts on the server's API (L387)
			await expect(page.locator('.show-api-key')).toHaveCount(perms.includes('*') ? 1 : 0);
			// Next steps: each link needs its page's permission
			const next = page.locator('[aria-labelledby="keys-next-title"]');
			await expect(next.getByRole('link', { name: 'Tokens & codes' })).toHaveCount(
				has(perms, 'enrollment.manage') ? 1 : 0
			);
			await expect(next.getByRole('link', { name: 'Pairing codes' })).toHaveCount(
				has(perms, 'enrollment.approve') ? 1 : 0
			);
			await expectNoAxeViolations(page);
		});

		test('device tokens', async ({ page }) => {
			await page.goto(`${UI}/devices/add?tab=tokens`);
			await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
			const perms = await permissions(page);
			if (!joins(perms)) return expectNoAccess(page);
			// Add computers offers only the tabs the account may use
			if (!has(perms, 'enrollment.manage')) return expect(page).not.toHaveURL(/tab=tokens/);

			await expect(page.getByRole('radiogroup')).toBeVisible();
			await expectNoAxeViolations(page);
			await page.locator('.act-create').click();
			const dialog = page.getByRole('dialog');
			await expect(dialog).toBeVisible();
			// The folder and policy pickers arrive after the dialog opens and move
			// its buttons: click once they are in
			await expect(dialog.locator('form')).toHaveAttribute('aria-busy', 'false');
			// Name is required: the dialog stays and says so
			await dialog.locator('.token-save').click();
			await expect(dialog.locator('[aria-invalid="true"]')).toBeFocused();
			await expectNoAxeViolations(page);
			await page.keyboard.press('Escape');
			await expect(dialog).toBeHidden();
			await expect(page.locator('.act-create')).toBeFocused();

			await page.locator('.act-bulk').click();
			await expect(dialog).toBeVisible();
			await expectNoAxeViolations(page);
			await dialog.getByRole('button', { name: 'Cancel' }).click();
		});

		test('pairing codes', async ({ page }) => {
			await page.goto(`${UI}/devices/add?tab=pairing`);
			await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
			const perms = await permissions(page);
			if (!joins(perms)) return expectNoAccess(page);
			if (!has(perms, 'enrollment.approve')) return expect(page).not.toHaveURL(/tab=pairing/);
			await expect(page.locator('.pairing-generate')).toBeVisible();
			await expect(page.getByRole('table')).toBeVisible();
			await expectNoAxeViolations(page);
		});

		test('NeoDesk Companion', async ({ page }) => {
			await page.goto(`${UI}/devices/add?tab=companion`);
			await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
			const perms = await permissions(page);
			if (!joins(perms)) return expectNoAccess(page);
			if (!ADMIN_ROLES.includes(role)) return expect(page).not.toHaveURL(/tab=companion/);
			await expect(page.locator('.companion-import')).toHaveCount(has(perms, 'enrollment.manage') ? 1 : 0);
			// Step 3 is plain text; Pair with code opens the pairing dialog on the Pairing codes tab
			const pair = page.locator('main').getByRole('link', { name: 'Pair with code' });
			await expect(pair).toHaveCount(has(perms, 'enrollment.approve') ? 1 : 0);
			if (has(perms, 'enrollment.approve'))
				await expect(pair).toHaveAttribute('href', `${UI}/devices/add?tab=pairing&pair=1`);
			await expect(page.getByRole('link', { name: 'Open the download page' })).toHaveAttribute(
				'target',
				'_blank'
			);
			await expect(page.locator('main').getByRole('link', { name: 'Client app branding' })).toHaveCount(
				has(perms, 'branding.edit') ? 1 : 0
			);
			await expectNoAxeViolations(page);
		});

		test('client app branding', async ({ page }) => {
			// Its old page leads to its part of Settings › Branding
			await page.goto(`${UI}/client-branding`);
			await expect(page).toHaveURL(/\/settings\?tab=brand#client-app$/);
			const perms = await permissions(page);
			// Technicians and viewers have no tab of Settings
			if (!has(perms, 'branding.edit') && !has(perms, 'server.config')) return expectNoAccess(page);
			await expectPlace(page, 'Appearance', 'Branding');
			if (!has(perms, 'branding.edit')) {
				await expect(page.locator('#client-app')).toHaveCount(0);
				return;
			}
			// In NeoDesk mode the client app's fields wait behind the branding mode
			await expect(page.locator('.branding-form[aria-busy="false"]')).toBeVisible({ timeout: 20_000 });
			const own = page.getByRole('radio', { name: 'Your own branding' });
			const wasCustom = await own.isChecked();
			if (!wasCustom) await own.check();
			// The client app's part has loaded once it says when it was saved
			await expect(page.locator('#client-app .cb-revision')).not.toBeEmpty();
			const support = page.getByRole('textbox', { name: 'Support contact' });
			// The preview follows the form; the tab's save bar names the change
			const before = await support.inputValue();
			await support.fill('Preview Test');
			// One preview shows: beside the fields on wide screens, in the group below that
			const shown = page.locator('.cb-pv-support').filter({ visible: true });
			await expect(shown).toHaveCount(1);
			await expect(shown).toHaveText('Preview Test');
			const bar = page.getByRole('region', { name: 'Unsaved changes' });
			await expect(bar).toContainText('Client app: Support contact');
			await expectNoAxeViolations(page);
			await support.fill(before);
			if (!wasCustom) await page.getByRole('radio', { name: 'NeoDesk', exact: true }).check();
			await expect(bar).toHaveCount(0);
		});
	});
}
