/**
 * People and activity pages, once per role: each page offers exactly the
 * actions the role's permissions (or the server's role checks) allow, a
 * role that may not open a page gets the "no access" page and no failed
 * request, the URL keeps the page's state, and axe finds nothing in the
 * page or in the opened menus, sheets and dialogs. Every hidden write is
 * also refused by the server (403). Only the admin run changes data: it
 * saves panel access for e2e_viewer (settings that change nothing for that
 * role) and for a user group it creates, and puts both back afterwards.
 */
import type { Page } from '@playwright/test';
import {
	test,
	expect,
	entryTab,
	expectNoAxeViolations,
	expectOwnTitle,
	expectPlace,
	boot
} from './fixtures.ts';
import { UI, type Role } from './roles.ts';

const ROLES: Role[] = ['admin', 'super_admin', 'server_admin', 'global_admin', 'operator', 'viewer'];

/**
 * A write the page hides must fail on the server too. Sent through the
 * context's request client (same cookies, not the page), so the expected
 * 403 is not one of the page's failed requests; the body is empty, so the
 * request is refused before any validation and changes nothing.
 */
async function refused(
	page: Page,
	csrf: string,
	method: 'POST' | 'PUT' | 'DELETE',
	path: string
): Promise<number> {
	return (await send(page, csrf, method, path, method === 'DELETE' ? undefined : {})).status();
}

/** A request with the page's session, outside the page (see refused) */
function send(page: Page, csrf: string, method: string, path: string, body?: unknown) {
	return page.request.fetch(path, {
		method,
		headers: { Accept: 'application/json', 'Content-Type': 'application/json', 'X-CSRF-Token': csrf },
		data: body === undefined ? undefined : JSON.stringify(body)
	});
}

const noAccess = (page: Page) =>
	page.getByRole('heading', { level: 1, name: "You don't have access to this page" });

