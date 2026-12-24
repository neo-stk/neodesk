/* eslint-disable no-console -- a command-line tool that reports its progress */
/**
 * Records the demo's data: signs in to a seeded test instance as the
 * admin, opens every page of the console, its tabs, rows and links, and
 * keeps every GET answer of the server (API, strings, branding, the boot
 * script) in one snapshot file. The demo build answers from that file in
 * the browser (src/lib/demo), so demo.neode.sk needs no server.
 *
 * Writes are blocked while it crawls, so the instance keeps its data.
 *
 *   ND_URL=http://bdgo-demo:5000 ND_PASSWORD_FILE=/stack/secrets/admin_password \
 *     node scripts/demo/crawl.ts demo/snapshot.json.gz
 *
 * Runs in the Playwright image (mcr.microsoft.com/playwright) with the
 * web-ui's node_modules; see scripts/demo/README.md.
 */
import { chromium, type Response } from '@playwright/test';
import fs from 'node:fs';
import zlib from 'node:zlib';

const BASE = process.env.ND_URL ?? 'http://127.0.0.1:3375';
const USER = process.env.ND_USER ?? 'admin';
const PASSWORD = fs
	.readFileSync(process.env.ND_PASSWORD_FILE ?? '/stack/secrets/admin_password', 'utf8')
	.trim();
const OUT = process.argv[2] ?? 'demo/snapshot.json.gz';
/** ND_PROBE_ONLY=1: keep the recording in OUT and only ask the source's paths again */
const PROBE_ONLY = process.env.ND_PROBE_ONLY === '1';
const earlier = PROBE_ONLY
	? (JSON.parse(zlib.gunzipSync(fs.readFileSync(OUT)).toString('utf8')) as {
			capturedAt: number;
			answers: Record<string, Answer>;
		})
	: null;
const capturedAt = earlier?.capturedAt ?? Date.now();
const ROUTES = JSON.parse(fs.readFileSync('build/routes.json', 'utf8')) as { id: string; pattern: string }[];

interface Answer {
	status: number;
	type: string;
	body: unknown;
}

/** Server answers the demo replays, by method-less "path?query" */
const answers: Record<string, Answer> = earlier?.answers ?? {};
/** Asset paths of the build itself, served by the static host */
const isAsset = (p: string) => /^\/(_app|_ui|fonts|favicon|robots\.txt|routes\.json|redirects\.json)/.test(p);

function keep(url: string, status: number, type: string, body: unknown): void {
	const u = new URL(url);
	if (u.origin !== new URL(BASE).origin || isAsset(u.pathname)) return;
	const key = u.pathname + u.search;
	// The first good answer wins; a later error doesn't replace it
	const had = answers[key];
	if (had && had.status < 400) return;
	answers[key] = { status, type, body };
}

async function record(res: Response): Promise<void> {
	const req = res.request();
	if (req.method() !== 'GET' || req.resourceType() === 'document') return;
	const type = (res.headers()['content-type'] ?? '').split(';')[0] ?? '';
	try {
		const buf = await res.body();
		if (/json/.test(type)) keep(res.url(), res.status(), type, JSON.parse(buf.toString('utf8') || 'null'));
		else if (/^text\/|javascript|svg/.test(type)) keep(res.url(), res.status(), type, buf.toString('utf8'));
		else keep(res.url(), res.status(), type, { base64: buf.toString('base64') });
	} catch {
		/* a redirect or an aborted body */
	}
}

const browser = await chromium.launch();
const ctx = await browser.newContext({ baseURL: BASE, viewport: { width: 1440, height: 900 } });
// Nothing the crawl clicks may change the instance
await ctx.route('**/*', (route) => {
	const r = route.request();
	if (r.method() === 'GET' || r.method() === 'HEAD' || /\/api\/auth\/login$/.test(r.url()))
		return route.continue();
	return route.fulfill({ status: 409, contentType: 'application/json', body: '{"error":"crawl"}' });
});
const page = await ctx.newPage();
page.on('response', (r) => void record(r));
page.on('dialog', (d) => void d.dismiss());

async function signIn() {
	await page.goto('/login?autoLaunch=0');
	await page.fill('#username', USER);
	await page.fill('#password', PASSWORD);
	await page.press('#password', 'Enter');
	await page.waitForURL((u) => !/\/login$/.test(u.pathname), { timeout: 20_000 });
}
await signIn();

const settle = async () => {
	await page.waitForLoadState('networkidle', { timeout: 8000 }).catch(() => null);
	await page.waitForTimeout(300);
};

