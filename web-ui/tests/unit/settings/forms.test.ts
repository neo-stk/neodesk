// @vitest-environment node
/**
 * The logic behind Settings › General, Sign-in and Appearance: what the
 * forms load from the server and send back (lib/settings/general.ts,
 * signin.ts, appearance.ts).
 */
import * as v from 'valibot';
import { ConnectionMode } from '#lib/api/settings.ts';
import {
	COLOR_KEYS,
	DEFAULT_SLIDES,
	MAX_SLIDES,
	BG_MAX,
	BG_TYPES,
	brandingFromServer,
	brandingPayload,
	fileProblem,
	fontStack,
	moveSlide,
	paletteColors,
	textOn
} from '#lib/settings/appearance.ts';
import { connectionFacts, meshGroupIdValid, savedLine, splitHostPort } from '#lib/settings/general.ts';
import { wholeInRange } from '#lib/settings/numbers.ts';
import {
	ldapFromServer,
	ldapPayload,
	oidcFromServer,
	oidcPayload,
	passwordRules,
	suggestedRedirect,
	validOidcRedirect
} from '#lib/settings/signin.ts';

describe('General', () => {
	const conn = (o: Record<string, unknown>) => connectionFacts(v.parse(ConnectionMode, o));

	test('a mesh group ID is a short name without spaces (L384)', () => {
		for (const ok of ['office', 'lab-2.x_y', 'A1']) expect(meshGroupIdValid(ok)).toBe(true);
		for (const bad of ['', 'lab group', 'lab/ä?', 'x'.repeat(65)]) expect(meshGroupIdValid(bad)).toBe(false);
	});

	test('numbers outside their range are refused, not turned into the default or the limit (L418)', () => {
		expect(wholeInRange(2000, 0, 30000)).toBe(2000);
		expect(wholeInRange('0', 0, 30000)).toBe(0);
		expect(wholeInRange(30000, 0, 30000)).toBe(30000);
		for (const bad of [30001, -1, 2.5, '', null, undefined, 'abc', Number.NaN]) {
			expect(wholeInRange(bad, 0, 30000)).toBeNull();
		}
		expect(wholeInRange(0, 1, 3650)).toBeNull();
		expect(wholeInRange(99999, 1, 3650)).toBeNull();
		expect(wholeInRange(7, 1, 3650)).toBe(7);
	});

	test('the strategy can be saved only when the console found the service settings', () => {
		expect(conn({ mode: 'relay_only', source: 'systemd' }).writable).toBe(true);
		expect(conn({ mode: 'relay_only', source: 'defaults' }).writable).toBe(false);
		expect(conn({ mode: 'p2p_first', deployment: 'docker' }).writable).toBe(true);
		expect(conn({ mode: 'p2p_first' }).writable).toBe(false);
		expect(conn({ mode: 'p2p_first', source: 'env', writable: false }).writable).toBe(false);
	});

	test('missing values get the old defaults', () => {
		expect(conn({ mode: 'weird', source: 'env' }).settings).toEqual({
			mode: 'p2p_first',
			p2p_fallback_ms: 2000,
			same_nat_relay: true,
			allow_shared_nat_initiator: false,
			logged_in_only_initiator: false,
			operator_only_outbound: false
		});
		expect(conn({ mode: 'p2p_first', p2p_fallback_ms: 0, same_nat_relay: false }).settings).toMatchObject({
			p2p_fallback_ms: 0,
			same_nat_relay: false
		});
	});

	test('what the running server uses', () => {
		expect(
			conn({ mode: 'p2p_first', runtime: { always_use_relay: true, p2p_fallback_ms: 1500 } }).runtime
		).toEqual({
			relayOnly: true,
			ms: '1500'
		});
		expect(conn({ mode: 'p2p_first', runtime: {} }).runtime).toEqual({ relayOnly: false, ms: '-' });
		expect(conn({ mode: 'p2p_first' }).runtime).toBeNull();
	});

	test('addresses for the diagram', () => {
		expect(splitHostPort('remote.example.com', 21116)).toEqual({ host: 'remote.example.com', port: 21116 });
		expect(splitHostPort('remote.example.com:3000', 21116)).toEqual({
			host: 'remote.example.com',
			port: 3000
		});
		expect(splitHostPort('https://api.example.com:21114/x', 1)).toEqual({
			host: 'api.example.com',
			port: 21114
		});
		expect(splitHostPort('[2001:db8::1]:21117', 1)).toEqual({ host: '2001:db8::1', port: 21117 });
		expect(splitHostPort('2001:db8::1', 9)).toEqual({ host: '2001:db8::1', port: 9 });
		expect(splitHostPort('  ', 21117)).toEqual({ host: '', port: 21117 });
	});

	test('the saved line names the saved parts, or nothing', () => {
		expect(savedLine(['A', 'B'], (p) => `Saved: ${p}.`)).toBe('Saved: A, B.');
		expect(savedLine([], (p) => `Saved: ${p}.`)).toBe('');
	});
});

