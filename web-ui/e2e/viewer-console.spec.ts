/**
 * The remote viewer inside the console, with the dev mock device, in
 * Chromium and Firefox: a deep link and the device panel's Connect open
 * the session in the console's main area, sessions stay connected while
 * the person moves to other pages (the same screen comes back, no new
 * connection), several sessions are tabs (a middle click closes one), the
 * entry list is a drawer behind the top bar's menu, the console's shortcuts leave the remote screen
 * alone and F8 gives the keyboard back, Open in new tab moves a session
 * to the standalone viewer, and ?standalone=1 keeps that layout. The
 * mock device behaves like the desktop client 1.5 for the failures and
 * waits of L550, L551 and L556: click-to-accept, a quick support session
 * whose password the server does not hold (accepted, declined, timed out),
 * a revoked ID and an offline one.
 *
 * Needs the console with ND_DEV_MOCK_REMOTE=1; skipped without it.
 */
import type { Page } from '@playwright/test';
import { test, expect, expectNoAxeViolations } from './fixtures.ts';
import { MOCK_DEVICE, mockOn } from './mock-device.ts';
import { UI } from './roles.ts';

const A = MOCK_DEVICE;
const B = '900100013';

/** A second session from New connection: the console stays loaded, the first one connected */
async function addSession(page: Page, id: string): Promise<void> {
	await page.getByRole('button', { name: 'New connection' }).click();
	const dialog = page.getByRole('dialog');
	await dialog.getByLabel('Device ID', { exact: true }).fill(id);
	await dialog.getByRole('button', { name: 'Connect', exact: true }).click();
	await expect(page).toHaveURL(new RegExp(`/remote/session/${id}`));
	await expect(page.locator(`#rd-panel-${id}.streaming`)).toBeVisible({ timeout: 60_000 });
}

/** Opens the console's sidebar: on a session's page it is a drawer behind the top bar's menu */
async function openMenu(page: Page): Promise<void> {
	await page.getByRole('button', { name: 'Open menu' }).click();
	await expect(page.locator('.nav-drawer')).toBeVisible();
}

async function openSession(page: Page, id: string): Promise<void> {
	await page.goto(`${UI}/remote/${id}?mock=1`);
	await expect(page).toHaveURL(new RegExp(`/remote/session/${id}`));
	await expect(page.locator(`#rd-panel-${id}.streaming, .session-panel.streaming`).first()).toBeVisible({
		timeout: 60_000
	});
}

const viewer = (page: Page) => page.locator('main .console-viewer');
const screen = (page: Page) => page.locator('.session-panel:not([hidden]) .session-canvas').first();

test.beforeEach(async ({ page }) => {
	test.skip(!(await mockOn(page)), 'the console runs without ND_DEV_MOCK_REMOTE=1');
	await page.goto(`${UI}/devices`);
	await page.waitForLoadState('networkidle');
});

test('a deep link opens the session inside the console, with its top bar and menu', async ({ page }) => {
	await openSession(page, A);
	await expect(page.getByRole('button', { name: 'Open menu' })).toBeVisible();
	await expect(page.locator('.topbar')).toBeVisible();
	await expect(viewer(page)).toBeVisible();
	await expect(page.getByRole('tab', { selected: true })).toHaveAccessibleName(/Connected/);
	await expectNoAxeViolations(page, '.session-bar');
});

test('sessions stay connected on other pages and come back as they were', async ({ page }) => {
	await openSession(page, A);
	// Mark the screen: the same element must come back, not a new connection
	await screen(page).evaluate((el) => el.setAttribute('data-probe', 'kept'));
	await openMenu(page);
	// The entry's name also says how many devices wait for approval
	await page
		.locator('.nav-drawer')
		.getByRole('link', { name: /^Devices/ })
		.click();
	await expect(page).toHaveURL(/\/devices/);
	await expect(viewer(page)).toBeHidden();
	const strip = page.getByRole('navigation', { name: 'Open sessions' });
	await expect(strip).toBeVisible();
	await expect(strip.getByRole('link')).toHaveCount(1);
	await expectNoAxeViolations(page, '.session-strip');
	await strip.getByRole('link').first().click();
	await expect(page).toHaveURL(new RegExp(`/remote/session/${A}`));
	await expect(viewer(page)).toBeVisible();
	await expect(page.locator('.session-panel.streaming')).toBeVisible();
	await expect(screen(page)).toHaveAttribute('data-probe', 'kept');
});