const visited = new Set<string>();
const queue: string[] = [];
const add = (href: string) => {
	const u = new URL(href, BASE);
	if (u.origin !== new URL(BASE).origin) return;
	if (/^\/(login|logout|api|remote\/login)/.test(u.pathname) || isAsset(u.pathname)) return;
	const key = u.pathname + u.search;
	if (visited.has(key) || queue.includes(key)) return;
	if (!ROUTES.some((r) => new RegExp(r.pattern).test(u.pathname))) return;
	queue.push(key);
};

for (const r of ROUTES) {
	if (!/\[/.test(r.id) && !/\(public\)|\(remote\)/.test(r.id)) {
		add(r.id.replace(/\/\([^)]+\)/g, '') || '/');
	}
}
// Seeded devices: the viewer and the connection pages
for (const id of ['900100001', '900100002', '900100003', '900100004', '900100005']) {
	add(`/remote/${id}`);
	add(`/remote/session/${id}`);
}

async function clickAll(selector: string, limit: number, after?: () => Promise<void>): Promise<void> {
	const n = Math.min(await page.locator(selector).count(), limit);
	for (let i = 0; i < n; i++) {
		const el = page.locator(selector).nth(i);
		if (!(await el.isVisible().catch(() => false))) continue;
		await el.click({ timeout: 2000 }).catch(() => null);
		await settle();
		if (after) await after();
	}
}

let pages = 0;
async function crawlQueue(): Promise<void> {
	while (queue.length && pages < 400) {
		const path = queue.shift() ?? '/';
		visited.add(path);
		pages++;
		console.log(`[${pages}] ${path} (${queue.length} queued, ${Object.keys(answers).length} answers)`);
		await page.goto(path).catch(() => null);
		await settle();
		if (/\/login$/.test(new URL(page.url()).pathname)) {
			console.log('  signed out, signing in again');
			await signIn();
			await page.goto(path).catch(() => null);
			await settle();
		}
		for (const a of await page
			.locator('a[href]')
			.evaluateAll((els) => els.map((e) => e.getAttribute('href')))) {
			if (a) add(a);
		}
		if (/^\/remote\//.test(path)) {
			await page.waitForTimeout(3000);
			continue;
		}
		// Tabs (settings sections, device tabs) and the rows that open a panel
		await clickAll('main [role="tab"]', 30, async () => {
			for (const a of await page
				.locator('a[href]')
				.evaluateAll((els) => els.map((e) => e.getAttribute('href')))) {
				if (a) add(a);
			}
		});
		await clickAll('main table tbody tr', 6, async () => {
			await clickAll('[role="dialog"] [role="tab"], aside [role="tab"]', 15);
			await page.keyboard.press('Escape').catch(() => null);
		});
	}
}
if (!PROBE_ONLY) await crawlQueue();

// Detail pages the lists lead to by a click, not a link: one of each record
for (const id of idsOf('/api/panel/org')) add(`/organizations/${id}`);
for (const id of idsOf('/api/users').slice(0, 6)) add(`/users/${id}`);
for (const id of idsOf('/api/cdap/devices').slice(0, 4)) add(`/cdap/devices/${id}`);
for (const id of idsOf('/api/panel/org')) add(`/policies/${id}`);
if (!PROBE_ONLY) await crawlQueue();

/* ── Probe: every GET path in the source, with the IDs the lists hold ── */
const srcPaths = new Set<string>();
const walk = (dir: string): void => {
	for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
		const f = `${dir}/${e.name}`;
		if (e.isDirectory()) walk(f);
		else if (/\.(ts|svelte)$/.test(e.name) && !/\.test\./.test(e.name)) {
			let text = fs.readFileSync(f, 'utf8');
			// Paths built by a helper: const base = (id: string) => `/api/panel/org/${enc(id)}`;
			for (const h of text.matchAll(/const (\w+) = \([^)]*\) => `(\/api\/[^`]+)`/g)) {
				text = text.replaceAll(new RegExp(String.raw`\$\{${h[1]}\([^)]*\)\}`, 'g'), h[2] ?? '');
			}
			for (const m of text.matchAll(/['`](\/api\/[^'`?\s]+)/g)) {
				srcPaths.add((m[1] ?? '').replace(/\$\{[^}]*\}/g, '{}'));
			}
		}
	}
};
walk('src');

