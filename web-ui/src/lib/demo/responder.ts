/**
 * The demo's responder: the server, inside the browser: answers the console's requests
 * from the recorded answers (store.ts) and applies writes to them, so a
 * renamed device keeps its new name, a deleted user leaves the list and
 * saved settings stay saved, for this visitor only.
 *
 * Writes are applied by shape, not by endpoint:
 * - PATCH/PUT on a path with a recorded object: merged into it
 * - PATCH/PUT on <list>/<id>[/<field>]: merged into the item of the list
 * - POST on a path with a recorded list: a new item, modelled on the first
 * - DELETE on <list>/<id>: the item leaves the list
 * - POST on <list>/<id>/<verb>: what the verb means (ban, approve, ...)
 * Everything else answers success and changes nothing. The chat has its own
 * part (chat.ts), since its socket needs the conversations too, and so have
 * invites and quick support links (onboard.ts), whose pages need the codes.
 */

import { DemoChat } from './chat.ts';
import { DemoOnboard } from './onboard.ts';
import type { Answer, DemoStore } from './store.ts';

type Obj = Record<string, unknown>;

export interface DemoRequest {
	method: string;
	path: string;
	search: string;
	body: unknown;
}

const ROLLOUT = '/api/companion-releases/rollout';
const COMPANION_SOURCE = '/api/companion-releases/source';

const isObj = (v: unknown): v is Obj => !!v && typeof v === 'object' && !Array.isArray(v);
const clone = <T>(v: T): T => (v === undefined ? v : (JSON.parse(JSON.stringify(v)) as T));
const json = (status: number, body: unknown): Answer => ({ status, type: 'application/json', body });
const ok = (extra: Obj = {}): Answer => json(200, { success: true, ...extra });

/** A path segment that names one record: a number, a UUID, a device ID, a long hex key */
const isIdSeg = (s: string) =>
	/^\d+$/.test(s) || /^[0-9a-f]{8}-[0-9a-f-]{27}$/i.test(s) || /^[0-9a-f]{12,}$/i.test(s);

/** A language code: de, pt, zh-TW */
const isLangSeg = (s: string) => /^[a-z]{2}(-[A-Z]{2})?$/.test(s);

const snake = (k: string) => k.replace(/[A-Z]/g, (c) => '_' + c.toLowerCase());
const camel = (k: string) => k.replace(/_([a-z])/g, (_, c: string) => c.toUpperCase());

/** Write the body's fields into an object, under the spelling the object already uses */
export function mergeInto(target: Obj, body: Obj): void {
	for (const [k, v] of Object.entries(body)) {
		if (k in target) target[k] = v;
		else if (snake(k) in target) target[snake(k)] = v;
		else if (camel(k) in target) target[camel(k)] = v;
		else target[k] = v;
	}
}

/** The arrays of records in an answer, with the object that holds each (for its total) */
export function listsIn(body: unknown, depth = 0): { arr: Obj[]; holder: Obj | null }[] {
	const out: { arr: Obj[]; holder: Obj | null }[] = [];
	if (depth > 3) return out;
	if (Array.isArray(body)) {
		if (body.length === 0 || body.some(isObj)) out.push({ arr: body as Obj[], holder: null });
		return out;
	}
	if (!isObj(body)) return out;
	for (const v of Object.values(body)) {
		if (Array.isArray(v) && (v.length === 0 || v.some(isObj))) out.push({ arr: v as Obj[], holder: body });
		else if (isObj(v)) out.push(...listsIn(v, depth + 1));
	}
	return out;
}

const ID_KEYS = ['id', 'device_id', 'deviceId', 'guid', 'uuid', 'code', 'key', 'username', 'name'];
export function matchesId(item: Obj, id: string): boolean {
	return ID_KEYS.some((k) => item[k] !== undefined && item[k] !== null && String(item[k]) === id);
}

const SEARCH_PARAMS = ['q', 'search', 'query', 'filter_text'];

export class DemoResponder {
	readonly chat: DemoChat;
	private onboard: DemoOnboard;

