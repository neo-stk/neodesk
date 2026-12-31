import type { Page } from '@playwright/test';
import { test, expect, expectNoAxeViolations, tabTo, csrfHeaders } from './fixtures.ts';
import { UI } from './roles.ts';
import { parseColor, ratio } from '../tests/contrast.ts';

/**
 * Roles and permissions, the first-time admin's task "let helpdesk staff
 * connect to devices but not delete them": pick the role, turn on Connect
 * to devices, turn off Delete devices, save, read the toast, undo. Once
 * with the mouse and once with the keyboard alone. The role is Guest link
 * issuer, which no e2e account has; it starts with Delete devices allowed
 * by an override, and every test puts it back to its defaults.
 */

test.use({ role: 'super_admin' });
// The tests change the same role one after the other
test.describe.configure({ mode: 'serial' });

const ROLE = 'guest_issuer';

async function batch(page: Page, changes: { permission: string; granted: boolean | null }[]) {
	const r = await page.request.post('/api/panel/role-permissions/batch', {
		headers: { ...(await csrfHeaders(page)), 'Content-Type': 'application/json' },
		data: JSON.stringify({ role: ROLE, changes }),
		// A keep-alive connection the console closed after 5 s of quiet: send again (ECONNRESET)
		maxRetries: 1
	});
	expect(r.status()).toBe(200);
}

async function has(page: Page): Promise<string[]> {
	const r = await page.request.get(`/api/panel/roles/${ROLE}/permissions`, {
		headers: { Accept: 'application/json' },
		maxRetries: 1
	});
	return ((await r.json()).data?.permissions ?? []) as string[];
}

const clear = [
	{ permission: 'device.connect', granted: null },
	{ permission: 'device.delete', granted: null }
];

test.beforeEach(async ({ page }) => {
	await page.goto(`${UI}/`);
	await batch(page, [
		{ permission: 'device.connect', granted: null },
		{ permission: 'device.delete', granted: true }
	]);
});

test.afterEach(async ({ page }) => {
	await batch(page, clear);
});

// The polite toasts come first; screen readers hear them through the announcer
const toast = (page: Page) => page.locator('.toast-region').first();

async function expectSavedThenUndo(page: Page, undo: () => Promise<void>) {
	await expect(toast(page)).toContainText(
		'Saved: Connect to devices allowed, Delete devices default (not allowed).'
	);
	await expect.poll(() => has(page)).toContain('device.connect');
	expect(await has(page)).not.toContain('device.delete');
	await undo();
	await expect(toast(page)).toContainText('The changes are undone.');
	await expect.poll(() => has(page)).toContain('device.delete');
	expect(await has(page)).not.toContain('device.connect');
	await expect(page.locator('#perm-device-delete-control')).toBeChecked();
	await expect(page.locator('#perm-device-connect-control')).not.toBeChecked();
}

test('let helpdesk staff connect but not delete, with the mouse', async ({ page }) => {
	await page.goto(`${UI}/permissions`);
	const picker = page.getByRole('radiogroup', { name: 'Role to change' });
	await picker.getByRole('radio', { name: 'Guest link issuer' }).check();
	await expect(page).toHaveURL(/[?&]role=guest_issuer/);
	await expect(page.locator('.perm-summary')).toContainText(
		"People with this role can make guest links and see and change devices. They can't connect to devices"
	);

	const connect = page.getByRole('checkbox', { name: 'Connect to devices' });
	const del = page.getByRole('checkbox', { name: 'Delete devices' });
	await expect(del).toBeChecked();
	await connect.check();
	await del.uncheck();

	// Nothing saved yet: the bar names both changes, the rows say so, the summary follows
	const bar = page.getByRole('region', { name: 'Unsaved changes' });
	await expect(bar).toContainText('2 unsaved changes');
	await expect(bar).toContainText('Connect to devices: default (not allowed) → allowed');
	await expect(bar).toContainText('Delete devices: allowed → default (not allowed)');
	await expect(page.locator('#perm-device-connect')).toContainText('Changed, not saved');
	await expect(page.locator('.perm-summary')).toContainText('With your unsaved changes.');
	expect(await has(page)).toContain('device.delete');
	await expectNoAxeViolations(page);

	await bar.getByRole('button', { name: 'Save changes' }).click();
	await expect(bar).toHaveCount(0);
	await expectSavedThenUndo(page, () => toast(page).getByRole('button', { name: 'Undo' }).click());
});

