/**
 * The demo's invites ("Add a computer") and quick support links: made, listed,
 * followed, revoked and opened in the visitor's browser. Nobody can use one,
 * so an invite stays open and a session waits until it is cancelled or runs
 * out. The page of a link (/join/<code>, /s/<code>) works in the browser that
 * made it and offers the published NeoDesk Companion; it has no commands and
 * no link into an installed NeoDesk, which would need a server.
 */

import type { Invite, PublicCode, PublicDownload, SupportSession } from '#lib/api/onboard.ts';
import type { Answer, DemoStore } from './store.ts';

type Obj = Record<string, unknown>;
type Kind = PublicCode['kind'];
interface Made {
	kind: Kind;
	code: string;
	record: Invite | SupportSession;
}

/** Where the demo keeps the links with their codes: no address of the server */
const LINKS = '/api/onboard/recorded';
const LISTS = { join: '/api/onboard/invites', support: '/api/support/sessions' } as const;
const STATUS = '/api/onboard/status';
const RELEASES = 'https://github.com/neo-stk/neodesk-client/releases/download';
/** The sample company (scripts/demo/fill.ts) */
const COMPANY = 'Fernhill IT';
const HOUR = 3_600_000;

/** The symbols of the server's codes: no 0, 1, I, L, O or U */
const SYMBOLS = '23456789ABCDEFGHJKMNPQRSTVWXYZ';
/** The packages an invite page offers, by their format in a release */
const FORMATS: Record<string, { os: PublicDownload['os']; format: string }> = {
	'windows/exe': { os: 'windows', format: 'exe' },
	'macos/dmg': { os: 'macos', format: 'dmg' },
	'linux/portable': { os: 'linux', format: 'tar.gz' }
};

const isObj = (v: unknown): v is Obj => !!v && typeof v === 'object' && !Array.isArray(v);
const json = (status: number, body: Obj): Answer => ({ status, type: 'application/json', body });
const ok = (body: Obj = {}): Answer => json(200, { success: true, ...body });
const fail = (status: number, code: string): Answer => json(status, { success: false, error: code, code });
const display = (code: string) => `${code.slice(0, 4)}-${code.slice(4)}`;
const random = (n: number) => [...crypto.getRandomValues(new Uint8Array(n))];

export class DemoOnboard {
	private store: DemoStore;

	constructor(store: DemoStore) {
		this.store = store;
	}

	handle(method: string, path: string, body: unknown): Answer | null {
		const get = method === 'GET';
		if (path === STATUS && get) return this.status();
		const page = /^\/api\/onboard\/public\/([^/]+)(\/state)?$/.exec(path);
		if (page && get) return this.page(decodeURIComponent(page[1] ?? ''), !!page[2]);
		for (const kind of ['join', 'support'] as const) {
			const list = LISTS[kind];
			if (path === list && get) return this.list(kind);
			if (path === list && method === 'POST') return this.create(kind, isObj(body) ? body : {});
			if (!path.startsWith(list + '/')) continue;
			const [id = '', verb] = path.slice(list.length + 1).split('/');
			const made = this.links().find((l) => l.kind === kind && l.record.id === id);
			if (!made) return fail(404, 'not_found');
			if (verb === 'mail') return fail(409, 'smtp_not_configured');
			if (verb) return null;
			if (get) return ok(kind === 'join' ? { invite: made.record, devices: [] } : { session: made.record });
			if (method === 'DELETE') return this.end(made);
		}
		return null;
	}

	/** The links that still exist: an invite is gone at its end, a session stays and says it is over */
	private links(): Made[] {
		const body = this.store.get(LINKS)?.body;
		const now = Date.now();
		return (isObj(body) ? (body.links as Made[]) : []).flatMap((l) => {
			if (Date.parse(l.record.expires_at) > now) return [l];
			if (!('status' in l.record)) return [];
			return [{ ...l, record: { ...l.record, status: 'expired' as const } }];
		});
	}

	private save(links: Made[]): void {
		this.store.set(LINKS, ok({ links }));
	}

	/** The recorded instance has no HTTPS; the demo's links do */
	private status(): Answer {
		const a = this.store.get(STATUS);
		if (!a || !isObj(a.body) || !isObj(a.body.console)) return fail(404, 'not_found');
		const { hostname } = new URL(String(a.body.console.base));
		return { ...a, body: { ...a.body, console: { base: `https://${hostname}`, https: true } } };
	}