describe('Sign-in', () => {
	test("the password rule is the server's: at least 8 characters, nothing else (L94)", () => {
		const rules = (pw: string) => passwordRules(pw).map((r) => [r.id, r.met]);
		expect(rules('')).toEqual([['length', false]]);
		expect(rules('sixsix7')).toEqual([['length', false]]);
		expect(rules('alllower')).toEqual([['length', true]]);
		expect(rules('12345678')).toEqual([['length', true]]);
	});

	test('the SSO redirect must end in a callback path', () => {
		expect(validOidcRedirect('https://desk.example.com/api/auth/oidc/callback')).toBe(true);
		expect(validOidcRedirect('http://10.0.0.5:5000/api/oidc/callback/')).toBe(true);
		expect(validOidcRedirect('https://desk.example.com/')).toBe(false);
		expect(validOidcRedirect('javascript:alert(1)//api/auth/oidc/callback')).toBe(false);
		expect(validOidcRedirect('ftp://x/api/auth/oidc/callback')).toBe(false);
		expect(validOidcRedirect('')).toBe(false);
		expect(suggestedRedirect('https://desk.example.com/')).toBe(
			'https://desk.example.com/api/auth/oidc/callback'
		);
	});

	test('LDAP: defaults in, trimmed text out, numbers as typed', () => {
		const v0 = ldapFromServer({});
		expect(v0.port).toBe(389);
		expect(v0.conn_timeout_seconds).toBe(10);
		expect(v0.default_role).toBe('viewer');
		const out = ldapPayload({
			...v0,
			host: '  ldap.example.com ',
			port: null,
			conn_timeout_seconds: 0,
			enabled: true
		});
		expect(out.host).toBe('ldap.example.com');
		// Numbers go out as typed: an empty one is no value, a 0 is refused by the form (L418)
		expect(out.port).toBe(null);
		expect(out.conn_timeout_seconds).toBe(0);
		expect(out.enabled).toBe(true);
		expect(ldapFromServer({ port: '636', enabled: 1 })).toMatchObject({ port: 636, enabled: true });
	});

	test('LDAP: Auto-create users is on unless the server says it is off, and is sent', () => {
		expect(ldapFromServer({}).allow_signup).toBe(true);
		const off = ldapFromServer({ allow_signup: false });
		expect(off.allow_signup).toBe(false);
		expect(ldapPayload(off).allow_signup).toBe(false);
		expect(ldapPayload(ldapFromServer({})).allow_signup).toBe(true);
	});

	test('OIDC: defaults in, the console address when the panel URL is empty', () => {
		const v0 = oidcFromServer({ auto_discovery: false, allow_signup: false }, 'https://desk.example.com');
		expect(v0.panel_url).toBe('https://desk.example.com');
		expect(v0.scopes).toBe('openid profile email');
		expect(v0.claim_username).toBe('preferred_username');
		expect(v0.auto_discovery).toBe(false);
		expect(v0.allow_signup).toBe(false);
		expect(oidcFromServer({}, 'x').auto_discovery).toBe(true);
		// PKCE is on unless the server says a saved configuration has it off
		expect(oidcFromServer({}, 'x').use_pkce).toBe(true);
		expect(oidcFromServer({ use_pkce: false }, 'x').use_pkce).toBe(false);
		expect(oidcPayload({ ...v0, panel_url: '  ' }, 'https://o').panel_url).toBe('https://o');
	});
});