	constructor(private store: DemoStore) {
		this.chat = new DemoChat(store);
		this.onboard = new DemoOnboard(store);
	}

	handle(req: DemoRequest): Answer {
		const special =
			this.special(req) ??
			this.onboard.handle(req.method, req.path, req.body) ??
			this.chat.handle(req.method, req.path, req.search, req.body);
		if (special) return special;
		if (req.method === 'GET' || req.method === 'HEAD') return this.read(req.path, req.search);
		return this.write(req);
	}

	/* ── Reads ── */

	/** The recorded key for a path: exact, else the same path with the closest query, else the same shape */
	findKey(path: string, search: string): string | null {
		const exact = path + search;
		if (this.store.get(exact) != null) return exact;
		// Deleted by the visitor: no stand-in from another record
		if (this.store.get(path) === null) return null;
		const params = new URLSearchParams(search);
		const keys = this.store.keys();
		let best: string | null = null;
		let bestScore = -1;
		for (const k of keys) {
			const [p, q = ''] = k.split('?');
			if (p !== path) continue;
			const kp = new URLSearchParams(q);
			let score = 0;
			for (const [name, val] of params) if (kp.get(name) === val) score += 2;
			// A key with fewer extra filters is closer
			score -= [...kp.keys()].filter((n) => !params.has(n)).length;
			if (score > bestScore) {
				best = k;
				bestScore = score;
			}
		}
		if (best) return best;
		// The same shape with another record (/api/devices/<new id>/services) or another
		// language (/api/panel/languages/<code>/missing). Any other segment names another
		// endpoint, whose answer would not fit: nothing then.
		const segs = path.split('/');
		for (const k of keys) {
			const ks = (k.split('?')[0] ?? '').split('/');
			if (ks.length !== segs.length) continue;
			let diff = 0;
			let fits = true;
			for (let i = 0; i < ks.length && fits; i++) {
				const [x, y] = [ks[i] ?? '', segs[i] ?? ''];
				if (x === y) continue;
				diff++;
				fits = (isIdSeg(x) && isIdSeg(y)) || (isLangSeg(x) && isLangSeg(y));
			}
			if (fits && diff > 0) return k;
		}
		return null;
	}

	read(path: string, search: string): Answer {
		const key = this.findKey(path, search);
		if (!key) {
			console.warn('[demo] no recorded answer for GET', path + search);
			return json(404, { success: false, error: 'Not available in the demo' });
		}
		const a = this.store.get(key) as Answer;
		const params = new URLSearchParams(search);
		const q = SEARCH_PARAMS.map((n) => params.get(n)).find((v) => v);
		if (!q || !/json/.test(a.type)) return a;
		// Server-side search: keep the records that mention the text
		const body = clone(a.body);
		const needle = q.toLowerCase();
		for (const { arr } of listsIn(body)) {
			const keep = arr.filter((x) => JSON.stringify(x).toLowerCase().includes(needle));
			arr.splice(0, arr.length, ...keep);
		}
		return { ...a, body };
	}

	/* ── Writes ── */

