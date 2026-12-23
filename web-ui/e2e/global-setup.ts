import { chromium, type Browser, type FullConfig } from '@playwright/test';
import fs from 'node:fs';
import { keepHeadersPrivate } from './private-requests.ts';
import { ROLES, authFile, type Role } from './roles.ts';

/**
 * Sign in each e2e account once and keep its session for the tests. A
 * server with one session per account would sign the kept session out at
 * another sign-in, so tests never sign in as these accounts themselves.
 * Accounts missing on the server are skipped; tests for that role skip too.
 */
export default async function globalSetup(config: FullConfig): Promise<void> {
	// A new install (ND_FRESH=1, the setup guide's walk) has none of the e2e accounts
	if (process.env.ND_FRESH === '1') {
		fs.mkdirSync('e2e/.auth', { recursive: true });
		fs.writeFileSync('e2e/.auth/available.json', '[]');
		return;
	}
	// A file keeps the password out of a container's settings (docker inspect shows environment variables)
	const file = process.env.E2E_PASSWORD_FILE;
	const password = process.env.E2E_PASSWORD || (file ? fs.readFileSync(file, 'utf8').trim() : '');
	if (!password) throw new Error('Set E2E_PASSWORD_FILE (a file with the password) or E2E_PASSWORD');
	const baseURL = config.projects[0]?.use.baseURL ?? 'http://host.docker.internal:5000';
	fs.mkdirSync('e2e/.auth', { recursive: true });
	const browser = await chromium.launch();
	const available: Role[] = [];
	for (const [role, username] of Object.entries(ROLES) as [Role, string][]) {
		const ctx = await browser.newContext({ baseURL });
		keepHeadersPrivate(ctx.request);
		const page = await ctx.newPage();
		// Reuse a still valid session
		if (fs.existsSync(authFile(role))) {
			const reuse = await browser.newContext({ baseURL, storageState: authFile(role) });
			const r = await reuse.request.get('/api/console/bootstrap', {
				headers: { Accept: 'application/json' }
			});
			await reuse.close();
			if (r.ok()) {
				available.push(role);
				await ctx.close();
				continue;
			}
		}
		// The console's sign-in page (under the base when there is one)
		const onSignIn = (u: URL) => /(^|\/)login$/.test(u.pathname);
		// The server allows a few sign-ins a minute per address (LOGIN_RATE_LIMIT_MAX, 5 by
		// default) and there are six accounts: after a 429, wait as long as it says, once
		for (let attempt = 0; attempt < 2; attempt++) {
			await page.goto('/login?autoLaunch=0');
			await page.fill('#username', username);
			await page.fill('#password', password);
			const [answer] = await Promise.all([
				page
					.waitForResponse((r) => r.request().method() === 'POST' && r.url().includes('/api/auth/login'), {
						timeout: 15_000
					})
					.catch(() => null),
				page.press('#password', 'Enter')
			]);
			if (answer?.status() !== 429) break;
			const wait = Number(answer.headers()['retry-after']) || 60;
			await new Promise((done) => setTimeout(done, Math.min(wait, 70) * 1000));
		}
		await page.waitForURL((u) => !onSignIn(u), { timeout: 15_000 }).catch(() => null);
		// Saved only once the server knows the session (a page that left the sign-in page early has none)
		const signedIn =
			!onSignIn(new URL(page.url())) &&
			(await ctx.request.get('/api/console/bootstrap', { headers: { Accept: 'application/json' } })).ok();
		if (signedIn) {
			await ctx.storageState({ path: authFile(role) });
			available.push(role);
		} else if (fs.existsSync(authFile(role))) {
			fs.rmSync(authFile(role));
		}
		await ctx.close();
	}
	if (available.includes('super_admin')) await customBranding(browser, baseURL);
	await browser.close();
	fs.writeFileSync('e2e/.auth/available.json', JSON.stringify(available));
}

/**
 * Switch the test server to custom branding, as a hoster's server runs:
 * Settings › Branding and Appearance show the hoster's settings only then
 * (in NeoDesk mode they are hidden, which the unit tests cover). Nothing
 * else is stored; the settings stay NeoDesk's.
 */
async function customBranding(browser: Browser, baseURL: string): Promise<void> {
	const ctx = await browser.newContext({ baseURL, storageState: authFile('super_admin') });
	const boot = await ctx.request.get('/api/console/bootstrap', { headers: { Accept: 'application/json' } });
	const { csrf_token: csrfToken, branding } = (await boot.json()) as {
		csrf_token: string;
		branding: { mode?: string };
	};
	if (branding.mode !== 'custom') {
		const r = await ctx.request.post('/api/settings/branding', {
			headers: { Accept: 'application/json', 'X-CSRF-Token': csrfToken },
			data: { branding_mode: 'custom' }
		});
		if (!r.ok()) throw new Error(`switch to custom branding: ${r.status()} ${await r.text()}`);
	}
	await ctx.close();
}
