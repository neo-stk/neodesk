/**
 * Turns the console into the demo (builds with ND_DEMO=1 only): before the
 * app starts, fetch, WebSocket, EventSource and sendBeacon are replaced, so
 * every request to the server is answered in the browser by the demo's
 * responder (responder.ts) and nothing leaves the page. The data comes from
 * /demo/data.json next to the app (scripts/demo/build.ts).
 */

import { base } from '#lib/nav.ts';
import { CHAT_SOCKET } from './chat.ts';
import { DemoResponder } from './responder.ts';
import { DemoStore, STATE_KEY, type DemoData } from './store.ts';

export const demoStore = new DemoStore();
const server = new DemoResponder(demoStore);

const realFetch = typeof window !== 'undefined' ? window.fetch.bind(window) : fetch;

/** The app's own files, which the static host serves */
const ownFile = (p: string) => /^\/(_ui|fonts|demo|img\/flags)\//.test(p) || p === '/favicon.svg';

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

async function bodyOf(input: RequestInfo | URL, init?: RequestInit): Promise<unknown> {
	let raw: unknown = init?.body;
	if (raw === undefined && input instanceof Request) raw = await input.clone().text();
	if (typeof raw !== 'string') return raw ?? null;
	try {
		return JSON.parse(raw);
	} catch {
		return raw;
	}
}

function toResponse(a: { status: number; type: string; body: unknown }): Response {
	const headers = { 'Content-Type': a.type || 'application/json' };
	if (a.status === 204) return new Response(null, { status: 204 });
	if (a.body && typeof a.body === 'object' && 'base64' in a.body && typeof a.body.base64 === 'string') {
		const bin = Uint8Array.from(atob(a.body.base64), (c) => c.charCodeAt(0));
		return new Response(bin, { status: a.status, headers });
	}
	const text = /json/.test(a.type) ? JSON.stringify(a.body) : String(a.body ?? '');
	return new Response(text, { status: a.status, headers });
}

async function demoFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
	const url = new URL(input instanceof Request ? input.url : String(input), location.href);
	if (url.origin !== location.origin) return realFetch(input, init);
	let path = url.pathname;
	if (base && path.startsWith(base)) path = path.slice(base.length) || '/';
	if (ownFile(path)) return realFetch(input, init);
	const method = (init?.method ?? (input instanceof Request ? input.method : 'GET')).toUpperCase();
	// Strings: one file per language next to the data
	const strings = /^\/api\/console\/strings\/([\w-]+)$/.exec(path);
	if (strings) return realFetch(`${base}/demo/strings/${strings[1]}.json`);
	if (!path.startsWith('/api/') && method === 'GET' && demoStore.get(path) == null)
		return realFetch(input, init);
	// A server takes a moment
	await sleep(40 + Math.random() * 90);
	const answer = server.handle({ method, path, search: url.search, body: await bodyOf(input, init) });
	return toResponse(answer);
}

/** A socket that opens and stays quiet: live updates have nothing to say in the demo, except the chat's */
class DemoSocket extends EventTarget {
	static readonly CONNECTING = 0;
	static readonly OPEN = 1;
	static readonly CLOSING = 2;
	static readonly CLOSED = 3;
	readonly CONNECTING = 0;
	readonly OPEN = 1;
	readonly CLOSING = 2;
	readonly CLOSED = 3;
	readyState = 0;
	binaryType: BinaryType = 'blob';
	bufferedAmount = 0;
	extensions = '';
	protocol = '';
	readonly url: string;
	onopen: ((e: Event) => void) | null = null;
	onmessage: ((e: MessageEvent) => void) | null = null;
	onclose: ((e: CloseEvent) => void) | null = null;
	onerror: ((e: Event) => void) | null = null;
	constructor(url: string | URL) {
		super();
		this.url = String(url);
		setTimeout(() => {
			if (this.readyState !== 0) return;
			this.readyState = 1;
			const e = new Event('open');
			this.onopen?.(e);
			this.dispatchEvent(e);
			if (this.isChat)
				this.leaveChat = server.chat.join((frame) => {
					const message = new MessageEvent('message', { data: JSON.stringify(frame) });
					this.onmessage?.(message);
					this.dispatchEvent(message);
				});
		}, 60);
	}
	private get isChat(): boolean {
		return new URL(this.url, location.href).pathname === base + CHAT_SOCKET;
	}
	private leaveChat: (() => void) | null = null;
	send(data?: unknown): void {
		if (!this.leaveChat || typeof data !== 'string') return;
		// Answered a moment later, as over a line: the page shows a message as on its way first
		setTimeout(() => server.chat.receive(JSON.parse(data)), 60);
	}
	close(code = 1000, reason = ''): void {
		if (this.readyState >= 2) return;
		this.readyState = 3;
		this.leaveChat?.();
		this.leaveChat = null;
		const e = new CloseEvent('close', { code, reason, wasClean: true });
		this.onclose?.(e);
		this.dispatchEvent(e);
	}
}

