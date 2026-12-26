/**
 * Help requests, tickets, chat and network tools, once per role: each page
 * offers exactly what the role's permissions allow (and what it offers the
 * server accepts), the main tasks work, and axe finds nothing in the page,
 * its menus, sheets and dialogs. Writes are undone (a created ticket is
 * deleted again); nothing else changes the demo data.
 */
import type { Page } from '@playwright/test';
import { test, expect, expectNoAxeViolations, boot } from './fixtures.ts';
import { UI, type Role } from './roles.ts';

const ROLES: Role[] = ['admin', 'super_admin', 'server_admin', 'global_admin', 'operator', 'viewer'];

const forbidden = (page: Page) =>
	page.getByRole('heading', { level: 1, name: "You don't have access to this page" });

// With the side column a 1280 px window leaves the list about 600 px: the
// actions of a request (Accept, Connect, Chat, Mark resolved) stay inside
// it instead of running out of the table, where the last one was cut off.
test.describe('help requests in a 1280 px window', () => {
	test.use({ role: 'operator', viewport: { width: 1280, height: 900 } });

	test('every action button of a request is inside the list', async ({ page }) => {
		await page.goto(`${UI}/help-requests`);
		await page.getByRole('group', { name: 'Status' }).getByRole('button', { name: 'All' }).click();
		await expect(page.locator('.hr-table tbody tr[data-key]').first()).toBeVisible();
		const out = await page.evaluate(() => {
			const box = document.querySelector('.hr-table')!.getBoundingClientRect();
			return [...document.querySelectorAll('.hr-table tbody tr[data-key] .hr-actions .btn')]
				.filter((b) => b.getBoundingClientRect().right > box.right + 0.5)
				.map((b) => (b as HTMLElement).innerText.trim());
		});
		expect(out).toEqual([]);
	});
});