	private write(req: DemoRequest): Answer {
		const { method, path } = req;
		const body = isObj(req.body) ? req.body : {};
		const own = this.store.get(path);

		// A POST to a list: a new record
		if (
			own &&
			/json/.test(own.type) &&
			method === 'POST' &&
			listsIn(own.body).length &&
			!this.looksLikeSettings(own.body, body)
		) {
			return this.create(path, body);
		}

		// <list>/<id>[/<rest>], where the list holds that record
		const segs = path.split('/');
		for (let i = segs.length - 1; i >= 3; i--) {
			const list = segs.slice(0, i).join('/');
			if (!this.hasList(list)) continue;
			const id = decodeURIComponent(segs[i] ?? '');
			const rest = segs.slice(i + 1);
			if (rest.length > 1) break;
			if (rest.length === 1 && method === 'POST') return this.verb(list, id, rest[0] ?? '', body);
			if (!this.holds(list, id)) break;
			if (method === 'DELETE') return rest.length === 0 ? this.remove(list, id) : ok();
			return this.update(list, id, body);
		}

		// The path itself has an answer: settings saved over it
		if (own && /json/.test(own.type) && method !== 'DELETE') {
			const next = clone(own);
			const target = isObj(next.body) && isObj(next.body.data) ? next.body.data : next.body;
			if (isObj(target)) mergeInto(target, body);
			this.store.set(path, next);
			return json(200, isObj(next.body) ? { success: true, ...next.body } : next.body);
		}

		// <list>/<verb>/<id>: /api/enrollment/approve/<id>
		const m = /^(.*)\/(approve|reject|clear-rejection)\/([^/]+)$/.exec(path);
		if (m) {
			const root = m[1] ?? '';
			const list = [root + '/pending', root].find((l) => this.hasList(l));
			if (list) return this.verb(list, decodeURIComponent(m[3] ?? ''), m[2] ?? '', body);
		}

		// <list>/bulk-delete and friends: { ids: [...] }
		if (/bulk|batch/.test(path) && Array.isArray(body.ids)) {
			const list = segs.slice(0, -1).join('/');
			if (/delete|remove/.test(path) && this.hasList(list)) {
				for (const id of body.ids) this.remove(list, String(id));
			}
			return ok();
		}

		return ok(this.fillers());
	}

	/** Fields some write answers carry (a new token, a code, a link), for writes nothing recorded */
	private fillers(): Obj {
		const n = this.store.newId();
		const code = String(100000 + ((n * 7919) % 900000));
		return {
			id: 1000 + n,
			token: `nd_demo_${code}${code}`,
			code,
			password: `demo-${code}`,
			url: `${location.origin}/demo/${code}`,
			link: `${location.origin}/demo/${code}`
		};
	}

	/** A POST of plain fields to an object that holds a list next to its settings */
	private looksLikeSettings(answer: unknown, body: Obj): boolean {
		if (!isObj(answer)) return false;
		const target = isObj(answer.data) ? answer.data : answer;
		const keys = Object.keys(body);
		return keys.length > 0 && keys.every((k) => k in target || snake(k) in target || camel(k) in target);
	}

	/** Keys of every recorded answer for a list path (each query variant) */
	private listKeys(list: string): string[] {
		return this.store.keys().filter((k) => k.split('?')[0] === list);
	}

	/** Whether a variant of the list has the record */
	private holds(list: string, id: string): boolean {
		return this.listKeys(list).some((k) =>
			listsIn(this.store.get(k)?.body).some(({ arr }) => arr.some((x) => isObj(x) && matchesId(x, id)))
		);
	}

	private hasList(list: string): boolean {
		return this.listKeys(list).some((k) => listsIn(this.store.get(k)?.body).length > 0);
	}

	/** Change the record `id` in every variant of `list`, and its own answer */
	private editItem(list: string, id: string, fn: (item: Obj) => void): Obj | null {
		let found: Obj | null = null;
		for (const key of this.listKeys(list)) {
			const a = clone(this.store.get(key) as Answer);
			let changed = false;
			for (const { arr } of listsIn(a.body)) {
				for (const item of arr) {
					if (isObj(item) && matchesId(item, id)) {
						fn(item);
						found = item;
						changed = true;
					}
				}
			}
			if (changed) this.store.set(key, a);
		}
		const detailKey = `${list}/${encodeURIComponent(id)}`;
		const detail = this.store.get(detailKey);
		if (detail && isObj(detail.body)) {
			const d = clone(detail);
			const b = d.body as Obj;
			const target = isObj(b.data) ? b.data : isObj(b.device) ? b.device : isObj(b.user) ? b.user : b;
			fn(target);
			this.store.set(detailKey, d);
			found ??= target;
		}
		return found;
	}

	private update(list: string, id: string, body: Obj): Answer {
		const item = this.editItem(list, id, (it) => mergeInto(it, body));
		return ok(item ? { data: item } : {});
	}