test('let helpdesk staff connect but not delete, with the keyboard alone', async ({ page }) => {
	await page.goto(`${UI}/permissions`);
	await expect(page.getByRole('radiogroup', { name: 'Role to change' })).toBeVisible();
	await page.locator('body').focus();

	// Into the role picker, then the arrow keys to Guest link issuer
	await tabTo(page, page.locator('[name="perm-role"]:checked'), { max: 400 });
	const issuer = page.getByRole('radio', { name: 'Guest link issuer' });
	for (let i = 0; i < 12 && !(await issuer.isChecked()); i++) await page.keyboard.press('ArrowDown');
	await expect(issuer).toBeChecked();
	await expect(page).toHaveURL(/[?&]role=guest_issuer/);
	await expect(issuer).toBeFocused();

	await tabTo(page, page.locator('#perm-device-connect-control'), { max: 400 });
	await page.keyboard.press('Space');
	await tabTo(page, page.locator('#perm-device-delete-control'), { max: 400 });
	await page.keyboard.press('Space');
	await expect(page.getByRole('region', { name: 'Unsaved changes' })).toContainText('2 unsaved changes');

	// Ctrl+S saves while the bar shows
	await page.keyboard.press('Control+s');
	// The toast is far after the rows: its Undo also runs with Ctrl+Z
	await expectSavedThenUndo(page, async () => {
		await expect(toast(page).getByRole('button', { name: 'Undo' })).toHaveAttribute(
			'aria-keyshortcuts',
			'Control+Z Meta+Z'
		);
		await page.keyboard.press('Control+z');
	});
});

test('the top bar search finds "delete devices" and opens its row', async ({ page }) => {
	await page.goto(`${UI}/devices`);
	await expect(page.locator('.search-trigger')).toBeVisible();
	await page.keyboard.press('Control+k');
	const box = page.getByRole('combobox');
	await expect(box).toBeFocused();
	await box.fill('delete devices');
	const option = page.getByRole('option', { name: /Delete devices/ }).first();
	await expect(option).toContainText('Manage › People › Roles');
	await option.click();
	await expect(page).toHaveURL(/\/permissions#perm-device-delete$/);
	await expect(page.locator('#perm-device-delete')).toBeInViewport();
});

test('which roles may manage API keys, and what Server admin can do with it', async ({ page }) => {
	await page.goto(`${UI}/permissions?role=server_admin`);
	const row = page.locator('#perm-server-keys');
	await expect(row).toContainText('This role can list and delete API keys but not create them');
	await row.getByText('Which roles have this?').click();
	await expect(row.locator('.perm-who li')).toContainText(['Super admin (always)', 'Server admin']);
});

test('a setting that cannot be changed is still a readable box in light mode', async ({ page }) => {
	await page.emulateMedia({ colorScheme: 'light' });
	await page.goto(`${UI}/permissions?role=server_admin`);
	const box = page.locator('#perm-user-create').getByRole('checkbox');
	await expect(box).toBeDisabled();
	const seen = await box.evaluate((input) => {
		let el: Element | null = input.parentElement;
		let bg = 'rgb(255, 255, 255)';
		while (el) {
			const c = getComputedStyle(el).backgroundColor;
			if (c && !c.startsWith('rgba(0, 0, 0, 0)') && c !== 'transparent') {
				bg = c;
				break;
			}
			el = el.parentElement;
		}
		const style = getComputedStyle(input);
		const label = input.closest('label')!.querySelector('.check-label')!;
		return {
			appearance: style.appearance,
			border: style.borderTopColor,
			label: getComputedStyle(label).color,
			bg
		};
	});
	// Drawn by the console, not the browser's pale disabled box: its edge stands
	// out like any control (3:1) and its name reads as text (4.5:1)
	expect(seen.appearance).toBe('none');
	const against = (colour: string) => ratio(parseColor(colour)!, parseColor(seen.bg)!);
	expect(against(seen.border)).toBeGreaterThanOrEqual(3);
	expect(against(seen.label)).toBeGreaterThanOrEqual(4.5);
});
