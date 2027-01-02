import * as v from 'valibot';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import {
	InviteDetail,
	NewInvite,
	NewSession,
	OnboardStatus,
	PublicCode,
	SupportSession
} from '#lib/api/onboard.ts';
import { DemoResponder } from '#lib/demo/responder.ts';
import {
	DemoStore,
	STATE_KEY,
	shiftDateText,
	shiftDates,
	type Answer,
	type DemoData
} from '#lib/demo/store.ts';

const T0 = Date.parse('2026-11-01T10:00:00Z');
const ok = (body: unknown): Answer => ({ status: 200, type: 'application/json', body });

function recording(): DemoData {
	return {
		capturedAt: T0,
		answers: {
			'/api/console/bootstrap': ok({
				success: true,
				user: { id: 1 },
				lang: {
					code: 'en',
					dir: 'ltr',
					available: [{ code: 'en' }, { code: 'de' }, { code: 'ar', dir: 'rtl' }]
				}
			}),
			'/api/console/bootstrap?lang=ar': ok({
				success: true,
				user: { id: 1 },
				nav: [{ id: 'devices', text: 'الأجهزة' }],
				lang: { code: 'ar', dir: 'rtl', available: [{ code: 'en' }, { code: 'ar', dir: 'rtl' }] }
			}),
			'/api/devices': ok({
				success: true,
				data: {
					total: 2,
					devices: [
						{ id: '900100001', hostname: 'reception-01', display_name: '', banned: false, folder_id: 1 },
						{ id: '900100002', hostname: 'accounts-01', display_name: '', banned: false, folder_id: 2 }
					]
				}
			}),
			'/api/devices/900100001': ok({
				success: true,
				data: { id: '900100001', hostname: 'reception-01', display_name: '' }
			}),
			'/api/devices/900100002': ok({
				success: true,
				data: { id: '900100002', hostname: 'accounts-01', display_name: '' }
			}),
			'/api/devices/900100001/services': ok({ services: ['rdp'] }),
			'/api/folders': ok({
				success: true,
				data: [{ id: 1, name: 'Office', color: '#fff', created_at: '2026-10-01T00:00:00Z' }]
			}),
			'/api/settings/email': ok({ success: true, data: { smtpHost: 'mail.example', smtpPort: 587 } }),
			'/api/panel/languages/ar/missing': ok({ missing: ['a'] }),
			'/api/activity?limit=50': ok({ items: [{ id: 1, text: 'fifty' }] }),
			'/api/activity?limit=50&kind=login': ok({ items: [{ id: 2, text: 'logins' }] }),
			'/api/panel/policies/org-1/resolved': ok({
				network: {
					set: true,
					fields: {
						block_direct_p2p: { value: true, source: 'organization', server_value: false },
						ip_allowlist: { value: null, source: 'none' }
					}
				}
			}),
			'/api/onboard/status': ok({
				console: { base: 'http://desk.example.com:3375', https: false },
				mail: false
			}),
			'/api/companion-releases': ok({
				releases: [
					{
						tag: 'companion-v1.8.1',
						manifest: {
							version: '1.8.1',
							assets: [
								{
									name: 'NeoDesk-Companion-1.8.1-x64.exe',
									platform: 'windows',
									arch: 'x86_64',
									format: 'exe',
									size: 27823000
								},
								{
									name: 'NeoDesk-Companion-1.8.1-x64.msi',
									platform: 'windows',
									arch: 'x86_64',
									format: 'msi',
									size: 30314496
								}
							]
						}
					}
				]
			}),
			'/api/enrollment/pending': ok({ success: true, data: [{ id: 'abc123def4567', hostname: 'new-pc' }] })
		}
	};
}

let store: DemoStore;
let server: DemoResponder;
const get = (path: string, search = '') => server.handle({ method: 'GET', path, search, body: null });
const send = (method: string, path: string, body: unknown = {}) =>
	server.handle({ method, path, search: '', body });