	private remove(list: string, id: string): Answer {
		for (const key of this.listKeys(list)) {
			const a = clone(this.store.get(key) as Answer);
			let changed = false;
			for (const { arr, holder } of listsIn(a.body)) {
				const before = arr.length;
				const keep = arr.filter((x) => !(isObj(x) && matchesId(x, id)));
				if (keep.length !== before) {
					arr.splice(0, arr.length, ...keep);
					changed = true;
					if (holder) {
						for (const t of ['total', 'count', 'totalCount', 'total_count']) {
							if (typeof holder[t] === 'number')
								holder[t] = Math.max(0, (holder[t] as number) - (before - keep.length));
						}
					}
				}
			}
			if (changed) this.store.set(key, a);
		}
		this.store.set(`${list}/${encodeURIComponent(id)}`, null);
		return ok();
	}

	private create(list: string, body: Obj): Answer {
		let created: Obj | null = null;
		const keys = this.listKeys(list);
		// One new ID for every variant of the list
		let newId: unknown = null;
		for (const key of keys) {
			const a = clone(this.store.get(key) as Answer);
			const target = listsIn(a.body).sort((x, y) => y.arr.length - x.arr.length)[0];
			if (!target) continue;
			const { arr, holder } = target;
			const template = arr.find(isObj) ?? {};
			if (newId === null) newId = this.nextIdFor(arr, template.id);
			const item = clone(template);
			for (const k of Object.keys(item)) {
				if (/(_at|At)$/.test(k) && typeof item[k] === 'string') item[k] = new Date().toISOString();
			}
			mergeInto(item, body);
			if ('id' in template || !('id' in item)) item.id = newId;
			arr.push(item);
			if (holder) {
				for (const t of ['total', 'count', 'totalCount', 'total_count']) {
					if (typeof holder[t] === 'number') holder[t] = (holder[t] as number) + 1;
				}
			}
			this.store.set(key, a);
			created ??= item;
		}
		created ??= { ...body, id: newId ?? 1000 + this.store.newId() };
		// The new record's own answer, modelled on another record's
		const sample = this.store.keys().find((k) => {
			const rest = k.slice(list.length + 1);
			return k.startsWith(list + '/') && !rest.includes('/') && !rest.includes('?') && isIdSeg(rest);
		});
		if (sample) {
			const d = clone(this.store.get(sample) as Answer);
			if (isObj(d.body) && isObj(d.body.data)) d.body.data = { ...d.body.data, ...created };
			else if (isObj(d.body)) d.body = { ...d.body, ...created };
			this.store.set(`${list}/${encodeURIComponent(String(created.id))}`, d);
		}
		return json(200, { ...this.fillers(), ...created, success: true, data: created });
	}

	private nextIdFor(arr: Obj[], sampleId: unknown): unknown {
		if (typeof sampleId === 'number') {
			return Math.max(0, ...arr.map((x) => (typeof x.id === 'number' ? x.id : 0))) + 1;
		}
		if (typeof sampleId === 'string' && /^\d+$/.test(sampleId)) {
			return String(Math.max(0, ...arr.map((x) => Number(x.id) || 0)) + 1);
		}
		if (typeof sampleId === 'string' && /^[0-9a-f]{8}-/i.test(sampleId)) return crypto.randomUUID();
		return 1000 + this.store.newId();
	}

	private verb(list: string, id: string, verb: string, body: Obj): Answer {
		const now = new Date().toISOString();
		const sets: Record<string, Obj> = {
			ban: { banned: true, ban_reason: body.reason ?? '', banned_at: now, status_tier: 'BANNED' },
			unban: { banned: false, ban_reason: '', banned_at: null, status_tier: 'OFFLINE' },
			disable: { disabled: true, enabled: false },
			enable: { disabled: false, enabled: true },
			resolve: { status: 'resolved', resolved_at: now },
			close: { status: 'closed', closed_at: now },
			reopen: { status: 'open' },
			accept: { status: 'accepted', accepted_at: now },
			ack: { acknowledged: true, acknowledged_at: now },
			revoke: { revoked: true, revoked_at: now, status: 'revoked' },
			restore: { soft_deleted: false, deleted_at: null },
			unlock: { locked: false, locked_until: null },
			read: { read: true, is_read: true }
		};
		if (verb === 'approve' || verb === 'reject' || verb === 'clear-rejection') return this.remove(list, id);
		const fields = sets[verb];
		if (fields) {
			// Only fields the record has, so a list keeps its shape
			const item = this.editItem(list, id, (it) => {
				for (const [k, v] of Object.entries(fields)) if (k in it) it[k] = v;
			});
			return ok(item ? { data: item } : {});
		}
		return ok(this.fillers());
	}

