import { test, expect, entryTabs, expectPlace } from './fixtures.ts';
import { UI } from './roles.ts';

/**
 * Manage › Install (/devices/add and Joining rules): every way a computer
 * gets in, as tabs for the accounts that may use them; the old pages lead
 * to their tab, Enter a pairing code opens its dialog there, and the menu
 * has one entry instead of five.
 */

const tabs = entryTabs;

test.describe('as a super admin', () => {
	test.use({ role: 'super_admin' });

	test('one entry under Manage, five tabs, the Add a computer button stays on All devices', async ({
		page
	}) => {
		await page.goto(`${UI}/devices`);
		await expect(page.locator('main').getByRole('button', { name: 'Add a computer' })).toBeVisible();
		await page.locator('.rail').getByRole('link', { name: 'Manage' }).click();
		const nav = page.locator('.area-nav');
		await expect(nav.getByRole('link', { name: 'Add devices' })).toHaveAttribute(
			'href',
			/\/devices\/add\?tab=invites$/
		);
		for (const gone of ['/keys', '/tokens', '/pairing', '/agents', '/?activateAgent=1'])
			await expect(nav.locator(`a[href$="${gone}"]`), gone).toHaveCount(0);

		await nav.getByRole('link', { name: 'Add devices' }).click();
		await expectPlace(page, 'Add devices', 'Quick setup');
		await expect(tabs(page)).toHaveText([
			'Quick setup',
			'Tokens & codes',
			'Companion',
			'Servers',
			'Manual setup'
		]);
		await tabs(page).filter({ hasText: 'Tokens & codes' }).click();
		await expect(page).toHaveURL(/\/devices\/add\?tab=tokens$/);
		await expect(page.locator('.tokens-page')).toBeVisible();
	});

	test('Server: an invite link gives the join command with the shell account', async ({ page }) => {
		await page.goto(`${UI}/devices/add?tab=server`);
		await expect(page.getByRole('heading', { name: 'Install NeoDesk Headless' })).toBeVisible();
		await page.getByLabel('Account').fill('ops user');
		await expect(page.getByText('Type an account name such as ops, without spaces.')).toBeVisible();
		await page.getByLabel('Account').fill('ops');
		await page.getByRole('button', { name: 'Make an invite link' }).click();
		const join = page.locator('pre, code').filter({ hasText: 'neodesk --join' }).first();
		await expect(join).toContainText(
			/sudo neodesk --join \S+\/join\/\S+ (--key \S{44} (--api \S+ )?)?--shell-user ops/
		);
		await expect(page.locator('pre, code').filter({ hasText: 'neodesk --enroll' }).first()).toContainText(
			'--shell-user ops'
		);
	});

	test('Silent install: the command appears once a token is entered', async ({ page }) => {
		await page.route('**/api/panel/companion/setup', async (route) => {
			const response = await route.fetch();
			const body = (await response.json()) as { server: Record<string, string>; release: unknown };
			await route.fulfill({
				response,
				json: {
					...body,
					release: body.release ?? {
						tag: 'v1.0.0',
						packages: [
							{
								arch: 'x86_64',
								name: 'neodesk-companion-x86_64.msi',
								size_bytes: 1024,
								download_url: 'https://example.invalid/neodesk-companion-x86_64.msi'
							}
						]
					}
				}
			});
		});
		await page.goto(`${UI}/devices/add?tab=silent-install`);
		const silent = page.locator('#silent-install');
		await expect(silent).toBeVisible();
		await silent.locator('details summary').click();
		await expect(silent.locator('.silent-install-props')).toContainText('SERVER');
		await silent.getByLabel('Token').fill('0123456789abcdef0123456789abcdef');
		await expect(silent.locator('.silent-install-props')).toContainText('TOKEN');
	});

	test('the old addresses open their tab', async ({ page }) => {
		for (const [from, tab, body] of [
			['/keys', 'manual', '.keys-page'],
			['/tokens', 'tokens', '.tokens-page'],
			['/pairing', 'tokens', '.pairing-page'],
			['/agents', 'companion', '.companion-page'],
			['/generator', 'companion', '.companion-page'],
			['/devices/add?tab=agents', 'companion', '.companion-page'],
			['/devices/add?tab=receiver', 'invites', '#silent-install']
		] as const) {
			await page.goto(`${UI}${from}`);
			await expect(page, from).toHaveURL(new RegExp(`/devices/add\\?tab=${tab}$`));
			await expect(page.locator(body), from).toBeVisible();
		}
	});

	test('Enter a pairing code opens Pair with code on the Tokens & codes tab', async ({ page }) => {
		await page.goto(`${UI}/?activateAgent=1`);
		await expect(page).toHaveURL(/\/devices\/add\?tab=tokens/);
		await expect(page.getByRole('dialog', { name: 'Pairing code' })).toBeVisible();
		await expect(tabs(page).filter({ hasText: 'Tokens & codes' })).toHaveAttribute('aria-current', 'page');
	});
});

// Add computers is for the accounts that let computers join: a viewer and
// a technician get the no-access page and no tab, whichever tab is asked for
for (const role of ['viewer', 'operator'] as const) {
	test.describe(`as ${role === 'viewer' ? 'a viewer' : 'a technician'}`, () => {
		test.use({ role });

		test('no tab, also when one is asked for', async ({ page }) => {
			for (const tab of ['tokens', 'manual']) {
				await page.goto(`${UI}/devices/add?tab=${tab}`);
				await expect(page.locator('.no-access')).toBeVisible();
				await expect(tabs(page)).toHaveCount(0);
				await expect(page.locator('.keys-page')).toHaveCount(0);
			}
		});
	});
}
