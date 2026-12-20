/**
 * Settings: the tab host (?tab=, old #<tab> and #<id> links, the search)
 * and the tabs General, Appearance and Sign-in, once per role. Each role
 * sees exactly the parts its permissions allow (server.config,
 * branding.edit), and axe finds nothing at each step. Nothing is saved.
 */
import type { Page } from '@playwright/test';
import { test, expect, expectNoAxeViolations, expectPlace } from './fixtures.ts';
import { UI, type Role } from './roles.ts';

const ROLES: Role[] = ['admin', 'super_admin', 'server_admin', 'global_admin', 'operator', 'viewer'];

async function permissions(page: Page): Promise<string[]> {
	return page.evaluate(async () => {
		const r = await fetch('/api/console/bootstrap', {
			credentials: 'same-origin',
			headers: { Accept: 'application/json' }
		});
		const boot = (await r.json()) as { permissions: string[]; is_super_admin: boolean };
		return boot.is_super_admin ? ['server.config', 'branding.edit', ...boot.permissions] : boot.permissions;
	});
}

const h1 = (page: Page) => page.getByRole('heading', { level: 1 });

/**
 * A tab in the menu has the entry as title and the tab open in the shell's
 * row; a tab outside the account's menu keeps its own title
 */
async function title(page: Page, inMenu: boolean, entry: string, tab: string) {
	if (inMenu) await expectPlace(page, entry, tab);
	else await expect(h1(page)).toHaveText(tab);
}

/** Whether the server's menu gives the account a tab of Settings: technicians and viewers get none */
async function settingsInMenu(page: Page): Promise<boolean> {
	return page.evaluate(async () => {
		const r = await fetch('/api/console/bootstrap', {
			credentials: 'same-origin',
			headers: { Accept: 'application/json' }
		});
		const boot = (await r.json()) as { nav: { id: string; entries: { tabs: { page: string }[] }[] }[] };
		return boot.nav.some((a) => a.id === 'settings');
	});
}

/** Settings is no page of theirs: the no-access page, and no tab of it in the menu */
async function noSettings(page: Page, role: Role): Promise<boolean> {
	const shown = await settingsInMenu(page);
	expect(shown).toBe(role !== 'operator' && role !== 'viewer');
	if (shown) return false;
	await expect(page.locator('.no-access')).toBeVisible();
	await expect(page.locator('.settings-page')).toHaveCount(0);
	await expectNoAxeViolations(page);
	return true;
}

/** Whether the server shows its own branding (custom mode) or NeoDesk's */
async function customBranding(page: Page): Promise<boolean> {
	return page.evaluate(async () => {
		const r = await fetch('/api/console/bootstrap', {
			credentials: 'same-origin',
			headers: { Accept: 'application/json' }
		});
		const boot = (await r.json()) as { branding: { mode?: string } };
		return boot.branding.mode === 'custom';
	});
}