test('two sessions are tabs; a middle click closes one, the last close goes back', async ({ page }) => {
	await openSession(page, A);
	await addSession(page, B);
	const tabs = page.getByRole('tablist', { name: 'Open sessions' }).getByRole('tab');
	await expect(tabs).toHaveCount(2);
	// Picking the other tab changes the address
	await tabs.first().click();
	await expect(page).toHaveURL(new RegExp(`/remote/session/${A}`));
	await page.locator('.session-tab').nth(1).click({ button: 'middle' });
	await expect(tabs).toHaveCount(1);
	await page.locator('.session-tab .tab-close').first().click();
	await expect(page.locator('.console-viewer')).toHaveCount(0);
	await expect(page).not.toHaveURL(/\/remote\/session\//);
});

test('a new connection keeps its address while it opens, and a tab closed at once stays closed (#1490)', async ({
	page
}) => {
	await openSession(page, A);
	const addresses: string[] = [];
	page.on('framenavigated', () => addresses.push(new URL(page.url()).pathname));
	let release = () => {};
	const held = new Promise<void>((resolve) => (release = resolve));
	await page.route(new RegExp(`/api/.*${B}`), async (route) => {
		await held;
		await route.continue();
	});
	await page.getByRole('button', { name: 'New connection' }).click();
	const dialog = page.getByRole('dialog');
	await dialog.getByLabel('Device ID', { exact: true }).fill(B);
	await dialog.getByRole('button', { name: 'Connect', exact: true }).click();
	await expect(page).toHaveURL(new RegExp(`/remote/session/${B}`));
	release();
	await expect(page.locator(`#rd-panel-${B}`)).toBeVisible({ timeout: 60_000 });
	// The open tab didn't pull the address back to itself on the way
	expect(addresses.filter((path) => path.includes(A))).toEqual([]);

	// Pick the first tab and close the second in the same moment
	const tabs = page.getByRole('tablist', { name: 'Open sessions' }).getByRole('tab');
	await expect(tabs).toHaveCount(2);
	await page.evaluate(() => {
		const all = document.querySelectorAll<HTMLElement>('.session-tab');
		all[0]!.querySelector<HTMLElement>('[role=tab]')!.click();
		all[1]!.querySelector<HTMLElement>('.tab-close')!.click();
	});
	await expect(page).toHaveURL(new RegExp(`/remote/session/${A}`));
	await page.waitForTimeout(500);
	await expect(tabs).toHaveCount(1);
	await expect(page).toHaveURL(new RegExp(`/remote/session/${A}`));
});

test('a second connection the server refuses says why and leaves the open session on screen', async ({
	page,
	problems
}) => {
	problems.allow.push(/\b403\b/);
	await openSession(page, A);
	await page.route(new RegExp(`/api/remote/viewer/${B}`), (route) =>
		route.fulfill({ status: 403, json: { error: 'no' } })
	);
	await page.getByRole('button', { name: 'New connection' }).click();
	const dialog = page.getByRole('dialog');
	await dialog.getByLabel('Device ID', { exact: true }).fill(B);
	await dialog.getByRole('button', { name: 'Connect', exact: true }).click();
	await expect(page.locator('.toast-message', { hasText: `You can't connect to ${B}.` })).toBeVisible();
	await expect(page).toHaveURL(new RegExp(`/remote/session/${A}`));
	await expect(page.locator('.session-panel.streaming')).toBeVisible();
});

test('one menu opens the sidebar over the session, and the screen keeps its size', async ({ page }) => {
	await openSession(page, A);
	// The viewer's bar has no sidebar switch of its own: the top bar's menu is the only one
	await expect(page.locator('.session-bar').getByRole('button', { name: /sidebar/i })).toHaveCount(0);
	const menu = page.getByRole('button', { name: 'Open menu' });
	await expect(menu).toBeVisible();
	const before = await screen(page).boundingBox();
	await menu.click();
	const drawer = page.locator('.nav-drawer');
	await expect(drawer).toBeVisible();
	// The drawer lies over the screen: nothing is laid out again, so the picture never goes blank
	expect(await screen(page).boundingBox()).toEqual(before);
	// The drawer lies over the whole viewer: no part of the viewer covers it
	await expect
		.poll(() =>
			drawer.evaluate((el) => {
				const r = el.getBoundingClientRect();
				const covered: number[] = [];
				for (let y = r.top + 8; y < r.bottom; y += 24) {
					const hit = document.elementFromPoint(r.left + r.width / 2, y);
					if (!hit || !el.contains(hit)) covered.push(Math.round(y));
				}
				return covered;
			})
		)
		.toEqual([]);
	await page.keyboard.press('Escape');
	await expect(drawer).toHaveCount(0);
	expect(await screen(page).boundingBox()).toEqual(before);
});

test('the remote screen keeps the console shortcuts, and F8 gives the keyboard back', async ({ page }) => {
	await openSession(page, A);
	await screen(page).focus();
	await page.keyboard.press('Control+KeyK');
	await expect(page.getByRole('dialog')).toHaveCount(0);
	await page.keyboard.press('F8');
	await expect(page.getByRole('group', { name: 'Session controls' })).toBeVisible();
	await expect(screen(page)).not.toBeFocused();
	// Away from the screen the console's search opens again
	await page.locator('body').click({ position: { x: 5, y: 5 } });
	await page.keyboard.press('Control+KeyK');
	await expect(page.getByRole('dialog')).toBeVisible();
});

test('Open in new tab moves the session to the standalone viewer', async ({ page, context }) => {
	await openSession(page, A);
	await page
		.getByRole('group', { name: 'Session controls' })
		.getByRole('button', { name: 'More', exact: true })
		.click();
	const [tab] = await Promise.all([
		context.waitForEvent('page'),
		page.getByRole('menuitem', { name: 'Open in new tab' }).click()
	]);
	await expect(tab).toHaveURL(new RegExp(`/remote/${A}\\?standalone=1`));
	await expect(tab.locator('.session-panel')).toBeVisible({ timeout: 60_000 });
	await expect(tab.locator('.shell')).toHaveCount(0);
	await expect(page.locator('.console-viewer')).toHaveCount(0);
	await tab.close();
});

test('the device panel Connect opens the session in place', async ({ page }) => {
	await page.goto(`${UI}/devices?open=${A}`);
	const panel = page.getByRole('dialog');
	await expect(panel).toBeVisible();
	await panel.getByRole('button', { name: 'Connect', exact: true }).click();
	await expect(page).toHaveURL(new RegExp(`/remote/session/${A}`));
	await expect(viewer(page)).toBeVisible();
	await expect(page.locator('.session-panel')).toBeVisible();
});

test('?standalone=1 keeps the viewer of its own', async ({ page }) => {
	await page.goto(`${UI}/remote/${A}?mock=1&standalone=1`);
	await expect(page.locator('.session-panel.streaming')).toBeVisible({ timeout: 60_000 });
	await expect(page).toHaveURL(new RegExp(`/remote/${A}\\?`));
	await expect(page.locator('.shell')).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Back to devices' })).toBeVisible();
});

test('phone width: the session stays usable, the sidebar is the drawer', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await openSession(page, A);
	await expect(screen(page)).toBeVisible();
	const box = await screen(page).boundingBox();
	expect(box?.width ?? 0).toBeGreaterThan(300);
	// Nothing wider than the screen
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('Remote sessions in the sidebar opens inside the console: the open sessions, and a new one by ID', async ({
	page
}) => {
	await openSession(page, A);
	await openMenu(page);
	await page.locator('.nav-drawer a[href$="/remote/sessions"]').click();
	await expect(page).toHaveURL(/\/remote\/sessions$/);
	await expect(page.locator('.topbar')).toBeVisible();
	// The intro says where the session opens: here, not in a new browser tab (L516)
	await expect(page.locator('.page-description')).toHaveText(
		'Connect to a device by its ID, or find it in the list. The session opens on this page, next to your other open sessions.'
	);
	const list = page.locator('.session-list');
	await expect(list.getByRole('link')).toHaveCount(1);
	await expect(list).toContainText('Connected');
	// The strip of open sessions stays on top, as on every other console page
	await expect(page.getByRole('navigation', { name: 'Open sessions' }).getByRole('link')).toHaveCount(1);
	await page.getByLabel('Device ID', { exact: true }).fill(B);
	await page.locator('.quick').getByRole('button', { name: 'Connect', exact: true }).click();
	await expect(page).toHaveURL(new RegExp(`/remote/session/${B}`));
	await expect(page.getByRole('tablist', { name: 'Open sessions' }).getByRole('tab')).toHaveCount(2);
	await expect(page.locator(`#rd-panel-${A}.streaming`)).toHaveCount(1);
	await expectNoAxeViolations(page, '.session-bar');
});

test('a typed password after the login without one connects: both logins name the same caller (L530)', async ({
	page
}) => {
	// The mock device latches the first login's caller and closes on another, as the desktop client 1.5 does
	await page.goto(`${UI}/remote/${A}?mock=1&scenario=password`);
	await expect(page).toHaveURL(new RegExp(`/remote/session/${A}`));
	const password = page.getByLabel('Device password');
	await expect(password).toBeVisible({ timeout: 60_000 });
	// The login without a password goes while the form shows
	await expect
		.poll(async () =>
			page.evaluate(
				() => (Reflect.get(window, '__ndMockDevice') as { logins?: unknown[] }).logins?.length ?? 0
			)
		)
		.toBe(1);
	await password.fill('demo');
	await password.press('Enter');
	await expect(page.locator(`#rd-panel-${A}.streaming`)).toBeVisible({ timeout: 60_000 });
	const logins = await page.evaluate(
		() => (Reflect.get(window, '__ndMockDevice') as { logins: { password: boolean; latch: string }[] }).logins
	);
	expect(logins.map((l) => l.password)).toEqual([false, true]);
	expect(logins[1]!.latch).toBe(logins[0]!.latch);
});

/** What the mock device saw: how often the person was asked (the consent window opened) */
async function asked(page: Page): Promise<number> {
	return page.evaluate(() => (Reflect.get(window, '__ndMockDevice') as { asked?: number }).asked ?? 0);
}

test('quick support without the session password: no password form, the viewer waits for the person, who accepts (L551)', async ({
	page
}) => {
	await page.goto(`${UI}/remote/${A}?mock=1&scenario=quick-support`);
	await expect(page.locator('.overlay-status')).toHaveText('Waiting for Ana to accept on their screen.', {
		timeout: 60_000
	});
	await expect(page.locator('.rd-state-hint').first()).toContainText('Allow and Decline');
	await expect(page.getByLabel('Device password')).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Cancel' })).toBeVisible();
	await expect.poll(() => asked(page)).toBe(1);
	await expect(page.locator(`#rd-panel-${A}.streaming`)).toBeVisible({ timeout: 60_000 });
});

test('quick support: the person declines, and the viewer says so (L551)', async ({ page }) => {
	await page.goto(`${UI}/remote/${A}?mock=1&scenario=quick-support-decline`);
	await expect(page.locator('.overlay-status')).toHaveText('Ana declined the connection.', {
		timeout: 60_000
	});
	await expect(page.locator('.rd-state-why')).toContainText('clicked Decline');
	await expect(page.getByRole('button', { name: 'Reconnect' })).toBeVisible();
	await expectNoAxeViolations(page, '.session-panel');
});

test('quick support: nobody accepts in time (L551)', async ({ page }) => {
	await page.goto(`${UI}/remote/${A}?mock=1&scenario=quick-support-timeout`);
	await expect(page.locator('.overlay-status')).toHaveText('Waiting for Ana to accept on their screen.', {
		timeout: 60_000
	});
	await expect(page.locator('.overlay-status')).toHaveText('Ana did not answer.', { timeout: 30_000 });
	await expect(page.locator('.rd-state-why')).toContainText('within 3 minutes');
});

test('a computer that accepts by click says whom the viewer waits for, then connects (L515, L556)', async ({
	page
}) => {
	await page.goto(`${UI}/remote/${A}?mock=1&scenario=click`);
	await expect(page.locator('.overlay-status')).toHaveText(
		/Waiting for someone at .+ to accept on their screen\./,
		{
			timeout: 60_000
		}
	);
	await expect(page.locator(`#rd-panel-${A}.streaming`)).toBeVisible({ timeout: 60_000 });
});

test('a revoked computer is named, not called offline, and Unblock lets it connect again (L550)', async ({
	page
}) => {
	await page.goto(`${UI}/remote/${A}?mock=1&scenario=revoked`);
	await expect(page.locator('.overlay-status')).toHaveText(/was revoked on this server\./, {
		timeout: 60_000
	});
	await expect(page.locator('.rd-state-why')).toContainText('revoked this computer in the console');
	for (const sel of ['.overlay-status', '.rd-state-why', '.rd-state-try'])
		await expect(page.locator(sel)).not.toContainText(/offline|Connection refused/);
	await page.getByRole('button', { name: 'Unblock this computer' }).click();
	await expect(page.locator('.rd-state-try')).toContainText('is unblocked');
	await page.getByRole('button', { name: 'Reconnect' }).click();
	await expect(page.locator(`#rd-panel-${A}.streaming`)).toBeVisible({ timeout: 60_000 });
});

test('a computer that has not registered is offline, with the device panel and no Unblock (L556)', async ({
	page
}) => {
	await page.goto(`${UI}/remote/${A}?mock=1&scenario=offline`);
	await expect(page.locator('.overlay-status')).toHaveText(/is offline\./, { timeout: 60_000 });
	await expect(page.locator('.rd-state-why')).toContainText('has not checked in with the server');
	await expect(page.getByRole('button', { name: 'Unblock this computer' })).toHaveCount(0);
	await expect(page.getByRole('link', { name: 'Open device' })).toBeVisible();
});
