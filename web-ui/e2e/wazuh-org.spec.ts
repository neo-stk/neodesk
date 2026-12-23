import type { APIResponse, Browser, Page } from '@playwright/test';
import { expect, expectNoAxeViolations, test } from './fixtures.ts';
import { UI } from './roles.ts';
import { ownAddresses } from './sinks.ts';
import { wazuhFixture } from './wazuh-fixture.ts';

/**
 * An organization's admin on the Wazuh pages: an account of a custom role
 * with wazuh.manage (no server.config) and the security view, member of
 * one organization, that has a Wazuh connection on a Wazuh it may share.
 * The integrations page offers no connection of the server and none of
 * the server-wide choices, and the connection shows no control the
 * server would refuse that admin: no content pack action, no API event
 * mode, no indexer login, the agent group read-only. The device's
 * Security tab names the organization's connection.
 */

test.use({ role: 'super_admin' });

const base = '/api/integrations/wazuh/connections';

async function api(page: Page) {
	const boot = await page.request.fetch('/api/console/bootstrap', {
		headers: { Accept: 'application/json' }
	});
	const { csrf_token: csrfToken } = (await boot.json()) as { csrf_token: string };
	const headers = { Accept: 'application/json', 'X-CSRF-Token': csrfToken };
	// A keep-alive connection the console closed after 5 s of quiet: send again (ECONNRESET)
	return (method: string, url: string, data?: object) =>
		page.request.fetch(url, { method, headers, data, maxRetries: 1, timeout: 30_000 });
}

/** The answer's data; the panel's own routes answer without the envelope */
async function data<T>(response: APIResponse): Promise<T> {
	expect(response.ok(), `${response.status()} ${await response.text()}`).toBe(true);
	const body = (await response.json()) as { data?: T };
	return (body.data ?? body) as T;
}

/** Signs the account in on a page of its own */
async function signIn(browser: Browser, baseURL: string | undefined, username: string, password: string) {
	const context = await browser.newContext({ baseURL, storageState: { cookies: [], origins: [] } });
	const page = await context.newPage();
	await page.goto(`${UI}/login?autoLaunch=0`);
	await page.fill('#username', username);
	await page.fill('#password', password);
	await page.press('#password', 'Enter');
	await page.waitForURL((u) => !/(^|\/)login$/.test(u.pathname), { timeout: 20_000 });
	return { context, page };
}