for (const role of ROLES) {
	test.describe(`settings as ${role}`, () => {
		test.use({ role });

		test('General, Appearance and Sign-in show what the role may change', async ({ page }) => {
			// Nine tabs, each with an axe run
			test.slow();
			await page.goto(`${UI}/settings`);
			await expect(h1(page)).toBeVisible();
			if (await noSettings(page, role)) return;
			const perms = await permissions(page);
			const config = perms.includes('server.config');
			const branding = perms.includes('branding.edit');
			// In NeoDesk mode the hoster's own branding is hidden on both tabs
			const custom = await customBranding(page);
			// General is for server.config and the admin roles, every role left here
			await title(page, true, 'Server', 'General');

			await expect(page.locator('#server-info')).toBeVisible();
			await expect(page.locator('#public-server-id')).toHaveCount(config ? 1 : 0);
			await expect(page.locator('#public-endpoints')).toHaveCount(config ? 1 : 0);
			// One save bar for the whole tab, shown with the first change
			await expect(page.getByRole('region', { name: 'Unsaved changes' })).toHaveCount(0);
			// MeshCentral, device visibility and availability left General for tabs of their own
			for (const id of [
				'#mesh-settings-panel',
				'#device-scope-settings-panel',
				'#availability-history-settings-panel'
			])
				await expect(page.locator(id)).toHaveCount(0);
			await expectNoAxeViolations(page);

			await page.goto(`${UI}/settings?tab=branding`);
			await title(page, config || branding, 'Appearance', 'Appearance');
			await expect(page.locator('#branding-theme')).toBeVisible();
			// The form is one disabled fieldset without branding.edit; Playwright reads
			// that on the controls inside it, not on the fieldset itself
			await expect(page.locator('#branding-theme input[type="radio"]').first()).toBeEnabled({
				enabled: branding
			});
			// Name, logo and the pages others see are on Branding
			await expect(page.locator('#brand-name')).toHaveCount(0);
			await expect(page.locator('#branding-profiles')).toHaveCount(branding ? 1 : 0);
			await expect(page.locator('#branding-import-export')).toHaveCount(branding ? 1 : 0);
			await expect(page.getByRole('button', { name: /Reset appearance/ })).toHaveCount(
				branding && custom ? 1 : 0
			);
			await expect(page.locator('#appearance-mode-kept')).toHaveCount(custom ? 0 : 1);
			await expectNoAxeViolations(page);

			await page.goto(`${UI}/settings?tab=brand`);
			await title(page, config || branding, 'Appearance', 'Branding');
			const name = page.locator('#brand-name-control');
			if (branding) await expect(name).toBeEnabled();
			else await expect(name).toBeDisabled();
			await expect(page.locator('#branding-mode')).toBeVisible();
			if (custom) await expect(page.locator('#branding-login')).toBeVisible();
			else await expect(page.locator('#branding-login')).toBeHidden();
			await expect(page.locator('#client-app')).toHaveCount(branding ? 1 : 0);
			await expect(page.locator('#branding-theme')).toHaveCount(0);
			await expectNoAxeViolations(page);

			await page.goto(`${UI}/settings?tab=auth`);
			await title(page, config, 'Sign-in', 'Sign-in');
			// Your own password and two-factor sign-in are on Your account (/account)
			await expect(page.locator('#current-password')).toHaveCount(0);
			await expect(page.locator('#auth-panel-totp')).toHaveCount(0);
			await expect(page.locator('#client-sessions-form')).toHaveCount(config ? 1 : 0);
			await expect(page.locator('#require-two-factor')).toHaveCount(config ? 1 : 0);
			// Directory, single sign-on and joining are tabs of their own now
			for (const id of ['#enrollment-settings-section', '#ldap-form', '#oidc-form'])
				await expect(page.locator(id)).toHaveCount(0);
			await expectNoAxeViolations(page);

			for (const [tab, entry, heading, id] of [
				['ldap', 'Sign-in', 'Directory', '#ldap-form'],
				['sso', 'Sign-in', 'Single sign-on', '#oidc-form'],
				['joining', 'Device defaults', 'Joining rules', '#enrollment-settings-section'],
				['meshcentral', 'Integrations & mail', 'MeshCentral', '#mesh-settings-panel']
			] as const) {
				await page.goto(`${UI}/settings?tab=${tab}`);
				await title(page, config, entry, heading);
				await expect(page.locator(id)).toHaveCount(config ? 1 : 0);
				if (!config)
					await expect(
						page.getByText('Only super admins and server admins can see and change these settings.')
					).toBeVisible();
				if (config && tab === 'joining') {
					await expect(page.locator('#device-scope-settings-panel')).toBeVisible();
					await expect(page.locator('#availability-history-settings-panel')).toBeVisible();
				}
				if (config && tab === 'meshcentral')
					await expect(page.locator('#mesh-settings-panel .state, #mesh-body').first()).toBeVisible();
				await expectNoAxeViolations(page);
			}

			// The server tabs: open with server.config, one sentence otherwise
			await page.goto(`${UI}/settings?tab=email`);
			if (config)
				await expect(
					page.getByText('Only super admins and server admins can see and change these settings.')
				).toHaveCount(0);
			else
				await expect(
					page.getByText('Only super admins and server admins can see and change these settings.')
				).toBeVisible();
		});

		test('the search finds only what the role can reach', async ({ page }) => {
			await page.goto(`${UI}/settings`);
			await expect(h1(page)).toBeVisible();
			if (await noSettings(page, role)) return;
			const config = (await permissions(page)).includes('server.config');
			const search = page.getByRole('searchbox', { name: 'Search all settings' });
			await search.fill('ldap');
			const results = page.locator('#settings-search-results .list-row');
			if (config) await expect(results.first()).toBeVisible();
			else {
				await expect(page.locator('#settings-search-results')).toContainText('ldap');
				await expect(results).toHaveCount(0);
			}
			await search.fill('password');
			await expect(results.first()).toBeVisible();
			await expectNoAxeViolations(page);
			// The password is on Your account
			await search.press('Enter');
			await expect(page).toHaveURL(/\/account#/);
		});
	});
}

test.describe('settings forms (super admin)', () => {
	test.use({ role: 'super_admin' });

	// A submit button whose form attribute names no form submits nothing
	// (BUGS L325: Save of "Require two-factor sign-in" did nothing)
	test('every Save button on every tab belongs to a form', async ({ page }) => {
		const tabs = ['general', 'auth', 'ldap', 'sso', 'joining', 'branding', 'email', 'time', 'meshcentral']
			.map((tab) => `/settings?tab=${tab}`)
			.concat(['/server/backups', '/server/updates', '/server/config-files']);
		const lost: string[] = [];
		for (const tab of tabs) {
			await page.goto(`${UI}${tab}`);
			await expect(h1(page)).toBeVisible();
			await page.waitForLoadState('networkidle');
			const here = await page.evaluate(() =>
				[...document.querySelectorAll<HTMLButtonElement | HTMLInputElement>('button, input[type="submit"]')]
					.filter((b) => {
						const named = b.getAttribute('form');
						if (named !== null) return !(document.getElementById(named) instanceof HTMLFormElement);
						return b.type === 'submit' && !b.form;
					})
					.map((b) => `"${(b.textContent || b.value || '').trim()}" form=${b.getAttribute('form')}`)
			);
			lost.push(...here.map((b) => `${tab}: ${b}`));
		}
		expect(lost, 'submit buttons that belong to no form').toEqual([]);
	});
});

test.describe('the branding mode and back (admin)', () => {
	test.use({ role: 'admin' });

	// Chromium lost the box of the mode's row when a node inside it went away
	// in the frame in which the custom groups were hidden: the row's "Changed,
	// not saved" line after NeoDesk, your own branding and NeoDesk again. The
	// row kept its place in the page and drew nothing until the next load.
	// The groups are no children of the form's fieldset for that
	// (BrandingTab.svelte). The saved mode is answered as NeoDesk for this
	// page alone, so the test saves nothing.
	test('the mode stays on the page when you pick your own branding and go back', async ({ page }) => {
		await page.route('**/api/settings/branding', async (route) => {
			if (route.request().method() !== 'GET') return route.fallback();
			const answer = await route.fetch();
			const body = (await answer.json()) as Record<string, unknown>;
			await route.fulfill({ response: answer, json: { ...body, mode: 'neodesk' } });
		});
		await page.goto(`${UI}/settings?tab=brand`);
		await expect(page.locator('.branding-form[aria-busy="false"]')).toBeVisible({ timeout: 20_000 });
		test.skip(
			await page.getByRole('radio', { name: 'NeoDesk', exact: true }).isDisabled(),
			'needs branding.edit'
		);
		const neodesk = page.getByRole('radio', { name: 'NeoDesk', exact: true });
		const own = page.getByRole('radio', { name: 'Your own branding', exact: true });
		const row = page.locator('#branding-mode-choice');
		await expect(neodesk).toBeChecked();
		await expect(page.locator('#branding-identity')).toBeHidden();

		for (let round = 0; round < 2; round++) {
			await own.check();
			await expect(page.locator('#branding-identity')).toBeVisible();
			await expect(row).toContainText('Changed, not saved');
			await neodesk.check();
			await expect(page.locator('#branding-identity')).toBeHidden();
			await expect(row).not.toContainText('Changed, not saved');
			// The row is still laid out: it has a box, and its radios can be reached
			await expect(row).toBeVisible();
			await expect(own).toBeVisible();
			const box = await row.boundingBox();
			expect(box?.height ?? 0).toBeGreaterThan(40);
		}
		// Undo takes the same way back
		await own.check();
		await row.getByRole('button', { name: /^Undo change/ }).click();
		await expect(neodesk).toBeChecked();
		await expect(row).toBeVisible();
		await expect(own).toBeVisible();
	});
});

test.describe('settings links and search (admin)', () => {
	test.use({ role: 'admin' });

	test('old #<tab> and #server links become ?tab=; an unknown tab is General', async ({ page }) => {
		await page.goto(`${UI}/settings#branding`);
		await expect(page).toHaveURL(new RegExp(`${UI}/settings\\?tab=branding$`));
		await expectPlace(page, 'Appearance', 'Appearance');
		await page.goto(`${UI}/settings?tab=auth#server`);
		await expect(page).toHaveURL(new RegExp(`${UI}/settings$`));
		await page.goto(`${UI}/settings?tab=nonsense`);
		await expect(page).toHaveURL(new RegExp(`${UI}/settings$`));
		await expectPlace(page, 'Server', 'General');
	});

	test('#<id> on another tab switches there and lands on the setting', async ({ page }) => {
		await page.goto(`${UI}/settings#ldap-host`);
		await expect(page).toHaveURL(/\?tab=ldap#ldap-host$/);
		await expect(page.locator('#ldap-host')).toBeVisible();
		await expect(page.locator('#ldap-host-control')).toBeFocused();
		await expectNoAxeViolations(page);
	});

	test('#<id> of a field that shows only after a choice shows it with a note', async ({ page }) => {
		// The mail server's user name shows only with "The mail server needs a sign-in"
		await page.goto(`${UI}/settings?tab=email`);
		const auth = page.locator('#email-smtp-auth-control');
		await expect(auth).toBeVisible();
		test.skip(await auth.isChecked(), 'the saved mail server has a sign-in');
		await page.goto(`${UI}/settings#email-smtp-user`);
		await expect(page).toHaveURL(/\?tab=email#email-smtp-user$/);
		const note = page.locator('#email-smtp-auth-fields-note');
		await expect(note).toBeVisible();
		await expect(page.locator('#email-smtp-user')).toBeVisible();
		await expect(auth).toBeFocused();
		await expect(auth).not.toBeChecked();
		await expectNoAxeViolations(page);
	});

	test('a closed disclosure opens for its field', async ({ page }) => {
		await page.goto(`${UI}/settings?tab=branding#custom-css`);
		await expect(page.locator('#custom-css')).toBeVisible();
	});

	test('leaving a tab with unsaved changes asks first', async ({ page }) => {
		// The form counts changes once its two parts have loaded; wait for them
		// (listening before the page asks, so no answer is missed)
		const parts = ['public-endpoints', 'connection-mode'].map((part) =>
			page.waitForResponse((r) => r.url().includes(`/api/settings/${part}`))
		);
		await page.goto(`${UI}/settings`);
		await Promise.all(parts);
		const field = page.locator('#public-server-id-control');
		await field.fill('changed.example.com');
		const bar = page.getByRole('region', { name: 'Unsaved changes' });
		await expect(bar).toContainText('1 unsaved change');
		await expect(bar).toContainText('changed.example.com');
		// Another tab in the app: Appearance sits under "More" in the sidebar,
		// so go there through the settings search
		const search = page.getByRole('searchbox', { name: 'Search all settings' });
		await search.fill('footer text');
		await search.press('Enter');
		const dialog = page.getByRole('dialog');
		await expect(dialog).toBeVisible();
		await expectNoAxeViolations(page);
		await dialog.getByRole('button', { name: 'Cancel' }).click();
		await expect(page).toHaveURL(new RegExp(`${UI}/settings$`));
		await expect(field).toHaveValue('changed.example.com');
	});

	test('mesh group menu and add dialog, then cancel', async ({ page }) => {
		await page.goto(`${UI}/settings#mesh-settings-panel`);
		const add = page.locator('#mesh-group-add');
		test.skip((await page.locator('#mesh-state').count()) > 0, 'MeshCentral is off on this server');
		await add.click();
		const dialog = page.getByRole('dialog');
		await expect(dialog).toBeVisible();
		await expectNoAxeViolations(page);
		await page.keyboard.press('Escape');
		await expect(dialog).toBeHidden();
		await expect(add).toBeFocused();
	});
});