for (const role of ROLES) {
	test.describe(`support pages as ${role}`, () => {
		test.use({ role });

		test('help requests: the list needs chat.support, actions follow the permissions', async ({ page }) => {
			await page.goto(`${UI}/help-requests`);
			await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
			const { can } = await boot(page);
			if (!can('chat.support')) {
				// P17: one sentence instead of a list whose API answers 403
				await expect(page.locator('.notice')).toBeVisible();
				await expect(page.locator('.hr-table')).toHaveCount(0);
				await expectNoAxeViolations(page);
				return;
			}
			await page.getByRole('group', { name: 'Status' }).getByRole('button', { name: 'All' }).click();
			await expect(page.locator('.hr-table tbody tr[data-key]').first()).toBeVisible();
			await expectNoAxeViolations(page);
			const connect = page.locator('.hr-connect .btn');
			if (can('device.connect') && (await connect.count())) {
				await connect.first().click();
				await expect(page.getByRole('menu')).toBeVisible();
				await expectNoAxeViolations(page);
				await page.keyboard.press('Escape');
			} else {
				expect(await connect.count()).toBe(0);
			}
			// A click on a row opens the device panel (device.view)
			await page.locator('.hr-table tbody tr[data-key] .row-open').first().click();
			await expect(page.getByRole('dialog')).toHaveCount(can('device.view') ? 1 : 0);
			if (can('device.view')) await page.keyboard.press('Escape');
		});

		test('tickets: New, Edit and Delete only with device.edit; a ticket opens in a sheet', async ({
			page
		}) => {
			await page.goto(`${UI}/tickets`);
			await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
			const { can } = await boot(page);
			const canEdit = can('device.edit');
			await expect(page.getByRole('button', { name: 'New ticket' })).toHaveCount(canEdit ? 1 : 0);
			const rows = page.locator('.tickets-table tbody tr[data-key]');
			await expect(rows.first().or(page.locator('.tickets-table .state-cell'))).toBeVisible();
			await expectNoAxeViolations(page);
			expect((await page.locator('.tickets-table tbody [aria-haspopup="menu"]').count()) > 0).toBe(
				canEdit && (await rows.count()) > 0
			);
			// Another role's run may delete its own "e2e <role> ticket" meanwhile: open a lasting one
			const lasting = rows.filter({ hasNotText: /e2e \w+ ticket/ });
			if (!(await lasting.count())) return;

			await lasting.first().locator('.row-open').click();
			const sheet = page.getByRole('dialog');
			await expect(sheet.locator('.ticket-facts')).toBeVisible();
			await expect(sheet.getByRole('button', { name: 'Edit ticket' })).toHaveCount(canEdit ? 1 : 0);
			await expect(sheet.getByRole('button', { name: 'Delete ticket' })).toHaveCount(canEdit ? 1 : 0);
			await expect(sheet.getByRole('group', { name: 'Status and assignee' })).toHaveCount(canEdit ? 1 : 0);
			// A43: commenting needs device.edit
			await expect(sheet.getByRole('textbox', { name: 'New comment' })).toHaveCount(canEdit ? 1 : 0);
			await expectNoAxeViolations(page);
			await page.keyboard.press('Escape');
			await expect(sheet).toBeHidden();

			if (!canEdit) return;
			// P20/A11: every role the page offers New ticket to can create, change and delete one
			await page.getByRole('button', { name: 'New ticket' }).click();
			const form = page.getByRole('dialog');
			await form.getByRole('textbox', { name: 'Title' }).fill(`e2e ${role} ticket`);
			await expectNoAxeViolations(page);
			await form.getByRole('button', { name: 'Create ticket' }).click();
			const detail = page.getByRole('dialog');
			await expect(detail.getByRole('heading', { name: new RegExp(`e2e ${role} ticket`) })).toBeVisible();
			await detail.getByRole('button', { name: 'Mark in progress' }).click();
			await expect(detail.locator('.sheet-status')).toContainText('Ticket updated');
			await detail.getByRole('button', { name: 'Delete ticket' }).click();
			const confirm = page.getByRole('dialog').last();
			await expectNoAxeViolations(page);
			await confirm.getByRole('button', { name: 'Delete ticket' }).click();
			await expect(page.locator('.tickets-table')).not.toContainText(`e2e ${role} ticket`);
		});

		test('chat: needs Support chat or Team chat; the sections, the list and a new conversation', async ({
			page
		}) => {
			await page.goto(`${UI}/chat`);
			await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
			const { can } = await boot(page);
			if (!can('chat.support') && !can('chat.team')) {
				// The chat needs Support chat or Team chat, as its API does (PA4, A242)
				await expect(forbidden(page)).toBeVisible();
				await expect(page.getByRole('button', { name: 'New', exact: true })).toHaveCount(0);
				await expectNoAxeViolations(page);
				return;
			}
			const list = page.locator('.chat-list');
			await expect(list.locator('.rows, .chat-list-empty').first()).toBeVisible({ timeout: 20_000 });
			await expectNoAxeViolations(page);
			await list.getByRole('button', { name: 'New', exact: true }).click();
			await expect(page.getByRole('dialog')).toBeVisible();
			await expectNoAxeViolations(page);
			await page.keyboard.press('Escape');
			if (can('chat.team') && can('chat.support')) {
				await page
					.getByRole('tablist', { name: 'Chat sections' })
					.getByRole('tab', { name: /^Team/ })
					.click();
				await expect(page).toHaveURL(/s=team/);
				await expect(list.locator('.rows, .chat-list-empty').first()).toBeVisible();
				await expectNoAxeViolations(page);
			}
		});

		test('network tools: tools and groups follow the permissions; #crypto opens its group', async ({
			page
		}) => {
			await page.goto(`${UI}/toolkit#crypto`);
			await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
			const { can } = await boot(page);
			if (!can('device.connect')) {
				// The toolkit section needs device.connect: server_admin keeps no network tools (A46)
				await expect(forbidden(page)).toBeVisible();
				await expectNoAxeViolations(page);
				return;
			}
			await expect(page.getByRole('tab', { name: 'Passwords and hashes' })).toHaveAttribute(
				'aria-selected',
				'true'
			);
			await page.getByRole('tab', { name: 'Network' }).click();
			await expect(page).toHaveURL(/#network$/);
			await expect(page.locator('#tool-ping')).toHaveCount(1);
			await expect(page.locator('#tool-ssl')).toHaveCount(1);
			await expect(page.getByRole('tab', { name: 'Server' })).toHaveCount(can('metrics.view') ? 1 : 0);
			await page.locator('#tool-ssl summary').click();
			await expectNoAxeViolations(page);
			// A hash runs on the server and comes back
			await page.getByRole('tab', { name: 'Passwords and hashes' }).click();
			await page.locator('#tool-hash summary').click();
			await page.getByRole('textbox', { name: 'Text' }).first().fill('neodesk');
			await page.locator('#tool-hash').getByRole('button', { name: 'Calculate hash' }).click();
			await expect(page.locator('#tool-hash .code-block')).toHaveText(/^[0-9a-f]{64}$/);
			await expectNoAxeViolations(page);
		});
	});
}