const devices = () =>
	(get('/api/devices').body as { data: { total: number; devices: { id: string }[] } }).data;

beforeEach(() => {
	localStorage.clear();
	store = new DemoStore();
	store.load(recording(), T0);
	server = new DemoResponder(store);
});

describe('reads', () => {
	test('the exact key, else the closest query, else a record of the same shape', () => {
		expect(get('/api/activity', '?limit=50&kind=login').body).toEqual({ items: [{ id: 2, text: 'logins' }] });
		expect(get('/api/activity', '?limit=50&page=2').body).toEqual({ items: [{ id: 1, text: 'fifty' }] });
		expect(get('/api/devices/900100099/services').body).toEqual({ services: ['rdp'] });
		expect(get('/api/nothing/here').status).toBe(404);
		// Another endpoint next to a recorded one gets nothing, not the neighbour's answer
		expect(get('/api/settings/metrics').status).toBe(404);
		expect(get('/api/panel/languages/de/missing').body).toEqual({ missing: ['a'] });
	});

	test('a search keeps the records that mention the text', () => {
		const list = (get('/api/devices', '?search=ACCOUNTS').body as { data: { devices: { id: string }[] } })
			.data;
		expect(list.devices.map((d) => d.id)).toEqual(['900100002']);
		// The recording itself is unchanged
		expect(devices().devices).toHaveLength(2);
	});
});

describe('writes', () => {
	test('a PATCH on a record changes it in the list and in its own answer', () => {
		send('PATCH', '/api/devices/900100001', { displayName: 'Front desk' });
		expect(devices().devices[0]).toMatchObject({ id: '900100001', display_name: 'Front desk' });
		expect((get('/api/devices/900100001').body as { data: object }).data).toMatchObject({
			display_name: 'Front desk'
		});
	});

	test('a PATCH on a field of a record merges the field', () => {
		send('PATCH', '/api/devices/900100002/folder', { folder_id: 1 });
		expect(devices().devices[1]).toMatchObject({ folder_id: 1 });
	});

	test('a POST to a list adds a record modelled on the first, with the next ID', () => {
		const res = send('POST', '/api/folders', { name: 'Lab', color: '#0f0' });
		const created = (res.body as { data: { id: number; name: string } }).data;
		expect(created).toMatchObject({ id: 2, name: 'Lab', color: '#0f0' });
		const list = (get('/api/folders').body as { data: { name: string }[] }).data;
		expect(list.map((f) => f.name)).toEqual(['Office', 'Lab']);
	});

	test('a DELETE takes the record out of the list and its total', () => {
		send('DELETE', '/api/devices/900100001');
		expect(devices().devices.map((d) => d.id)).toEqual(['900100002']);
		expect(devices().total).toBe(1);
		expect(get('/api/devices/900100001').status).toBe(404);
	});

	test('settings saved with PUT come back on the next read', () => {
		send('PUT', '/api/settings/email', { smtpHost: 'smtp.fernhill-it.de' });
		expect(get('/api/settings/email').body).toMatchObject({
			data: { smtpHost: 'smtp.fernhill-it.de', smtpPort: 587 }
		});
	});

	test('verbs: ban sets the fields the record has, approve takes a request off the list', () => {
		send('POST', '/api/devices/900100002/ban', { reason: 'lost' });
		expect(devices().devices[1]).toMatchObject({ banned: true });
		expect(devices().devices[1]).not.toHaveProperty('status_tier');
		send('POST', '/api/enrollment/approve/abc123def4567');
		expect((get('/api/enrollment/pending').body as { data: unknown[] }).data).toEqual([]);
	});

	test('changes survive a reload of the page', () => {
		send('DELETE', '/api/devices/900100001');
		store.flush();
		const again = new DemoStore();
		again.load(recording(), T0);
		expect(
			new DemoResponder(again).handle({ method: 'GET', path: '/api/devices', search: '', body: null }).body
		).toMatchObject({
			data: { devices: [{ id: '900100002' }] }
		});
	});

	test('a page that closes without changes of its own leaves what was saved or reset since', () => {
		send('DELETE', '/api/devices/900100001');
		store.flush();
		const saved = localStorage.getItem(STATE_KEY);
		const other = new DemoStore();
		other.load(recording(), T0);
		localStorage.removeItem(STATE_KEY);
		other.flush();
		expect(saved).not.toBeNull();
		expect(localStorage.getItem(STATE_KEY)).toBeNull();
	});
});