for (const role of ROLES) {
	test.describe(`people pages as ${role}`, () => {
		test.use({ role });

		test('users: actions follow user.create, user.edit, user.delete; ?search= and #user-groups', async ({
			page,
			problems
		}) => {
			await page.goto(`${UI}/users`);
			const me = await boot(page);
			const { can } = me;
			if (!can('user.view')) {
				await expect(noAccess(page)).toBeVisible();
				await expectNoAxeViolations(page);
				return;
			}
			// People has a row of tabs when the account also has Organizations or Roles in its menu
			const orgsInMenu = can('org.create') || can('org.edit') || can('org.manage_users');
			if (orgsInMenu || me.is_super_admin) await expectPlace(page, 'People', 'People');
			else await expectOwnTitle(page, 'People');
			const rows = page.locator('.users-table tbody tr[data-index]');
			await expect(rows.first()).toBeVisible();
			const assigns = me.is_super_admin || me.user.role === 'global_admin';
			await expect(page.locator('.page-actions .add-user')).toHaveCount(
				can('user.create') && assigns ? 1 : 0
			);
			await expect(page.locator('#user-groups .add-group')).toHaveCount(can('user.edit') ? 1 : 0);
			await expectNoAxeViolations(page);

			// Search narrows the list and is kept in the address
			await page.getByRole('searchbox', { name: 'Search users' }).fill('e2e_viewer');
			await expect(rows).toHaveCount(1);
			await expect(page).toHaveURL(/[?&]search=e2e_viewer/);

			// The row's actions
			const row = rows.first();
			await row.getByRole('button', { name: 'More actions for e2e_viewer' }).click();
			const menu = page.getByRole('menu');
			await expect(menu.locator('.act-edit')).toHaveCount(can('user.edit') ? 1 : 0);
			await expect(menu.locator('.act-delete')).toHaveCount(can('user.delete') ? 1 : 0);
			await expect(menu.locator('.act-orgs')).toHaveCount(1);
			await expect(menu.locator('.act-access')).toHaveCount(1);
			await expectNoAxeViolations(page);
			await page.keyboard.press('Escape');
			await expect(menu).toBeHidden();

			// A click on the row: the user's page, which a reload keeps
			await row.locator('.row-open').click();
			await expect(page).toHaveURL(/\/users\/\d+$/);
			await expect(page.getByRole('heading', { level: 1, name: 'e2e_viewer' })).toBeVisible();
			await expect(page.locator('#role li').first()).toBeVisible();
			await expect(page.locator('.edit-user')).toHaveCount(can('user.edit') ? 1 : 0);
			await expectNoAxeViolations(page);
			await page.reload();
			await expect(page.getByRole('heading', { level: 1, name: 'e2e_viewer' })).toBeVisible();
			// An account that isn't there: the page asks for it, gets 404 and
			// says so in its content (the toast region is another alert, empty)
			problems.allow.push(/http 404: GET .*\/api\/users\/999999$/, /status of 404/);
			await page.goto(`${UI}/users/999999`);
			// The error line is on the page; screen readers hear it through the announcer
			await expect(page.locator('main .state.is-error')).toContainText("doesn't exist");
			// The search in the address fills the box and narrows the list. The
			// page is up before the test leaves it: Firefox cancels the requests and
			// imports of a page left while it starts, and the page hears of them
			await page.goto(`${UI}/users?search=e2e_viewer`);
			await expect(page.getByRole('searchbox', { name: 'Search users' })).toHaveValue('e2e_viewer');
			await expect(rows).toHaveCount(1);

			if (!can('user.create')) expect(await refused(page, me.csrf_token, 'POST', '/api/users')).toBe(403);
			if (!can('user.edit'))
				expect(await refused(page, me.csrf_token, 'POST', '/api/panel/user-groups')).toBe(403);

			await page.goto(`${UI}/users#user-groups`);
			await expect(page.locator('#user-groups')).toBeInViewport();
		});

		test('users: panel access is read-only with user.view, editable with user.edit, absent without', async ({
			page
		}) => {
			await page.goto(`${UI}/users`);
			const me = await boot(page);
			const { can } = me;
			if (!can('user.view')) {
				await expect(noAccess(page)).toBeVisible();
				await expect(page.locator('.access-sheet')).toHaveCount(0);
				expect((await page.request.get('/api/panel/access/catalog')).status()).toBe(403);
				expect(await refused(page, me.csrf_token, 'PUT', '/api/panel/access/users/1')).toBe(403);
				return;
			}
			// The good practice card is gone (upstream dropped it)
			await expect(page.getByText('Good practice for accounts')).toHaveCount(0);

			const rows = page.locator('.users-table tbody tr[data-index]');
			const sheet = page.getByRole('dialog');
			const section = (key: string) => sheet.locator(`[data-access="${key}"]`);
			const feature = (key: string) => sheet.locator(`[data-feature="${key}"]`);
			const openFor = async (menuLabel: string) => {
				await page.getByRole('button', { name: menuLabel }).click();
				await page.getByRole('menu').locator('.act-access').click();
				await expect(section('devices')).toBeVisible();
			};
			const searchViewer = async () => {
				await page.getByRole('searchbox', { name: 'Search users' }).fill('e2e_viewer');
				await expect(rows).toHaveCount(1);
			};
			await searchViewer();

			if (!can('user.edit')) {
				await openFor('More actions for e2e_viewer');
				await expect(sheet).toContainText('Console access for e2e_viewer');
				await expect(section('devices')).toContainText('Now:');
				await expect(sheet.getByRole('combobox')).toHaveCount(0);
				await expect(sheet.locator('[data-access^="group:"]')).toHaveCount(0);
				await expect(sheet.locator('.sheet-footer button')).toHaveText(['Close']);
				// A162: no Client actions row (nothing was behind it); Tunnel stands for port forwarding too
				await expect(feature('tunnel')).toContainText('Now:');
				await expect(feature('client_actions')).toHaveCount(0);
				await expect(feature('port_forwarding')).toHaveCount(0);
				await expectNoAxeViolations(page);
				await page.keyboard.press('Escape');
				await expect(sheet).toBeHidden();
				expect(await refused(page, me.csrf_token, 'PUT', '/api/panel/access/users/1')).toBe(403);
				return;
			}

			test.slow(me.user.role === 'admin', 'two save and reload round trips');
			if (me.user.role !== 'admin') {
				// Editable, but only the admin run saves, so parallel runs never write the same policy
				await openFor('More actions for e2e_viewer');
				await expect(section('group:core').getByRole('combobox')).toBeVisible();
				await expect(section('devices').getByRole('combobox')).toBeVisible();
				await expect(feature('tunnel').getByRole('combobox')).toBeVisible();
				await expect(feature('client_actions')).toHaveCount(0);
				await expect(feature('port_forwarding')).toHaveCount(0);
				await expectNoAxeViolations(page);
				await page.keyboard.press('Escape');
				await expect(sheet).toBeHidden();
				return;
			}

			// A user: settings that change nothing for e2e_viewer, whose role already gives none there
			const [loaded] = await Promise.all([
				page.waitForResponse(
					(r) => /\/api\/panel\/access\/users\/\d+$/.test(r.url()) && r.request().method() === 'GET'
				),
				openFor('More actions for e2e_viewer')
			]);
			const userPath = new URL(loaded.url()).pathname;
			const before = (await loaded.json()).data as { sections: unknown[]; features: unknown[] };
			try {
				await section('users').getByRole('combobox').selectOption('none');
				await section('group:system').getByRole('combobox').selectOption('none');
				await feature('privacy_mode').getByRole('combobox').selectOption('off');
				await expectNoAxeViolations(page);
				await sheet.getByRole('button', { name: 'Save' }).click();
				await expect(sheet).toContainText('Console access saved.');
				await expect(section('users')).toContainText('Set for this person');
				await page.keyboard.press('Escape');
				await expect(sheet).toBeHidden();

				await page.reload();
				await searchViewer();
				await openFor('More actions for e2e_viewer');
				await expect(section('users').getByRole('combobox')).toHaveValue('none');
				await expect(section('group:system').getByRole('combobox')).toHaveValue('none');
				await expect(feature('privacy_mode').getByRole('combobox')).toHaveValue('off');
				await expect(section('devices').getByRole('combobox')).toHaveValue('inherit');
				await page.keyboard.press('Escape');
				await expect(sheet).toBeHidden();
			} finally {
				const r = await send(page, me.csrf_token, 'PUT', userPath, {
					sections: before.sections,
					features: before.features
				});
				expect(r.status()).toBe(200);
			}

			// A user group: a new one without members, removed afterwards
			const name = `e2e access ${Date.now()}`;
			const created = await send(page, me.csrf_token, 'POST', '/api/panel/user-groups', { name });
			expect(created.status()).toBe(200);
			const guid = ((await created.json()).data.group as { guid: string }).guid;
			try {
				await page.goto(`${UI}/users#user-groups`);
				await openFor(`More actions for ${name}`);
				await expect(sheet).toContainText(`Console access for ${name}`);
				await section('reports').getByRole('combobox').selectOption('read');
				await section('group:security').getByRole('combobox').selectOption('none');
				await feature('tunnel').getByRole('combobox').selectOption('off');
				await sheet.getByRole('button', { name: 'Save' }).click();
				await expect(sheet).toContainText('Console access saved.');
				await expect(section('reports')).toContainText('Set for this group');
				await page.keyboard.press('Escape');
				await expect(sheet).toBeHidden();

				await page.reload();
				await openFor(`More actions for ${name}`);
				await expect(section('reports').getByRole('combobox')).toHaveValue('read');
				await expect(section('group:security').getByRole('combobox')).toHaveValue('none');
				await expect(feature('tunnel').getByRole('combobox')).toHaveValue('off');
				await expect(section('devices').getByRole('combobox')).toHaveValue('inherit');
				await page.keyboard.press('Escape');
				await expect(sheet).toBeHidden();
			} finally {
				// Deleting the group removes its policy too
				expect((await send(page, me.csrf_token, 'DELETE', `/api/panel/user-groups/${guid}`)).status()).toBe(
					200
				);
			}
		});

		test('organizations: create, edit and delete by org.*; the detail tabs follow the hash', async ({
			page
		}) => {
			await page.goto(`${UI}/organizations`);
			const me = await boot(page);
			const { can } = me;
			if (!can('user.view')) {
				// A39: reading organizations needs user.view
				await expect(noAccess(page)).toBeVisible();
				await expectNoAxeViolations(page);
				expect((await page.request.get('/api/panel/org')).status()).toBe(403);
				return;
			}
			// Readable with user.view, in the menu only with an org.* permission, as before
			if (can('org.create') || can('org.edit') || can('org.manage_users'))
				await expectPlace(page, 'People', 'Organizations');
			else await expectOwnTitle(page, 'Organizations');
			await expect(page.getByRole('button', { name: 'Create organization' })).toHaveCount(
				can('org.create') ? 1 : 0
			);
			const rows = page.locator('.org-table tbody tr[data-index]');
			// The list holds the organizations the account may reach (#523): every
			// one for the server-level roles, the memberships of anyone else
			const listed = (await (await page.request.get('/api/panel/org')).json()) as {
				organizations: unknown[];
			};
			if (!listed.organizations.length) {
				await expect(
					page.locator('#main-content').getByText('Not a member of any organization.')
				).toBeVisible();
				await expectNoAxeViolations(page);
				return;
			}
			await expect(rows.first()).toBeVisible();
			await expect(rows.first().getByRole('button', { name: /Actions for/ })).toHaveCount(
				can('org.edit') || can('org.delete') ? 1 : 0
			);
			await expectNoAxeViolations(page);
			if (!can('org.create')) expect(await refused(page, me.csrf_token, 'POST', '/api/panel/org')).toBe(403);

			// One click on the row opens the organization
			await rows.first().locator('td').nth(1).click();
			await expect(page).toHaveURL(/\/organizations\/[^/]+$/);
			await expect(page.getByRole('tab', { name: 'Users' })).toHaveAttribute('aria-selected', 'true');
			await expect(page.getByRole('button', { name: 'Add user' })).toHaveCount(
				can('org.manage_users') ? 1 : 0
			);
			await expect(page.getByRole('button', { name: 'Edit', exact: true })).toHaveCount(
				can('org.edit') ? 1 : 0
			);
			if (!(can('org.manage_users') && can('user.view')))
				await expect(page.getByText('Your role cannot see this.').first()).toBeVisible();
			await expectNoAxeViolations(page);

			await page.getByRole('tab', { name: 'Devices' }).click();
			await expect(page).toHaveURL(/#devices$/);
			await expect(page.getByRole('button', { name: 'Assign device' })).toHaveCount(
				can('org.manage_devices') ? 1 : 0
			);
			await expect(page.getByRole('button', { name: 'Create device group' })).toHaveCount(
				can('device.edit') ? 1 : 0
			);
			// R11: a device opens in the device list's panel
			const device = page.locator('a[href*="/devices?open="]').first();
			if (await device.count()) await expect(device).toHaveAttribute('href', /\/devices\?open=/);
			await expectNoAxeViolations(page);

			await page.getByRole('tab', { name: 'Address book' }).click();
			await expect(page.getByRole('button', { name: 'Save address book' })).toHaveCount(
				can('org.edit') ? 1 : 0
			);
			await page.getByRole('tab', { name: 'Settings' }).click();
			// A154: the stored settings are read-only; connection rules are on this organization's
			// Policies page, linked for the roles that may open it
			await expect(page.locator('[data-setting="policy_connection"] .state')).toBeVisible();
			await expect(page.getByRole('link', { name: 'Open this organization’s policies' })).toHaveCount(
				['super_admin', 'admin', 'global_admin', 'server_admin'].includes(me.user.role) ? 1 : 0
			);
			await expect(page.getByRole('button', { name: 'Save settings' })).toHaveCount(0);
			await expect(page.getByRole('button', { name: 'Delete organization…' })).toHaveCount(
				can('org.delete') ? 1 : 0
			);
			await expectNoAxeViolations(page);

			// The old #invitations opens the tab it is on
			await page.goto(page.url().replace(/#.*$/, '') + '#invitations');
			await expect(page.getByRole('tab', { name: 'Users' })).toHaveAttribute('aria-selected', 'true');
		});

		test('permissions: super admins only, ?role= follows the picker', async ({ page }) => {
			await page.goto(`${UI}/permissions?role=viewer`);
			const me = await boot(page);
			if (!me.is_super_admin) {
				await expect(noAccess(page)).toBeVisible();
				expect(await refused(page, me.csrf_token, 'POST', '/api/panel/role-permissions')).toBe(403);
				return;
			}
			const picker = page.getByRole('radiogroup', { name: 'Role to change' });
			await expect(picker.getByRole('radio', { name: 'Viewer' })).toBeChecked();
			await expect(page.getByRole('checkbox', { name: 'View devices' })).toBeVisible();
			await expectNoAxeViolations(page);
			await picker.getByRole('radio', { name: 'Remote operator' }).check();
			await expect(page).toHaveURL(/[?&]role=operator/);
		});

		// Three tests: with axe at every step one would run past the 30 s test timeout
		test('audit log and security checks: audit.view; ?tab=, ?q=, ?type=, ?from= and ?to= in the URL', async ({
			page
		}) => {
			await page.goto(`${UI}/security-audit?tab=audit&q=login&type=signins&from=2026-11-01&to=2026-11-30`);
			const me = await boot(page);
			const { can } = me;
			if (!can('audit.view')) {
				await expect(noAccess(page)).toBeVisible();
				return;
			}
			await expectPlace(page, 'Reports and log', 'Audit log');
			await expect(page.getByRole('searchbox')).toHaveValue('login');
			await expect(page.getByLabel('From', { exact: true })).toHaveValue('2026-11-01');
			await expect(page.getByLabel('To', { exact: true })).toHaveValue('2026-11-30');
			await expectNoAxeViolations(page);
			// Your own sessions are on Your account (account.spec.ts)
			for (const [tab, name] of [['events', 'Server events']] as const) {
				await entryTab(page, name).click();
				await expect(page).toHaveURL(new RegExp(`[?&]tab=${tab}`));
				await expect(page).not.toHaveURL(/[?&](q|from|to)=/);
				await expectNoAxeViolations(page);
			}
			await expect(page.getByRole('tab', { name: 'Hardening' })).toHaveCount(0);
			// The checks are a page of their own; the old addresses lead there
			await page.goto(`${UI}/security-audit?tab=vulnerabilities`);
			await expect(page).toHaveURL(/\/security-checks\?tab=hardening$/);
			await expectPlace(page, 'Monitoring', 'Security checks');
			await expect(page.getByRole('tab', { name: 'Hardening' })).toHaveAttribute('aria-selected', 'true');
			await expectNoAxeViolations(page);
			await page.getByRole('tab', { name: 'Security checks' }).click();
			await expect(page).toHaveURL(/[?&]tab=checks/);
			await page.goto(`${UI}/security-audit?tab=overview`);
			await expect(page).toHaveURL(/\/security-checks\?tab=checks$/);
		});

		test('app usage: audit.view', async ({ page }) => {
			await page.goto(`${UI}/activity`);
			const me = await boot(page);
			const { can } = me;
			if (!can('audit.view')) {
				await expect(noAccess(page)).toBeVisible();
				return;
			}
			await expectPlace(page, 'Monitoring', 'App usage');
			await expectNoAxeViolations(page);
		});

		test('audit log check: audit.verify, the admin roles only', async ({ page }) => {
			await page.goto(`${UI}/security-audit?tab=forwarding`);
			const me = await boot(page);
			const { can } = me;
			if (!can('audit.view')) {
				await expect(noAccess(page)).toBeVisible();
				return;
			}
			await expect(page.getByRole('heading', { level: 2, name: 'Retention' })).toBeVisible();
			await expect(page.getByRole('button', { name: 'Check the audit log' })).toHaveCount(
				can('audit.verify') ? 1 : 0
			);
			expect(await refused(page, me.csrf_token, 'POST', '/api/settings/audit/verify')).toBe(
				can('audit.verify') ? 200 : 403
			);
		});

		test('reports: audit.view; save only for super_admin, admin and global_admin', async ({ page }) => {
			await page.goto(`${UI}/reports`);
			const me = await boot(page);
			const { can } = me;
			if (!can('audit.view')) {
				await expect(noAccess(page)).toBeVisible();
				return;
			}
			await expectPlace(page, 'Reports and log', 'Reports');
			// Generating changes nothing: no "you can only view this page" over the Generate buttons
			await expect(page.getByText('You can view this page but not change it.')).toHaveCount(0);
			// The report is built on the server: under CI load its answer took more
			// than the 5 s an expect waits (run 46919179558), so wait for it
			const [generated] = await Promise.all([
				page.waitForResponse(
					(r) => new URL(r.url()).pathname === '/api/reports/generate' && r.request().method() === 'POST',
					{ timeout: 30_000 }
				),
				page.getByRole('button', { name: 'Generate' }).first().click()
			]);
			expect(generated.ok()).toBe(true);
			const preview = page.locator('.preview');
			await expect(preview).toBeVisible();
			const manages = ['admin', 'super_admin', 'global_admin'].includes(me.user.role);
			await expect(preview.getByRole('button', { name: 'Save report' })).toHaveCount(manages ? 1 : 0);
			await expectNoAxeViolations(page);
			if (!manages) expect(await refused(page, me.csrf_token, 'POST', '/api/reports/save')).toBe(403);
		});
	});
}
