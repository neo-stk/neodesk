/**
 * The incoming call notice of the NeoPBX link (docs/neopbx.md) and a
 * message at the same time: both show at the bottom end, the message above
 * the notice, so the caller's computers and Connect stay reachable (#1235).
 * The answers of the link are made up here; no NeoPBX is asked.
 */
import { test, expect, expectNoAxeViolations } from './fixtures.ts';
import { UI } from './roles.ts';

const link = '**/api/integrations/neopbx';

function call(computers: number) {
	return {
		call_id: 'c-9',
		number: '+493023125700',
		name: '',
		started_at: '2026-12-06T10:00:00.000Z',
		people: [
			{
				id: '101',
				kind: 'person',
				name: 'Nora Vogel',
				company: '',
				email: 'nora.vogel@vogel-bau.example',
				phone: '+49 30 23125700',
				open_url: '/users/101',
				devices: Array.from({ length: computers }, (_, i) => ({
					id: String(481516234 + i),
					name: `VOGEL-${i + 1}`,
					online: i === 0,
					connect_url: `/remote/${481516234 + i}`
				}))
			}
		]
	};
}

const LOGOUT = /\/logout$/;
// The refused sign-out is made up on purpose
test.use({ allowProblems: [/http 500: POST .*logout|status of 500/] });

test('a message leaves the incoming call notice free', async ({ page }) => {
	let computers = 2;
	await page.route(`${link}/me`, (r) =>
		r.fulfill({ json: { success: true, data: { enabled: true, extension: '200', error: '' } } })
	);
	await page.route(`${link}/incoming`, (r) =>
		r.fulfill({ json: { success: true, data: { items: [call(computers)], total: 1 } } })
	);
	await page.route(LOGOUT, (r) => r.fulfill({ status: 500, json: { success: false, error: 'mocked' } }));
	await page.goto(`${UI}/`);
	const notice = page.getByRole('region', { name: 'Incoming calls' });
	await expect(notice.getByRole('link', { name: 'Connect to VOGEL-2' })).toBeVisible();

	// An error stays until it is closed
	await page.locator('.account-btn, .account-icon-btn').filter({ visible: true }).first().click();
	await page.getByRole('menuitem', { name: 'Sign out' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Sign out' }).click();
	const message = page.locator('.toast.error');
	await expect(message).toBeVisible();

	const apart = async () => {
		const [m, n] = [await message.boundingBox(), await notice.boundingBox()];
		if (!m || !n) throw new Error('the message or the notice is not on the screen');
		expect(m.y + m.height, 'the message ends above the notice').toBeLessThanOrEqual(n.y);
		expect(m.y, 'the message is on the screen').toBeGreaterThanOrEqual(0);
	};
	await apart();
	await expectNoAxeViolations(page, '.incoming');

	// A phone, and a caller with more computers than fit
	computers = 20;
	await page.setViewportSize({ width: 390, height: 844 });
	await expect(notice.getByRole('link', { name: /^Connect to/ })).toHaveCount(20);
	await apart();

	// Without the notice the message is back at the bottom
	const before = (await message.boundingBox())!.y;
	await notice.getByRole('button', { name: 'Hide this call' }).click();
	await expect(notice).toHaveCount(0);
	expect((await message.boundingBox())!.y).toBeGreaterThan(before);
});