describe('session', () => {
	test('the console starts only after Sign in, and Sign out ends it', () => {
		expect(get('/api/console/bootstrap').status).toBe(401);
		expect(send('POST', '/api/auth/login', { username: 'admin', password: 'demo' }).body).toMatchObject({
			success: true
		});
		expect(get('/api/console/bootstrap').status).toBe(200);
		send('POST', '/api/auth/logout');
		expect(get('/api/console/bootstrap').status).toBe(401);
	});

	test('a language picked in the console is the one the bootstrap names', () => {
		send('POST', '/api/auth/login');
		send('POST', '/api/i18n/set/ar');
		expect(get('/api/console/bootstrap').body).toMatchObject({
			lang: { code: 'ar', dir: 'rtl' },
			nav: [{ text: 'الأجهزة' }]
		});
		send('POST', '/api/i18n/set/de');
		expect(get('/api/console/bootstrap').body).toMatchObject({ lang: { code: 'de' } });
	});
});

describe('policies', () => {
	const send = (method: string, body: unknown) =>
		server.handle({ method, path: '/api/panel/policies/org-1/network', search: '', body });
	const network = () =>
		(get('/api/panel/policies/org-1/resolved').body as { network: { set: boolean; fields: unknown } })
			.network;

	test('a saved group is in force, a cleared one falls back to the server', () => {
		expect(send('PUT', { ip_allowlist: ['10.0.0.0/8'] }).status).toBe(200);
		expect(network()).toEqual({
			set: true,
			fields: {
				block_direct_p2p: { value: null, source: 'server', server_value: false },
				ip_allowlist: { value: ['10.0.0.0/8'], source: 'organization' }
			}
		});
		send('DELETE', null);
		expect(network()).toMatchObject({
			set: false,
			fields: { ip_allowlist: { value: null, source: 'none' } }
		});
	});
});

describe('time', () => {
	test('dates move forward by the time since the recording, in their own format', () => {
		const day = 86_400_000;
		expect(shiftDateText('2026-11-01T10:00:00Z', 2 * day + 3_600_000, 2)).toBe('2026-11-03T11:00:00Z');
		expect(shiftDateText('2026-11-01 10:00:00', day, 1)).toBe('2026-11-02 10:00:00');
		expect(shiftDateText('2026-11-01T10:00:00.123Z', day, 1)).toBe('2026-11-02T10:00:00.123Z');
		expect(shiftDateText('2026-11-30', day, 1)).toBe('2026-12-01');
		expect(shiftDateText('not a date', day, 1)).toBe('not a date');
	});

	test('timestamps move only under keys that name a time', () => {
		const out = shiftDates(
			{ last_seen: T0, createdAt: T0 / 1000, port: 1_700_000_000, note: '2026-11-01' },
			1000
		) as Record<string, unknown>;
		expect(out).toEqual({
			last_seen: T0 + 1000,
			createdAt: T0 / 1000 + 1,
			port: 1_700_000_000,
			note: '2026-11-01'
		});
	});

	test('a recording loaded later looks as fresh as when it was made', () => {
		store.load(recording(), T0 + 30 * 86_400_000);
		const list = (get('/api/folders').body as { data: { created_at: string }[] }).data;
		expect(list[0]?.created_at).toBe('2026-10-31T00:00:00Z');
	});
});