	/* ── Requests with a meaning of their own ── */

	/** The key of a Mac's background service: approved, refused, or its approval taken back */
	private decideServiceKey(id: string, verb: string): void {
		const path = `/api/devices/${encodeURIComponent(id)}`;
		const a = clone(this.store.get(path));
		const device = a && isObj(a.body) && isObj(a.body.data) ? a.body.data : null;
		if (a && device && isObj(device.service_key)) {
			const { approved, request } = device.service_key;
			if (verb === 'approve' && isObj(request))
				device.service_key = {
					approved: { ...request, approved_at: new Date().toISOString(), approved_by: 'admin' }
				};
			else if (verb === 'refuse' && isObj(request))
				device.service_key = { ...device.service_key, request: { ...request, refused: true } };
			else if (verb === 'withdraw' && isObj(approved))
				device.service_key = { request: { ...approved, refused: true } };
			this.store.set(path, a);
		}
		if (verb !== 'withdraw') this.remove('/api/onboard/service-keys', id);
	}

	/** How far each Companion is after a change, as the server says it */
	private rolloutResults(body: Obj, groups: Obj[]): void {
		for (const g of groups) g.results = {};
		for (const d of (Array.isArray(body.devices) ? body.devices : []) as Obj[]) {
			const g = groups.find((x) => x.name === d.group);
			if (!g) continue;
			if (!d.group && !body.require_approval) d.result = 'automatic';
			else if (!g.tag) d.result = 'unpinned';
			else if (d.version === g.version) d.result = 'installed';
			else if (d.version === g.rollback_from) d.result = 'rollback_pending';
			else
				d.result =
					String(d.version).localeCompare(String(g.version), 'en', { numeric: true }) < 0
						? 'pending'
						: 'ahead';
			const results = g.results as Record<string, number>;
			results[String(d.result)] = (results[String(d.result)] ?? 0) + 1;
		}
	}

	/** The Companions' update groups: a release pinned or promoted, approval turned on or off */
	private changeRollout(change: Obj): Answer {
		const a = clone(this.store.get(ROLLOUT));
		if (!a || !isObj(a.body)) return ok();
		const body = a.body;
		const groups = (Array.isArray(body.groups) ? body.groups : []) as Obj[];
		const group = groups.find((g) => g.name === (change.action === 'promote' ? 'production' : change.group));
		if (group && typeof change.tag === 'string') {
			group.rollback_from = change.action === 'rollback' ? group.version : '';
			group.tag = change.tag;
			group.version = change.tag.replace(/^companion-v/, '');
			if (group.name === 'production') body.approved_tag = change.tag;
		}
		if (change.action === 'approval') body.require_approval = change.on;
		if (change.action === 'assign' && Array.isArray(body.devices))
			for (const d of body.devices as Obj[]) if (d.device_id === change.device_id) d.group = change.group;
		// Companions without a group follow Production's release while approval is on
		const production = groups.find((g) => g.name === 'production');
		const ungrouped = groups.find((g) => g.name === '');
		if (production && ungrouped) {
			const { tag, version, rollback_from } = body.require_approval
				? production
				: { tag: '', version: '', rollback_from: '' };
			Object.assign(ungrouped, { tag, version, rollback_from });
			this.rolloutResults(body, groups);
		}
		this.store.set(ROLLOUT, a);
		// The page reads the approval from the import source
		const source = clone(this.store.get(COMPANION_SOURCE));
		if (source && isObj(source.body)) {
			Object.assign(source.body, {
				require_approval: body.require_approval,
				approved_tag: body.approved_tag
			});
			this.store.set(COMPANION_SOURCE, source);
		}
		return a;
	}