/** IDs found in the list answer of `listPath` (objects with an id, a device id, a code or a name) */
function idsOf(listPath: string): string[] {
	const out = new Set<string>();
	const visit = (v: unknown, depth: number): void => {
		if (depth > 4 || out.size >= 30 || v == null) return;
		if (Array.isArray(v)) return v.forEach((x) => visit(x, depth + 1));
		if (typeof v !== 'object') return;
		const o = v as Record<string, unknown>;
		for (const k of ['id', 'guid', 'device_id', 'deviceId', 'peer_id', 'code', 'key', 'name', 'role']) {
			const x = o[k];
			if ((typeof x === 'string' && /^[\w.-]{1,64}$/.test(x)) || typeof x === 'number') {
				out.add(String(x));
				break;
			}
		}
		for (const x of Object.values(o)) if (x && typeof x === 'object') visit(x, depth + 1);
	};
	for (const [key, a] of Object.entries(answers)) {
		if (key.split('?')[0] === listPath && a.status < 400) visit(a.body, 0);
	}
	return [...out];
}

const deviceIds = idsOf('/api/devices');
/** The console's languages, for paths that take a language code */
const bootAnswer = answers['/api/console/bootstrap']?.body as
	{ lang?: { available?: { code: string }[] } } | undefined;
const langCodes = (bootAnswer?.lang?.available ?? []).map((l) => l.code);
const probes = new Set<string>();
for (const p of srcPaths) {
	// A GET that ends the session or starts something
	if (/speed-test|logout|sign-?out|\/(revoke|restart|execute|deploy|sync|test)$/.test(p)) continue;
	if (!p.includes('{}')) {
		probes.add(p);
		continue;
	}
	const parts = p.split('/');
	const i = parts.indexOf('{}');
	const list = parts.slice(0, i).join('/');
	let ids = idsOf(list);
	if (/\/(devices|inventory|activity|viewer)$/.test(list)) ids = [...new Set([...ids, ...deviceIds])];
	// An organization's policies, which no list names
	if (list === '/api/panel/policies') ids = idsOf('/api/panel/org');
	if (/\/(translations|languages|strings)$/.test(list)) ids = [...new Set([...ids, ...langCodes])];
	// The access sheet of a person or a group, which has no list of its own
	if (list === '/api/panel/access/users') ids = idsOf('/api/users');
	if (list === '/api/panel/access/groups') ids = idsOf('/api/panel/user-groups');
	for (const id of ids.slice(0, 30)) {
		const one = [...parts];
		one[i] = encodeURIComponent(id);
		const path = one.join('/');
		if (!path.includes('{}')) probes.add(path);
	}
}
const boot = answers['/api/console/bootstrap']?.body as
	{ lang?: { code?: string; available?: { code: string }[] } } | undefined;
for (const l of boot?.lang?.available ?? []) probes.add(`/api/console/strings/${l.code}`);
console.log(`probing ${probes.size} paths`);
let found = 0;
for (const path of probes) {
	if (answers[path]) continue;
	const r = await ctx.request
		.get(path, { headers: { Accept: 'application/json' }, maxRedirects: 0 })
		.catch(() => null);
	if (!r || r.status() >= 300) continue;
	const type = (r.headers()['content-type'] ?? '').split(';')[0] ?? '';
	const buf = await r.body();
	try {
		if (/json/.test(type)) keep(BASE + path, r.status(), type, JSON.parse(buf.toString('utf8') || 'null'));
		else if (/^text\/|javascript|svg/.test(type)) keep(BASE + path, r.status(), type, buf.toString('utf8'));
		else keep(BASE + path, r.status(), type, { base64: buf.toString('base64') });
		found++;
	} catch {
		/* not JSON after all */
	}
}
console.log(`probe added ${found} answers`);

/* ── The bootstrap in every language: its navigation comes translated ── */
// This session's token (a recording loaded for ND_PROBE_ONLY holds an old one)
const live = (await (await ctx.request.get('/api/console/bootstrap')).json()) as { csrf_token?: string };
const csrf = { 'X-CSRF-Token': live.csrf_token ?? '', Accept: 'application/json' };
for (const l of boot?.lang?.available ?? []) {
	await ctx.request.post(`/api/i18n/set/${l.code}`, { headers: csrf, data: {} });
	const r = await ctx.request.get('/api/console/bootstrap', { headers: { Accept: 'application/json' } });
	if (r.ok()) keep(`${BASE}/api/console/bootstrap?lang=${l.code}`, 200, 'application/json', await r.json());
}
await ctx.request.post(`/api/i18n/set/${boot?.lang?.code ?? 'en'}`, { headers: csrf, data: {} });

await browser.close();
fs.mkdirSync(OUT.replace(/\/[^/]+$/, ''), { recursive: true });
// Sorted keys, so two recordings compare line by line once unpacked and formatted
const sorted = Object.fromEntries(
	Object.keys(answers)
		.sort()
		.map((k) => [k, answers[k]])
);
fs.writeFileSync(OUT, zlib.gzipSync(JSON.stringify({ capturedAt, answers: sorted }), { level: 9 }));
console.log(`${Object.keys(answers).length} answers from ${pages} pages written to ${OUT}`);
