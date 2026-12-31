/* eslint-disable no-console -- a command-line tool that reports its progress */
/**
 * Records the demo's data: signs in to a seeded test instance as the
 * admin, opens every page of the console, its tabs, rows and links, and
 * keeps every GET answer of the server (API, strings, branding, the boot
 * script) in one snapshot file. The demo build answers from that file in
 * the browser (src/lib/demo), so demo.neode.sk needs no server.
 *
 * Writes are blocked while it crawls, so the instance keeps its data.
 * ND_PAGES browser pages (6 by default) share the work.
 *
 *   ND_URL=http://bdgo-demo:5000 ND_PASSWORD_FILE=/stack/secrets/admin_password \
 *     node scripts/demo/crawl.ts demo/snapshot.json.gz
 *
 * Runs in the Playwright image (mcr.microsoft.com/playwright) with the
 * web-ui's node_modules; see scripts/demo/README.md.
 */
import { chromium, type Page, type Response } from '@playwright/test';
import fs from 'node:fs';
import zlib from 'node:zlib';
import { CHAT_KEY, CHAT_SOCKET, type ChatRecording } from '../../src/lib/demo/chat.ts';

const BASE = process.env.ND_URL ?? 'http://127.0.0.1:3375';
const USER = process.env.ND_USER ?? 'admin';
const PASSWORD = fs
	.readFileSync(process.env.ND_PASSWORD_FILE ?? '/stack/secrets/admin_password', 'utf8')
	.trim();
const OUT = process.argv[2] ?? 'demo/snapshot.json.gz';
const capturedAt = Date.now();
const ROUTES = JSON.parse(fs.readFileSync('build/routes.json', 'utf8')) as { id: string; pattern: string }[];

interface Answer {
	status: number;
	type: string;
	body: unknown;
}

/** Server answers the demo replays, by method-less "path?query" */
const answers: Record<string, Answer> = {};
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

/** Keeps a body as JSON, text or base64, by its type */
function keepBody(url: string, status: number, type: string, buf: Buffer): void {
	if (/json/.test(type)) keep(url, status, type, JSON.parse(buf.toString('utf8') || 'null'));
	else if (/^text\/|javascript|svg/.test(type)) keep(url, status, type, buf.toString('utf8'));
	else keep(url, status, type, { base64: buf.toString('base64') });
}

async function record(res: Response): Promise<void> {
	const req = res.request();
	if (req.method() !== 'GET' || req.resourceType() === 'document') return;
	const type = (res.headers()['content-type'] ?? '').split(';')[0] ?? '';
	try {
		keepBody(res.url(), res.status(), type, await res.body());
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
async function newPage(): Promise<Page> {
	const page = await ctx.newPage();
	page.on('response', (r) => void record(r));
	page.on('dialog', (d) => void d.dismiss());
	return page;
}

async function signIn(page: Page) {
	await page.goto('/login?autoLaunch=0');
	await page.fill('#username', USER);
	await page.fill('#password', PASSWORD);
	await page.press('#password', 'Enter');
	await page.waitForURL((u) => !/\/login$/.test(u.pathname), { timeout: 20_000 });
}
const pagesOpen = [await newPage()];
await signIn(pagesOpen[0] as Page);
while (pagesOpen.length < Number(process.env.ND_PAGES ?? 6)) pagesOpen.push(await newPage());

const settle = async (page: Page) => {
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

async function clickAll(
	page: Page,
	selector: string,
	limit: number,
	after?: () => Promise<void>
): Promise<void> {
	const n = Math.min(await page.locator(selector).count(), limit);
	for (let i = 0; i < n; i++) {
		const el = page.locator(selector).nth(i);
		if (!(await el.isVisible().catch(() => false))) continue;
		await el.click({ timeout: 2000 }).catch(() => null);
		await settle(page);
		if (after) await after();
	}
}

let pages = 0;
async function addLinks(page: Page): Promise<void> {
	for (const a of await page
		.locator('a[href]')
		.evaluateAll((els) => els.map((e) => e.getAttribute('href')))) {
		if (a) add(a);
	}
}

async function crawlPath(page: Page, path: string): Promise<void> {
	await page.goto(path).catch(() => null);
	await settle(page);
	if (/\/login$/.test(new URL(page.url()).pathname)) {
		console.log('  signed out, signing in again');
		await signIn(page);
		await page.goto(path).catch(() => null);
		await settle(page);
	}
	await addLinks(page);
	if (/^\/remote\//.test(path)) {
		await page.waitForTimeout(3000);
		return;
	}
	// Tabs (settings sections, device tabs) and the rows that open a panel
	await clickAll(page, 'main [role="tab"]', 30, () => addLinks(page));
	await clickAll(page, 'main table tbody tr', 6, async () => {
		await clickAll(page, '[role="dialog"] [role="tab"], aside [role="tab"]', 15);
		await page.keyboard.press('Escape').catch(() => null);
	});
}

async function crawlQueue(): Promise<void> {
	let busy = 0;
	await Promise.all(
		pagesOpen.map(async (page) => {
			while (pages < 400 && (queue.length || busy)) {
				const path = queue.shift();
				if (path === undefined) {
					// Another page may still find links
					await new Promise((r) => setTimeout(r, 200));
					continue;
				}
				visited.add(path);
				pages++;
				console.log(`[${pages}] ${path} (${queue.length} queued, ${Object.keys(answers).length} answers)`);
				busy++;
				await crawlPath(page, path).finally(() => busy--);
			}
		})
	);
}
await crawlQueue();

// Detail pages the lists lead to by a click, not a link: one of each record
for (const id of idsOf('/api/panel/org')) add(`/organizations/${id}`);
for (const id of idsOf('/api/users').slice(0, 6)) add(`/users/${id}`);
for (const id of idsOf('/api/cdap/devices').slice(0, 4)) add(`/cdap/devices/${id}`);
for (const id of idsOf('/api/panel/org')) add(`/policies/${id}`);
await crawlQueue();

/* ── Probe: every GET path in the source, with the IDs the lists hold ── */
const srcPaths = new Set<string>();
for (const f of fs.readdirSync('src', { recursive: true, encoding: 'utf8' })) {
	if (!/\.(ts|svelte)$/.test(f) || /\.test\./.test(f)) continue;
	let text = fs.readFileSync(`src/${f}`, 'utf8');
	// Paths built by a helper: const base = (id: string) => `/api/panel/org/${enc(id)}`;
	for (const h of text.matchAll(/const (\w+) = \([^)]*\) => `(\/api\/[^`]+)`/g)) {
		text = text.replaceAll(new RegExp(String.raw`\$\{${h[1]}\([^)]*\)\}`, 'g'), h[2] ?? '');
	}
	for (const m of text.matchAll(/['`](\/api\/[^'`?\s]+)/g)) {
		srcPaths.add((m[1] ?? '').replace(/\$\{[^}]*\}/g, '{}'));
	}
}

