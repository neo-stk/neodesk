/**
 * RDP and VNC targets in the viewer with a real guacd, a real xrdp and a
 * real TigerVNC (.github/test-stack/targets.sh): the picture, the mouse, the
 * keys, a password asked for, the certificate nobody knows and the end.
 *
 * Skipped without REMOTE_TARGET_PASSWORD. The remote side is read with
 * docker exec, so it runs where Docker is.
 */
import { execFileSync } from 'node:child_process';
import type { Page } from '@playwright/test';
import { test, expect } from './fixtures.ts';
import { UI } from './roles.ts';

const PASSWORD = process.env.REMOTE_TARGET_PASSWORD ?? '';
test.skip(!PASSWORD, 'needs the desktops of .github/test-stack/targets.sh');
test.use({ locale: 'de-DE' });

const typed = (user: string) =>
	execFileSync('docker', ['exec', 'ndgo-desktop', 'cat', `/tmp/typed-${user}`], { encoding: 'utf8' });

async function addTarget(page: Page, protocol: 'rdp' | 'vnc', port: number): Promise<string> {
	const boot = (await (await page.request.get('/api/console/bootstrap')).json()) as { csrf_token: string };
	const answer = await page.request.post('/api/remote-targets', {
		headers: { 'X-CSRF-Token': boot.csrf_token },
		data: {
			name: `e2e ${protocol}`,
			protocol,
			host: 'ndgo-desktop',
			port,
			username: protocol,
			credential_mode: 'prompt',
			enabled: true
		}
	});
	expect(answer.ok(), await answer.text()).toBe(true);
	return ((await answer.json()) as { data: { id: string } }).data.id;
}

/** The colour of the picture at its right, away from the window and the notices */
const corner = (page: Page) =>
	page.locator('canvas.session-canvas').evaluate((canvas: HTMLCanvasElement) => {
		const at = [Math.round(canvas.width * 0.8), Math.round(canvas.height * 0.4)] as const;
		return [
			...canvas
				.getContext('2d')!
				.getImageData(...at, 1, 1)
				.data.slice(0, 3)
		];
	});

/** Presses and lets go of the key of each character; Playwright's own keyboard has only the US ones */
const type = (page: Page, text: string) =>
	page.locator('canvas.session-canvas').evaluate((canvas, chars) => {
		for (const key of chars)
			for (const name of ['keydown', 'keyup'])
				canvas.dispatchEvent(
					new KeyboardEvent(name, { key, code: `Key${key}`, bubbles: true, cancelable: true })
				);
	}, Array.from(text));

async function signIn(page: Page): Promise<void> {
	const field = page.locator('.session-panel input[type=password]');
	await expect(field).toBeVisible({ timeout: 20_000 });
	await field.fill(PASSWORD);
	await field.press('Enter');
}

async function work(page: Page, user: string, colour: number[]): Promise<void> {
	const canvas = page.locator('canvas.session-canvas');
	// xrdp sends colours in 16 bits, so each part may be a step off
	await expect
		.poll(async () => Math.max(...(await corner(page)).map((part, i) => Math.abs(part - colour[i]!))), {
			timeout: 30_000
		})
		.toBeLessThan(8);
	await expect(async () => {
		// The window takes the keys once clicked
		await canvas.click({ position: { x: 300, y: 160 } });
		await type(page, 'Grün 42 @#/');
		await page.keyboard.press('Enter');
		await expect.poll(() => typed(user), { timeout: 3_000 }).toContain('Grün 42 @#/\n');
	}).toPass({ timeout: 30_000 });
	await page
		.getByRole('button', { name: /^(Disconnect|Trennen)$/ })
		.first()
		.click();
	await expect(page.locator('.session-panel.streaming')).toHaveCount(0);
}

test('a VNC target shows its screen and takes mouse and keys', async ({ page }) => {
	test.setTimeout(120_000);
	await page.goto(`${UI}/remote/${await addTarget(page, 'vnc', 5900)}`);
	await signIn(page);
	await work(page, 'vnc', [0x88, 0x44, 0x22]);
});

test('an RDP target with a certificate nobody knows works once it is trusted', async ({ page }) => {
	test.setTimeout(120_000);
	await page.goto(`${UI}/remote/${await addTarget(page, 'rdp', 3389)}`);
	await signIn(page);
	const dialog = page.getByRole('alertdialog').or(page.getByRole('dialog'));
	await expect(dialog).toContainText(/[0-9a-f]{64}/, { timeout: 20_000 });
	await dialog.getByRole('button').last().click();
	await work(page, 'rdp', [0x22, 0x66, 0x44]);
});