test("an organization's admin sees only the Wazuh controls it may use", async ({
	page,
	browser,
	baseURL,
	browserName
}) => {
	test.skip(browserName !== 'chromium', 'one organization admin per run');
	test.setTimeout(120_000);
	const call = await api(page);
	const id = Date.now().toString(36);
	const slug = `e2e-wazuh-${id}`;
	const username = `e2e_wazuh_org_${id}`;
	const password = `E2e-Wazuh-${id}-Org!`;
	const hosts = ownAddresses();
	expect(hosts.length, 'the stack needs a callback host for the HTTPS fixture').toBeGreaterThan(0);
	const sink = await wazuhFixture(hosts);
	let orgID = '';
	let roleName = '';
	let userID = '';
	let connectionID = '';
	try {
		await data(await call('POST', '/api/panel/org', { name: `Wazuh org ${id}`, slug, logo_url: '' }));
		const orgs = await data<{ organizations: { id: string; slug: string }[] }>(
			await call('GET', '/api/panel/org')
		);
		orgID = orgs.organizations.find((o) => o.slug === slug)?.id ?? '';
		expect(orgID).not.toBe('');
		const role = await data<{ name: string }>(
			await call('POST', '/api/panel/roles', {
				label: `Wazuh org admin ${id}`,
				permissions: ['wazuh.manage', 'device.view', 'device.security_view']
			})
		);
		roleName = role.name;
		await data(await call('POST', '/api/users', { username, password, role: roleName }));
		const users = await data<{ users: { id: number | string; username: string }[] }>(
			await call('GET', '/api/users')
		);
		userID = String(users.users.find((u) => u.username === username)?.id ?? '');
		expect(userID).not.toBe('');
		const joined = await call('POST', `/api/users/${userID}/organizations`, { org_id: orgID });
		expect(joined.ok(), await joined.text()).toBe(true);

		// The organization's connection, made by the super admin on an
		// address the stack reaches, with its agent sync on: the device's
		// Security tab shows only for a device a connection with agent sync
		// covers, and this test must not lean on another spec's connection
		let made: { id: string; agent_group: string } | undefined;
		for (const host of hosts.slice(0, process.env.E2E_CALLBACK_HOST ? 1 : 6)) {
			const answer = await call('POST', base, {
				name: `Acme Wazuh ${id}`,
				scope: 'organization',
				org_id: orgID,
				api_url: `https://${host}:${sink.port}`,
				...sink.credentials,
				ca_certs: sink.cert,
				sync: { agents: true }
			});
			const connection = await data<{ id: string; agent_group: string }>(answer);
			const test = await data<{ stages: { id: string; state: string }[] }>(
				await call('POST', `${base}/${connection.id}/test`, {})
			);
			if (test.stages.some((s) => s.id === 'api.login' && s.state === 'ok')) {
				made = connection;
				break;
			}
			await call('DELETE', `${base}/${connection.id}`);
		}
		expect(made, 'the stack must reach the HTTPS Wazuh fixture').toBeDefined();
		connectionID = made!.id;
		expect(made!.agent_group).toBe(`neodesk-${orgID}`);

		const admin = await signIn(browser, baseURL, username, password);
		try {
			const own = admin.page;
			await own.goto(`${UI}/settings?tab=integrations#wazuh-section`);
			const section = own.getByRole('region', { name: 'Wazuh', exact: true });
			await expect(section.getByText(`Acme Wazuh ${id}`)).toBeVisible();

			// Making one: only an organization, none of the server-wide choices
			await section.getByRole('button', { name: 'Add Wazuh connection' }).click();
			const create = own.getByRole('dialog', { name: 'Add Wazuh connection' });
			const scope = create.getByLabel('Scope', { exact: true });
			await expect(scope.locator('option')).toHaveText(['Organization']);
			await expect(create.getByRole('radio', { name: 'The whole Wazuh' })).toHaveCount(0);
			await expect(create.getByLabel('Indexer address', { exact: true })).toHaveCount(0);
			await expect(
				create.getByText('only an administrator of the whole server gives this connection an indexer login')
			).toBeVisible();
			await expectNoAxeViolations(own, '.sheet');
			await create.getByRole('button', { name: 'Cancel' }).click();

			// The connection: no pack action, no API event mode, the group read-only
			await section.getByText(`Acme Wazuh ${id}`).click();
			const sheet = own.getByRole('dialog', { name: `Acme Wazuh ${id}` });
			await expect(
				sheet.getByText('an administrator of the whole server installs its content pack')
			).toBeVisible();
			await expect(sheet.getByRole('button', { name: 'Install pack' })).toHaveCount(0);
			await expect(sheet.getByRole('radio', { name: /^API/ })).toHaveCount(0);
			await expect(sheet.getByText('Choose the file mode')).toBeVisible();
			await expect(sheet.getByText(`neodesk-${orgID}`, { exact: true })).toBeVisible();
			await expect(sheet.getByLabel('Wazuh agent group', { exact: true })).toHaveCount(0);
			await expectNoAxeViolations(own, '.sheet');

			// The organization's device: its Security tab names the connection
			const devices = await data<{ devices: { id: string }[] }>(await call('GET', '/api/devices?limit=1'));
			const device = devices.devices[0]?.id ?? '';
			expect(device).not.toBe('');
			const placed = await call('POST', `/api/panel/org/${orgID}/devices`, {
				device_id: device,
				department: '',
				building: ''
			});
			expect(placed.ok(), await placed.text()).toBe(true);
			await own.goto(`${UI}/devices?open=${device}`);
			const panel = own.getByRole('dialog');
			const securityTab = panel.getByRole('tab', { name: 'Security', exact: true });
			await expect(securityTab).toBeVisible();
			await securityTab.click();
			await expect(panel.getByText(`Acme Wazuh ${id}`).first()).toBeVisible();
		} finally {
			await admin.context.close();
		}
	} finally {
		if (connectionID) await call('DELETE', `${base}/${connectionID}`);
		if (userID) await call('DELETE', `/api/users/${userID}`);
		if (roleName) await call('DELETE', `/api/panel/roles/${encodeURIComponent(roleName)}`);
		if (orgID) await call('DELETE', `/api/panel/org/${orgID}`);
		await sink.close();
	}
});
