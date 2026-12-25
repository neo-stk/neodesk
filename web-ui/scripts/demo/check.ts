/* eslint-disable no-console -- a command-line tool that reports what it found */
/**
 * Walks a running demo (the demo build with its data, served by
 * nginx.conf): signs in with the button, opens every page, its tabs and
 * rows, and lists what went wrong: answers the recording lacks ("[demo] no
 * recorded answer"), answers the console didn't expect, errors on the page
 * and requests that left the page. Before that it reads the build's
 * recorded answers for the test instance's name, a Docker address or a
 * server of the sample company (hosts.ts), which build.ts replaces, and for
 * the demo's own server in the client settings. Exits 1 when it found any.
 *
 *   ND_URL=http://nd-demo-web node scripts/demo/check.ts
 */
import { chromium, type BrowserContext, type Page } from '@playwright/test';
import fs from 'node:fs';
import { DEMO_HOST, testTraces } from './hosts.ts';

const BASE = process.env.ND_URL ?? 'http://127.0.0.1:25190';
const ROUTES = JSON.parse(fs.readFileSync('build/routes.json', 'utf8')) as { id: string }[];
const SHOTS = process.env.ND_SHOTS;
/** The organisations in the demo's data, for their detail pages */
const DATA = JSON.parse(fs.readFileSync('build/demo/data.json', 'utf8')) as {
	answers: Record<string, { body: unknown }>;
};
const ORG_KEY = new RegExp('^/api/panel/org/([0-9a-f-]{36})$');
const orgIds = Object.keys(DATA.answers)
	.map((k) => ORG_KEY.exec(k)?.[1])
	.filter((id): id is string => !!id);

const problems = new Map<string, string>();
let where = '';
const note = (text: string, at = where) => {
	const key = text.slice(0, 300);
	if (!problems.has(key)) problems.set(key, at);
};

// The demo shows its own server, never the test instance it was recorded from
for (const [key, a] of Object.entries(DATA.answers)) {
	const b = a.body as { base64?: unknown } | null;
	const text =
		b && typeof b.base64 === 'string'
			? Buffer.from(b.base64, 'base64').toString('latin1')
			: JSON.stringify(a.body);
	where = key;
	for (const t of new Set(testTraces(text))) note(`real server in the recording: ${t}`);
}
where = '/api/dashboard/client-config';
const clientConfig = DATA.answers['/api/dashboard/client-config']?.body as
	{ data?: { server_id?: string } } | undefined;
if (clientConfig?.data?.server_id !== DEMO_HOST)
	note(`the demo's server is ${clientConfig?.data?.server_id ?? 'missing'}, not ${DEMO_HOST}`);
where = '/console-boot.js';
for (const t of new Set(testTraces(fs.readFileSync('build/console-boot.js', 'utf8'))))
	note(`real server in the recording: ${t}`);

const browser = await chromium.launch();
const settle = async (page: Page) => {
	await page.waitForLoadState('networkidle', { timeout: 6000 }).catch(() => null);
	await page.waitForTimeout(400);
};

/**
 * A browser page that notes what goes wrong on it, and where it is. Each has
 * a context of its own: pages that share one fail to cache the demo's data
 * when they load it at the same moment.
 */
async function newPage(signedIn?: Awaited<ReturnType<BrowserContext['storageState']>>) {
	const ctx = await browser.newContext({
		baseURL: BASE,
		viewport: { width: 1440, height: 900 },
		storageState: signedIn
	});
	const page = await ctx.newPage();
	const on = { page, where: '/login' };
	const add = (text: string) => note(text, on.where);
	page.on('console', (m) => {
		if (m.type() === 'error' || m.type() === 'warning') add(`${m.type()}: ${m.text()}`);
	});
	page.on('pageerror', (e) => add(`pageerror: ${e.message}`));
	page.on('request', (r) => {
		const u = new URL(r.url());
		if (u.origin !== new URL(BASE).origin) add(`left the page: ${r.method()} ${r.url()}`);
		else if (r.method() !== 'GET') add(`sent: ${r.method()} ${u.pathname}`);
		else if (u.pathname.startsWith('/api/') && r.resourceType() !== 'image')
			add(`reached the host: GET ${u.pathname}`);
	});
	page.on('response', (r) => {
		if (r.status() >= 400) add(`http ${r.status()}: ${new URL(r.url()).pathname}`);
	});
	page.on('dialog', (d) => void d.accept());
	return on;
}

const first = await newPage();
await first.page.goto('/login');
await settle(first.page);
if (SHOTS) await first.page.screenshot({ path: `${SHOTS}/login.png` });
await first.page
	.getByRole('button', { name: /sign in/i })
	.first()
	.click();
await first.page.waitForURL((u) => !/\/login$/.test(u.pathname), { timeout: 15_000 });
await settle(first.page);

const paths = ROUTES.filter((r) => !/\[|\(public\)|\(remote\)/.test(r.id)).map(
	(r) => r.id.replace(/\/\([^)]+\)/g, '') || '/'
);
paths.push('/remote/900100001', '/remote/session/900100002', '/users/2');

for (const id of orgIds) paths.push(`/organizations/${id}`);

async function checkPath(on: { page: Page; where: string }, path: string): Promise<void> {
	const { page } = on;
	on.where = path;
	await page.goto(path).catch((e) => note(`goto failed: ${e.message}`, path));
	await settle(page);
	if (/\/login$/.test(new URL(page.url()).pathname)) note('signed out', path);
	if (SHOTS) await page.screenshot({ path: `${SHOTS}/${path.replace(/\W+/g, '_') || 'home'}.png` });
	const tabs = Math.min(await page.locator('main [role="tab"]').count(), 25);
	for (let i = 0; i < tabs; i++) {
		const tab = page.locator('main [role="tab"]').nth(i);
		if (!(await tab.isVisible().catch(() => false))) continue;
		on.where = `${path} tab ${(await tab.textContent())?.trim()}`;
		await tab.click({ timeout: 2000 }).catch(() => null);
		await settle(page);
	}
	on.where = `${path} first row`;
	const row = page.locator('main table tbody tr').first();
	if (await row.isVisible().catch(() => false)) {
		await row.click({ timeout: 2000 }).catch(() => null);
		await settle(page);
		await page.keyboard.press('Escape');
	}
}

// ND_PAGES browser pages share the paths
const open = [first];
const signedIn = await first.page.context().storageState();
while (open.length < Number(process.env.ND_PAGES ?? 6)) open.push(await newPage(signedIn));
console.log(`checking ${paths.length} pages`);
await Promise.all(
	open.map(async (on) => {
		for (let path = paths.shift(); path !== undefined; path = paths.shift()) await checkPath(on, path);
	})
);

await browser.close();
for (const [p, at] of problems) console.log(`${at}\n    ${p}`);
console.log(`${problems.size} problems`);
process.exit(problems.size ? 1 : 0);
