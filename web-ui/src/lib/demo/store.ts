/**
 * The demo's data: the server answers recorded from a seeded instance
 * (scripts/demo/crawl.ts), moved forward in time so the recording looks
 * as fresh as today, plus what the visitor changed. Changes stay in this
 * browser (localStorage) and never reach a server.
 */

export interface Answer {
	status: number;
	type: string;
	body: unknown;
}

export interface DemoData {
	capturedAt: number;
	answers: Record<string, Answer>;
}

export const STATE_KEY = 'nd-demo-state-v1';
const DAY = 86_400_000;

interface Saved {
	signedIn: boolean;
	lang: string | null;
	/** Answers the visitor changed, by key; null for one they deleted */
	changed: Record<string, Answer | null>;
	nextId: number;
}

function blank(): Saved {
	return { signedIn: false, lang: null, changed: {}, nextId: 1 };
}

function readSaved(): Saved {
	try {
		const raw = localStorage.getItem(STATE_KEY);
		if (!raw) return blank();
		const s = JSON.parse(raw) as Partial<Saved>;
		return { ...blank(), ...s, changed: s.changed ?? {} };
	} catch {
		return blank();
	}
}

/* ── Moving the recording to today ── */

const ISO = /^(\d{4})-(\d{2})-(\d{2})(?:([T ])(\d{2}):(\d{2})(?::(\d{2})(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?)?$/;
const TIME_KEY =
	/(_at|At|time|Time|_ts|seen|Seen|online|Online|date|Date|stamp|expires|Expires|since|Since|until|Until|last|Last|start|Start|end|End)$/;

function pad(n: number, w = 2): string {
	return String(n).padStart(w, '0');
}

/** The same date text, `ms` later, in the same format */
export function shiftDateText(s: string, ms: number, days: number): string {
	const m = ISO.exec(s);
	if (!m) return s;
	if (!m[4]) {
		const d = new Date(Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3])) + days * DAY);
		return `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}`;
	}
	const zone = m[9];
	const t = Date.parse(zone ? s.replace(' ', 'T') : s.replace(' ', 'T') + 'Z');
	if (Number.isNaN(t)) return s;
	const d = new Date(t + ms);
	if (zone && zone !== 'Z') {
		// An offset: the shifted moment in UTC with Z, which the console reads the same
		const iso = d.toISOString();
		return m[8] ? iso : iso.replace(/\.\d{3}Z$/, 'Z');
	}
	let out =
		`${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}${m[4]}` +
		`${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}`;
	if (m[7] !== undefined) out += `:${pad(d.getUTCSeconds())}`;
	if (m[8]) out += '.' + pad(d.getUTCMilliseconds(), 3).slice(0, m[8].length - 1);
	if (zone) out += 'Z';
	return out;
}

/** Every date in a recorded answer, `ms` later */
export function shiftDates(v: unknown, ms: number, key = ''): unknown {
	const days = Math.round(ms / DAY);
	if (typeof v === 'string') return v.length >= 10 && v.length <= 35 ? shiftDateText(v, ms, days) : v;
	if (typeof v === 'number' && TIME_KEY.test(key)) {
		if (v > 1.5e12 && v < 2.2e12) return v + ms;
		if (v > 1.5e9 && v < 2.2e9) return v + Math.round(ms / 1000);
		return v;
	}
	if (Array.isArray(v)) return v.map((x) => shiftDates(x, ms, key));
	if (v && typeof v === 'object') {
		const out: Record<string, unknown> = {};
		for (const [k, x] of Object.entries(v)) out[k] = shiftDates(x, ms, k);
		return out;
	}
	return v;
}

/* ── The store ── */

export class DemoStore {
	private base: Record<string, Answer> = {};
	private saved: Saved = blank();
	private saveTimer: ReturnType<typeof setTimeout> | null = null;

	load(data: DemoData, now = Date.now()): void {
		const ms = now - data.capturedAt;
		for (const [k, a] of Object.entries(data.answers)) {
			this.base[k] = /json/.test(a.type) ? { ...a, body: shiftDates(a.body, ms) } : a;
		}
		this.saved = readSaved();
	}

	get signedIn(): boolean {
		return this.saved.signedIn;
	}
	set signedIn(on: boolean) {
		this.saved.signedIn = on;
		this.persist();
	}
	get lang(): string | null {
		return this.saved.lang;
	}
	set lang(code: string | null) {
		this.saved.lang = code;
		this.persist();
	}

	newId(): number {
		const n = this.saved.nextId++;
		this.persist();
		return n;
	}

	/** The answer for a key: the visitor's version first, then the recording */
	get(key: string): Answer | null | undefined {
		if (key in this.saved.changed) return this.saved.changed[key];
		return this.base[key];
	}

	set(key: string, a: Answer | null): void {
		this.saved.changed[key] = a;
		this.persist();
	}

	/** Every key, the visitor's included (deleted ones left out) */
	keys(): string[] {
		const all = new Set([...Object.keys(this.base), ...Object.keys(this.saved.changed)]);
		return [...all].filter((k) => this.get(k) != null);
	}

	private persist(): void {
		if (this.saveTimer) return;
		this.saveTimer = setTimeout(() => {
			this.saveTimer = null;
			try {
				localStorage.setItem(STATE_KEY, JSON.stringify(this.saved));
			} catch {
				/* full or blocked: the changes last until the tab closes */
			}
		}, 50);
	}

	/** Another page of the demo saved its changes, or reset the demo: go on from there */
	sync(): void {
		this.saved = readSaved();
	}

	/**
	 * Write what isn't written yet, now (before a navigation that reloads the
	 * page). A page without changes writes nothing: it would undo a reset or
	 * what another page saved since.
	 */
	flush(): void {
		if (!this.saveTimer) return;
		clearTimeout(this.saveTimer);
		this.saveTimer = null;
		try {
			localStorage.setItem(STATE_KEY, JSON.stringify(this.saved));
		} catch {
			/* see persist */
		}
	}
}