describe('invites and quick support links', () => {
	const INVITES = '/api/onboard/invites';
	const SESSIONS = '/api/support/sessions';
	const field = (path: string, name: string) => (get(path).body as Record<string, unknown>)[name];
	const invite = (body: unknown = {}) => v.parse(NewInvite, send('POST', INVITES, body).body);
	const session = () => v.parse(NewSession, send('POST', SESSIONS).body);

	afterEach(() => vi.useRealTimers());

	test('a new invite is open with its choices until it is revoked, and so is its page', () => {
		store.set('/api/folders', ok({ data: { folders: [{ id: 3, name: 'Servers' }] } }));
		const made = invite({ folder_id: 3, lifetime_hours: 24, uses: 5 });
		expect(made.invite).toMatchObject({ folder_id: 3, folder_name: 'Servers', max_uses: 5, uses_left: 5 });
		expect(made.link).toBe(`${location.origin}/join/${made.code}`);
		expect(field(INVITES, 'invites')).toEqual([made.invite]);
		const detail = `${INVITES}/${made.invite.id}`;
		expect(v.parse(InviteDetail, get(detail).body).invite.id).toBe(made.invite.id);
		const page = `/api/onboard/public/${made.code}`;
		expect(v.parse(PublicCode, get(page).body).kind).toBe('join');

		expect(send('DELETE', detail).status).toBe(200);
		expect(field(INVITES, 'invites')).toEqual([]);
		expect(get(detail).status).toBe(404);
		expect(get(page).status).toBe(404);
	});

	test('a quick support session waits until its link is cancelled', () => {
		const made = session();
		const own = `${SESSIONS}/${made.session.id}`;
		const state = `/api/onboard/public/${made.code}/state`;
		expect(field(own, 'session')).toMatchObject({ status: 'waiting' });
		expect(get(state).body).toMatchObject({ state: 'waiting' });

		const ended = (send('DELETE', own).body as { session: unknown }).session;
		expect(v.parse(SupportSession, ended)).toMatchObject({ status: 'expired', ended_by: 'supporter' });
		expect(field(own, 'session')).toMatchObject({ status: 'expired' });
		expect(field(SESSIONS, 'sessions')).toEqual([]);
		expect(get(state).status).toBe(404);
	});

	test('a link stops at its end', () => {
		vi.useFakeTimers();
		invite({ lifetime_hours: 1 });
		const own = `${SESSIONS}/${session().session.id}`;
		vi.setSystemTime(Date.now() + 3_600_001);
		expect(field(INVITES, 'invites')).toEqual([]);
		expect(field(SESSIONS, 'sessions')).toEqual([]);
		expect(field(own, 'session')).toMatchObject({ status: 'expired', ended_by: '' });
	});

	test('the demo sends no mail and says so', () => {
		const made = invite();
		const to = { code: made.code, to: 'ana@example.com' };
		expect(send('POST', `${INVITES}/${made.invite.id}/mail`, to)).toMatchObject({
			status: 409,
			body: { code: 'smtp_not_configured' }
		});
	});

	test('the page of a link offers the published Companion for each system', () => {
		const page = v.parse(PublicCode, get(`/api/onboard/public/${invite().code}`).body);
		expect(page.downloads).toEqual([
			{
				app: 'companion',
				os: 'windows',
				arch: 'x64',
				format: 'exe',
				version: '1.8.1',
				size_bytes: 27823000,
				file: 'NeoDesk-Companion-1.8.1-x64.exe',
				url: 'https://github.com/neo-stk/neodesk-client/releases/download/companion-v1.8.1/NeoDesk-Companion-1.8.1-x64.exe'
			}
		]);
	});

	test('the console is on HTTPS, as the links are', () => {
		expect(v.parse(OnboardStatus, get('/api/onboard/status').body).console).toEqual({
			base: 'https://desk.example.com',
			https: true
		});
	});
});