class QuietEventSource extends EventTarget {
	static readonly CONNECTING = 0;
	static readonly OPEN = 1;
	static readonly CLOSED = 2;
	readyState = 0;
	readonly url: string;
	readonly withCredentials = false;
	onopen: ((e: Event) => void) | null = null;
	onmessage: ((e: MessageEvent) => void) | null = null;
	onerror: ((e: Event) => void) | null = null;
	constructor(url: string | URL) {
		super();
		this.url = String(url);
		setTimeout(() => {
			this.readyState = 1;
			this.onopen?.(new Event('open'));
		}, 60);
	}
	close(): void {
		this.readyState = 2;
	}
}

/** Host name, system and user of each recorded device, by ID */
function demoDevices(): Record<string, { hostname: string; platform: string; username: string }> {
	const out: Record<string, { hostname: string; platform: string; username: string }> = {};
	const a = demoStore.get('/api/devices');
	const body = a?.body as { data?: { devices?: unknown[] } } | undefined;
	for (const d of body?.data?.devices ?? []) {
		const x = d as Record<string, unknown>;
		if (typeof x.id !== 'string') continue;
		out[x.id] = {
			hostname: String(x.hostname ?? x.id),
			platform: String(x.platform ?? x.os ?? ''),
			username: String(x.username ?? 'user')
		};
	}
	return out;
}

export async function installDemo(): Promise<void> {
	const res = await realFetch(`${base}/demo/data.json`, { cache: 'no-cache' });
	demoStore.load((await res.json()) as DemoData);
	const w = window as unknown as Record<string, unknown>;
	// The viewer draws each device as its own computer (remote/client/mock-session.ts)
	w.__ndDemoDevices = demoDevices();
	w.fetch = demoFetch;
	// Changes are written a moment later; a page that goes away writes them now
	addEventListener('pagehide', () => demoStore.flush());
	addEventListener('storage', (e) => {
		if (e.key === STATE_KEY) demoStore.sync();
	});
	w.WebSocket = DemoSocket;
	w.EventSource = QuietEventSource;
	try {
		navigator.sendBeacon = () => true;
	} catch {
		/* read-only in this browser: the beacons go nowhere anyway */
	}
	// The language the visitor picked: the boot script names the recording's
	const boot = w.__ND_BOOT__ as { lang?: string; dir?: string; strings_url?: string } | undefined;
	const lang = demoStore.lang;
	if (boot && lang) {
		const dir = ['ar', 'he', 'fa', 'ur'].includes(lang) ? 'rtl' : 'ltr';
		boot.lang = lang;
		boot.dir = dir;
		boot.strings_url = `/api/console/strings/${lang}`;
		document.documentElement.lang = lang;
		document.documentElement.dir = dir;
	}
	// Sign out is a page of the server: here it ends the demo session
	if (location.pathname === `${base}/logout`) {
		demoStore.signedIn = false;
		demoStore.flush();
		location.replace(`${base}/login`);
		await new Promise(() => {});
	}
}