/** IDs in a list answer (objects with an id, a device id, a code or a name) */
function idsIn(body: unknown, out = new Set<string>()): string[] {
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
	visit(body, 0);
	return [...out];
}

/** The IDs in the recorded answers of `listPath` */
function idsOf(listPath: string): string[] {
	const out = new Set<string>();
	for (const [key, a] of Object.entries(answers)) {
		if (key.split('?')[0] === listPath && a.status < 400) idsIn(a.body, out);
	}
	return [...out];
}

const deviceIds = idsOf('/api/devices');
/** The console's languages, for paths that take a language code */
const bootAnswer = answers['/api/console/bootstrap']?.body as
	{ lang?: { code?: string; available?: { code: string }[] } } | undefined;
const langCodes = (bootAnswer?.lang?.available ?? []).map((l) => l.code);
const probes = new Set<string>();
for (const p of srcPaths) {
	// A full backup: the instance's database and keys
	if (p === '/api/settings/backup') continue;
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
for (const code of langCodes) probes.add(`/api/console/strings/${code}`);
console.log(`probing ${probes.size} paths`);
let found = 0;
async function probe(path: string): Promise<void> {
	if (answers[path]) return;
	const r = await ctx.request
		.get(path, { headers: { Accept: 'application/json' }, maxRedirects: 0 })
		.catch(() => null);
	if (!r || r.status() >= 300) return;
	const type = (r.headers()['content-type'] ?? '').split(';')[0] ?? '';
	const buf = await r.body();
	try {
		keepBody(BASE + path, r.status(), type, buf);
		found++;
	} catch {
		/* not JSON after all */
	}
}
const left = [...probes];
await Promise.all(
	pagesOpen.map(async () => {
		for (let path = left.shift(); path !== undefined; path = left.shift()) await probe(path);
	})
);
// A webhook's delivery log and its events, which open from a menu
for (const id of idsOf('/api/integrations/targets')) {
	const log = `/api/integrations/targets/${id}/deliveries?limit=50`;
	await probe(log);
	for (const d of idsIn(answers[log]?.body)) await probe(`/api/integrations/deliveries/${d}`);
}
console.log(`probe added ${found} answers`);

/* ── The chat: its messages come over its socket ── */
async function recordChat(page: Page): Promise<void> {
	const lists = ['/api/chat/inbox?filter=open', '/api/chat/inbox?filter=closed', '/api/chat/team'];
	const ids: string[] = [];
	for (const path of lists) {
		await probe(path);
		const { conversations } = answers[path]?.body as { conversations: { id: string }[] };
		ids.push(...conversations.map((c) => c.id));
	}
	const { welcome, histories } = await page.evaluate(
		([path, wanted]) =>
			new Promise<{ welcome: unknown; histories: Record<string, unknown> }>((done, fail) => {
				const socket = new WebSocket(location.origin.replace(/^http/, 'ws') + path + '?v=3');
				const out = { welcome: null as unknown, histories: {} as Record<string, unknown> };
				const late = setTimeout(() => fail(new Error("the chat's socket did not answer")), 15_000);
				socket.onmessage = (e) => {
					const frame = JSON.parse(String(e.data)) as { type: string; conversation_id: string };
					if (frame.type === 'welcome') {
						out.welcome = frame;
						for (const id of wanted)
							socket.send(JSON.stringify({ type: 'history', conversation_id: id, before: '0', limit: 100 }));
					}
					if (frame.type === 'history') out.histories[frame.conversation_id] = frame;
					if (!out.welcome || Object.keys(out.histories).length < wanted.length) return;
					clearTimeout(late);
					socket.close();
					done(out);
				};
			}),
		[CHAT_SOCKET, ids] as const
	);
	const rooms: ChatRecording['rooms'] = [];
	for (const id of ids) {
		const detail = await ctx.request.get(`/api/chat/conversations/${encodeURIComponent(id)}`);
		const { conversation, device, people, assignable } =
			(await detail.json()) as ChatRecording['rooms'][number];
		const { messages, reads } = histories[id] as ChatRecording['rooms'][number];
		rooms.push({ conversation, device, people, assignable, messages, reads });
	}
	keep(BASE + CHAT_KEY, 200, 'application/json', { welcome, rooms });
	console.log(`${rooms.length} conversations`);
}
await recordChat(pagesOpen[0] as Page);

/* ── The bootstrap in every language: its navigation comes translated ── */
// This session's token
const live = (await (await ctx.request.get('/api/console/bootstrap')).json()) as { csrf_token?: string };
const csrf = { 'X-CSRF-Token': live.csrf_token ?? '', Accept: 'application/json' };
for (const code of langCodes) {
	await ctx.request.post(`/api/i18n/set/${code}`, { headers: csrf, data: {} });
	const r = await ctx.request.get('/api/console/bootstrap', { headers: { Accept: 'application/json' } });
	if (r.ok()) keep(`${BASE}/api/console/bootstrap?lang=${code}`, 200, 'application/json', await r.json());
}
await ctx.request.post(`/api/i18n/set/${bootAnswer?.lang?.code ?? 'en'}`, { headers: csrf, data: {} });

/* ── The machine it ran on: an invented server instead ── */
const GB = 1024 ** 3;
const DISK = { total_bytes: 200 * GB, used_bytes: 61 * GB, free_bytes: 139 * GB };
function inventServer(): void {
	const snapshot = (
		answers['/api/server-management/resources']?.body as { snapshot?: Record<string, unknown> }
	)?.snapshot;
	const info = answers['/api/system/info']?.body as Record<string, unknown> | undefined;
	if (!snapshot || !info)
		throw new Error('the answers about the server are missing; look for their new path');
	Object.assign(snapshot, {
		cpu_percent: 7,
		mem: { total_bytes: 16 * GB, free_bytes: 11 * GB, used_bytes: 5 * GB, used_percent: 31.3 },
		swap: { total_bytes: 4 * GB, used_bytes: 0, free_bytes: 4 * GB },
		load: [0.31, 0.27, 0.22],
		uptime_seconds: 1_900_800,
		cpu_count: 4,
		cpu_model: 'Virtual CPU',
		release: '6.8.0-generic',
		disks: [
			{
				mount: '/',
				fstype: 'ext4',
				size_bytes: DISK.total_bytes,
				used_bytes: DISK.used_bytes,
				avail_bytes: DISK.free_bytes
			}
		],
		history: [{ at: snapshot.at, cpu_percent: 7, mem_percent: 31.3 }]
	});
	for (const n of (snapshot.network ?? []) as Record<string, unknown>[]) n.mac = '02:00:00:00:00:10';
	info.disks = [{ mount: '/', ...DISK }];
}
inventServer();

/**
 * The server counts the installed Companions from their heartbeats, which
 * nobody sends here: count those of the update groups (fill.ts). The older
 * of the two releases was imported last; the newer one is the news.
 */
function countCompanions(): void {
	const auto = answers['/api/companion-releases/auto-import']?.body as Record<string, unknown> | undefined;
	const rollout = answers['/api/companion-releases/rollout']?.body as
		{ devices?: { kind: string; version: string }[] } | undefined;
	if (!auto || !rollout?.devices?.length)
		throw new Error('no Companions in the recording; run fill.ts first');
	const counts = new Map<string, { kind: string; version: string; count: number }>();
	for (const { kind, version } of rollout.devices) {
		const seen = counts.get(kind + version) ?? { kind, version, count: 0 };
		seen.count++;
		counts.set(kind + version, seen);
	}
	auto.versions = [...counts.values()].sort((a, b) => b.version.localeCompare(a.version));
	auto.last_import = auto.offered;
}
countCompanions();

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