	private special(req: DemoRequest): Answer | null {
		const { method, path } = req;
		const s = this.store;
		if (path === '/api/onboard/service-keys/approve' && method === 'POST') {
			const keys = isObj(req.body) && Array.isArray(req.body.keys) ? req.body.keys : [];
			const ids = keys.map((k) => String(k).split('=')[0] ?? '');
			for (const id of ids) this.decideServiceKey(id, 'approve');
			return ok({ results: ids.map((id) => ({ device_id: id })) });
		}
		const key = /^\/api\/onboard\/devices\/([^/]+)\/service-key\/(refuse|withdraw)$/.exec(path);
		if (key && method === 'POST') {
			this.decideServiceKey(decodeURIComponent(key[1] ?? ''), key[2] ?? '');
			return ok();
		}
		if (path === ROLLOUT && method === 'PUT' && isObj(req.body)) return this.changeRollout(req.body);
		if (path === '/api/auth/login' && method === 'POST') {
			s.signedIn = true;
			s.flush();
			return ok({ totp_required: false, password_change_required: false });
		}
		if (path === '/api/auth/logout') {
			s.signedIn = false;
			s.flush();
			return ok();
		}
		if ((path === '/api/console/bootstrap' || path === '/api/auth/verify') && !s.signedIn) {
			return json(401, { success: false, error: 'Not signed in', code: 'session_required' });
		}
		if (path === '/api/console/bootstrap') {
			// Recorded in every language: the navigation comes translated
			const inLang = s.lang ? s.get(`/api/console/bootstrap?lang=${s.lang}`) : null;
			const a = clone((inLang ?? s.get('/api/console/bootstrap')) as Answer);
			const b = a.body as Obj;
			const lang = isObj(b.lang) ? b.lang : null;
			if (lang && s.lang) {
				const avail = Array.isArray(lang.available) ? (lang.available as Obj[]) : [];
				const pick = avail.find((l) => l.code === s.lang);
				if (pick) {
					lang.code = pick.code;
					lang.dir = pick.dir ?? (['ar', 'he', 'fa', 'ur'].includes(String(pick.code)) ? 'rtl' : 'ltr');
				}
			}
			return a;
		}
		const lang = /^\/api\/i18n\/set\/([\w-]+)$/.exec(path);
		if (lang && method !== 'GET') {
			s.lang = lang[1] ?? null;
			return ok({ lang: lang[1] });
		}
		if (/^\/api\/users\/me\/(language|preferences)$/.test(path) && isObj(req.body)) {
			const code = req.body.language ?? req.body.preferred_language ?? req.body.lang;
			if (typeof code === 'string') s.lang = code;
		}
		// The viewer: every device draws the demo desktop
		const viewer = /^\/api\/remote\/viewer\/([^/]+)$/.exec(path);
		if (viewer && method === 'GET') {
			const a = this.read(path, req.search);
			if (a.status !== 200 || !isObj(a.body)) return a;
			const body = clone(a.body);
			body.mock_remote = { scenario: 'ok' };
			return { ...a, body };
		}
		const policy = /^(\/api\/panel\/policies\/[^/]+)\/([^/]+)$/.exec(path);
		if (policy && (method === 'PUT' || method === 'DELETE')) {
			const saved = method === 'PUT' && isObj(req.body) ? req.body : {};
			return this.savePolicyGroup(policy[1] ?? '', policy[2] ?? '', saved);
		}
		return null;
	}

	/** One group of an organization's policy, in the answer that says what is in force */
	private savePolicyGroup(org: string, group: string, saved: Obj): Answer {
		const resolved = clone(this.store.get(`${org}/resolved`));
		const entry = isObj(resolved?.body) ? resolved.body[group] : null;
		if (resolved && isObj(entry) && isObj(entry.fields)) {
			entry.set = Object.keys(saved).length > 0;
			for (const [name, field] of Object.entries(entry.fields)) {
				if (!isObj(field)) continue;
				field.value = saved[name] ?? null;
				field.source =
					field.value !== null ? 'organization' : field.server_value !== undefined ? 'server' : 'none';
			}
			this.store.set(`${org}/resolved`, resolved);
		}
		return ok();
	}
}