describe('Appearance', () => {
	test('what the form starts with when the server has nothing', () => {
		const v0 = brandingFromServer({});
		expect(v0.theme_mode).toBe('system');
		expect(v0.logo_type).toBe('default');
		expect(v0.logo_icon).toBe('dns');
		expect(v0.login_promo_mode).toBe('slides');
		expect(v0.login_slides).toEqual(DEFAULT_SLIDES);
		expect(v0.show_powered_by).toBe(true);
		expect(Object.keys(v0.colors).sort()).toEqual([...COLOR_KEYS].sort());
	});

	test('stored values: auto is dark, "false" switches are off, unknown kinds fall back', () => {
		const v0 = brandingFromServer({
			theme_mode: 'auto',
			show_powered_by: 'false',
			bg_type: 'video',
			login_bg_type: 'none',
			bg_blur: '12',
			login_slides: [{ title: 'Hi', overlay: '30' }]
		});
		expect(v0.theme_mode).toBe('dark');
		expect(v0.show_powered_by).toBe(false);
		expect(v0.bg_type).toBe('none');
		expect(v0.login_bg_type).toBe('none');
		expect(v0.bg_blur).toBe(12);
		expect(v0.login_slides).toEqual([
			{ id: 'slide-1', slide_key: '', image_url: '', title: 'Hi', body: '', overlay: 30 }
		]);
	});

	test('sent back as the old page sent it', () => {
		const v0 = brandingFromServer({
			colors: { bg_primary: '#112233', text_primary: 'red', accent_blue: '' }
		});
		const out = brandingPayload({
			...v0,
			app_name: '',
			bg_blur: 4,
			bg_color: '  #000000 '
		});
		expect(out.colors).toEqual({ bg_primary: '#112233' });
		expect(out.app_name).toBe('NeoDesk');
		expect(out.bg_blur).toBe('4');
		expect(out.show_powered_by).toBe('true');
		expect(out.bg_color).toBe('#000000');
		expect((out.login_slides as { order: number; overlay: string }[])[1]).toMatchObject({
			order: 1,
			overlay: '45'
		});
	});

	test('at most ten slides are sent', () => {
		const many = Array.from({ length: 12 }, (_x, i) => ({ ...DEFAULT_SLIDES[0]!, id: `s${i}` }));
		const out = brandingPayload({ ...brandingFromServer({}), login_slides: many });
		expect((out.login_slides as unknown[]).length).toBe(MAX_SLIDES);
	});

	test('moving slides', () => {
		const s = DEFAULT_SLIDES.map((x) => ({ ...x }));
		expect(moveSlide(s, 0, 1).map((x) => x.id)).toEqual(['remote', 'free', 'secure', 'platforms']);
		expect(moveSlide(s, 0, -1).map((x) => x.id)).toEqual(['free', 'remote', 'secure', 'platforms']);
		expect(moveSlide(s, 3, 1).map((x) => x.id)).toEqual(['free', 'remote', 'secure', 'platforms']);
	});

	test('palette colours for the custom fields, only the ones it has', () => {
		expect(paletteColors({ bg_primary: '#000000', accent_blue_hover: '#111111', text_primary: '' })).toEqual({
			bg_primary: '#000000'
		});
		expect(paletteColors(null)).toEqual({});
	});

	test('preview helpers', () => {
		expect(textOn('#ffffff')).toBe('#000000');
		expect(textOn('#0d1117')).toBe('#ffffff');
		expect(textOn('nope')).toBe('');
		expect(fontStack('Inter')).toBe('"Inter", var(--font)');
		expect(fontStack('a"; } body { x')).toBe('"a  body  x", var(--font)');
		expect(fontStack('  ')).toBe('');
	});

	test('pictures over 8 MB or of another type are refused before upload', () => {
		expect(fileProblem({ size: BG_MAX + 1, type: 'image/png' }, BG_TYPES, BG_MAX)).toBe('size');
		expect(fileProblem({ size: 10, type: 'image/svg+xml' }, BG_TYPES, BG_MAX)).toBe('type');
		expect(fileProblem({ size: 10, type: 'image/webp' }, BG_TYPES, BG_MAX)).toBeNull();
	});
});