	private list(kind: Kind): Answer {
		const open = this.links()
			.filter((l) => l.kind === kind && (!('status' in l.record) || l.record.status === 'waiting'))
			.map((l) => l.record);
		return ok({ [kind === 'join' ? 'invites' : 'sessions']: open });
	}

	private create(kind: Kind, body: Obj): Answer {
		const code = random(8)
			.map((n) => SYMBOLS[n % SYMBOLS.length])
			.join('');
		const now = Date.now();
		const hours = kind === 'join' ? Number(body.lifetime_hours) || 168 : 1;
		const base = {
			id: random(8)
				.map((n) => n.toString(16).padStart(2, '0'))
				.join(''),
			name: String(body.name ?? ''),
			email: String(body.email ?? ''),
			folder_id: Number(body.folder_id) || null,
			created_by: 'admin',
			created_at: new Date(now).toISOString(),
			expires_at: new Date(now + hours * HOUR).toISOString()
		};
		const uses = Number(body.uses) || 1;
		const record: Invite | SupportSession =
			kind === 'join'
				? { ...base, folder_name: this.folderName(base.folder_id), max_uses: uses, uses_left: uses }
				: {
						...base,
						status: 'waiting',
						redeemed_at: '',
						consent_at: '',
						ended_at: '',
						ended_by: '',
						end_reason: '',
						device_id: '',
						hostname: '',
						platform: '',
						password_ready: false
					};
		this.save([{ kind, code, record }, ...this.links()]);
		return json(201, {
			success: true,
			[kind === 'join' ? 'invite' : 'session']: record,
			code,
			display_code: display(code),
			link: `${location.origin}/${kind === 'join' ? 'join' : 's'}/${code}`,
			deep_link: '',
			mailed: false
		});
	}

	private folderName(id: number | null): string {
		const body = this.store.get('/api/folders')?.body;
		const folders = isObj(body) && isObj(body.data) ? body.data.folders : null;
		const folder = Array.isArray(folders) ? (folders as Obj[]).find((f) => f.id === id) : null;
		return String(folder?.name ?? '');
	}

	/** An invite is revoked and gone; a session nobody took ends, and its dialog says so */
	private end(made: Made): Answer {
		const others = this.links().filter((l) => l.record.id !== made.record.id);
		if (!('status' in made.record)) {
			this.save(others);
			return ok();
		}
		if (made.record.status !== 'waiting') return ok({ session: made.record });
		const session: SupportSession = {
			...made.record,
			status: 'expired',
			ended_at: new Date().toISOString(),
			ended_by: 'supporter'
		};
		this.save([{ ...made, record: session }, ...others]);
		return ok({ session });
	}

	/** What the page of a link shows; every link that can't be used gets the one refusal */
	private page(code: string, state: boolean): Answer {
		const made = this.links().find((l) => l.code === code.toUpperCase().replaceAll('-', ''));
		if (!made || ('status' in made.record && made.record.status !== 'waiting'))
			return json(404, { success: false, error: 'invalid_or_expired' });
		if (state) return ok({ state: 'waiting' });
		return ok({
			kind: made.kind,
			app: 'companion',
			code: made.code,
			display_code: display(made.code),
			expires_at: made.record.expires_at,
			server: { name: COMPANY, host: location.host, https: true, address: location.origin },
			publisher: '',
			supporter: made.record.created_by,
			company: COMPANY,
			downloads: this.downloads(),
			deep_link: ''
		});
	}

	/** The newest recorded Companion release, from where it is published */
	private downloads(): PublicDownload[] {
		const body = this.store.get('/api/companion-releases')?.body;
		const release = isObj(body) && Array.isArray(body.releases) ? (body.releases as Obj[])[0] : null;
		const manifest = release && isObj(release.manifest) ? release.manifest : null;
		if (!release || !manifest || !Array.isArray(manifest.assets)) return [];
		return (manifest.assets as Obj[]).flatMap((a) => {
			const offer = FORMATS[`${String(a.platform)}/${String(a.format)}`];
			if (!offer) return [];
			return [
				{
					...offer,
					app: 'companion' as const,
					arch: a.arch === 'aarch64' ? 'arm64' : 'x64',
					version: String(manifest.version),
					size_bytes: Number(a.size),
					file: String(a.name),
					url: `${RELEASES}/${String(release.tag)}/${String(a.name)}`
				}
			];
		});
	}
}
