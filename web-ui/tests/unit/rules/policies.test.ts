// @vitest-environment node
import { describe, expect, test } from 'vitest';
import type { ResolvedPolicies } from '../../../src/lib/api/policies.ts';
import {
	auditSection,
	changedGroups,
	FIELD_IDS,
	fieldProblems,
	groupBody,
	groupFields,
	isAddressRange,
	isRelayAddress,
	setCount,
	undoWrites,
	valuesFromResolved,
	whoApplies,
	writesFor
} from '../../../src/lib/rules/policies.ts';
import { appliesWords, clientWords } from '../../../src/lib/rules/policy-words.ts';

/** A resolved answer as the server gives it: every group, every field, nothing stored */
function resolved(stored: Record<string, Record<string, unknown>> = {}): ResolvedPolicies {
	const out: ResolvedPolicies = {};
	for (const id of FIELD_IDS) {
		const [group = '', name = ''] = id.split('.');
		const values = stored[group] ?? {};
		const g = (out[group] ??= {
			set: Object.keys(values).length > 0,
			applied_by: group === 'network' ? 'server' : 'device',
			device_app_applies: false,
			desktop_app_applies: [],
			receiver_applies: [],
			headless_applies: [],
			timing: group === 'network' ? 'server_minute' : 'device_next_check',
			fields: {}
		});
		const has = name in values;
		g.fields[name] = { value: has ? values[name] : null, source: has ? 'organization' : 'none' };
		if (id === 'network.block_direct_p2p') {
			g.fields[name] = {
				...g.fields[name],
				source: has ? 'organization' : 'server',
				server_value: true,
				server_setting: { label_key: 'settings.connection_mode_title', href: '/settings#x' }
			};
		}
	}
	return out;
}

describe('values from the policies in force', () => {
	test('a group never saved has no rule in any field: no defaults are invented', () => {
		const v = valuesFromResolved(resolved());
		expect(Object.keys(v).sort()).toEqual([...FIELD_IDS].sort());
		for (const id of FIELD_IDS) expect(v[id], id).toBeNull();
	});

	test('only what the organization stored becomes a value; 0, off and empty lists stay', () => {
		const v = valuesFromResolved(
			resolved({
				connection: { mode: 'unattended', idle_lock_timeout_minutes: 0 },
				features: { allow_audio: false },
				security: { allowed_operators: ['remote_operator', 'demo_operator'] },
				network: { allowed_relay_servers: [] }
			})
		);
		expect(v['connection.mode']).toBe('unattended');
		expect(v['connection.idle_lock_timeout_minutes']).toBe(0);
		expect(v['connection.max_session_duration_minutes']).toBeNull();
		expect(v['features.allow_audio']).toBe(false);
		expect(v['features.allow_clipboard']).toBeNull();
		expect(v['security.allowed_operators']).toEqual(['remote_operator', 'demo_operator']);
		expect(v['network.allowed_relay_servers']).toEqual([]);
		// The server's connection strategy is where the value comes from, not a rule here
		expect(v['network.block_direct_p2p']).toBeNull();
	});

	test('the fields of each group in page order', () => {
		expect(groupFields('features')).toEqual([
			'features.allow_file_transfer',
			'features.allow_clipboard',
			'features.allow_audio',
			'features.allow_recording',
			'features.allow_printing'
		]);
		expect(groupFields('update')).toEqual(['update.auto_update', 'update.channel']);
	});
});

describe('saving', () => {
	test('a group body holds only the fields with a rule; none left means no body (DELETE)', () => {
		const v = valuesFromResolved(resolved());
		expect(groupBody('features', v)).toBeNull();
		v['features.allow_audio'] = false;
		expect(groupBody('features', v)).toEqual({ allow_audio: false });
		v['network.ip_allowlist'] = ['10.0.0.0/8'];
		expect(groupBody('network', v)).toEqual({ ip_allowlist: ['10.0.0.0/8'] });
	});

	test('"People can remove the app" is a security switch: off blocks the uninstall, not set allows it', () => {
		expect(groupFields('security')).toContain('security.allow_uninstall');
		const loaded = valuesFromResolved(resolved({ security: { require_2fa: true } }));
		expect(loaded['security.allow_uninstall']).toBeNull();
		const v = { ...loaded, 'security.allow_uninstall': false };
		expect(writesFor(v, loaded)).toEqual([
			{ group: 'security', body: { require_2fa: true, allow_uninstall: false } }
		]);
	});

	test('only changed groups are written: PUT with the rules, DELETE when the last rule went', () => {
		const loaded = valuesFromResolved(
			resolved({ connection: { mode: 'unattended' }, update: { channel: 'beta' } })
		);
		const v = { ...loaded };
		expect(changedGroups(v, loaded)).toEqual([]);
		expect(writesFor(v, loaded)).toEqual([]);
		v['connection.mode'] = 'attended';
		v['update.channel'] = null;
		expect(changedGroups(v, loaded)).toEqual(['connection', 'update']);
		expect(writesFor(v, loaded)).toEqual([
			{ group: 'connection', body: { mode: 'attended' } },
			{ group: 'update', body: null }
		]);
		// Ticking and unticking is no change
		v['update.channel'] = 'beta';
		expect(changedGroups(v, loaded)).toEqual(['connection']);
	});

	test('saving "off" where there was no rule is a change (task 5: "Nothing has changed")', () => {
		const loaded = valuesFromResolved(resolved());
		const v = { ...loaded, 'features.allow_audio': false };
		expect(writesFor(v, loaded)).toEqual([{ group: 'features', body: { allow_audio: false } }]);
	});

	test('undo writes the previous group bodies back, DELETE for a group that had no rule', () => {
		const before = valuesFromResolved(resolved({ connection: { mode: 'unattended', wallpaper: 'show' } }));
		expect(undoWrites(before, ['connection', 'features'])).toEqual([
			{ group: 'connection', body: { mode: 'unattended', wallpaper: 'show' } },
			{ group: 'features', body: null }
		]);
	});

	test('wrong numbers and wrong list entries are named per field, only where a rule is set', () => {
		const v = valuesFromResolved(resolved());
		expect(fieldProblems(v)).toEqual([]);
		v['connection.max_session_duration_minutes'] = 1441;
		v['connection.idle_lock_timeout_minutes'] = 1.5;
		v['security.password_min_length'] = 5;
		v['network.ip_allowlist'] = ['10.0.0.0/8', 'not-a-cidr'];
		v['network.allowed_relay_servers'] = ['relay one.example.com'];
		expect(fieldProblems(v)).toEqual([
			{ field: 'connection.max_session_duration_minutes', entry: '' },
			{ field: 'connection.idle_lock_timeout_minutes', entry: '' },
			{ field: 'security.password_min_length', entry: '' },
			{ field: 'network.allowed_relay_servers', entry: 'relay one.example.com' },
			{ field: 'network.ip_allowlist', entry: 'not-a-cidr' }
		]);
		v['connection.max_session_duration_minutes'] = 1440;
		v['connection.idle_lock_timeout_minutes'] = null;
		expect(fieldProblems(v).map((p) => p.field)).not.toContain('connection.max_session_duration_minutes');
		expect(fieldProblems(v).map((p) => p.field)).not.toContain('connection.idle_lock_timeout_minutes');
	});
});

describe('group states and the change log', () => {
	test('groups set counts what the organization stored', () => {
		expect(setCount(resolved({ connection: { mode: 'x' }, update: { channel: 'beta' } }))).toBe(2);
		expect(setCount(null)).toBe(0);
	});

	test('the group of a change comes from its details, then the older fields', () => {
		const base = {
			timestamp: '',
			created_at: '',
			action: '',
			actor: '',
			user: '',
			target: '',
			section: '',
			category: '',
			detail: '',
			description: ''
		};
		expect(auditSection({ ...base, details: { category: 'network' } })).toBe('network');
		expect(auditSection({ ...base, details: null, section: 'update' })).toBe('update');
		expect(auditSection({ ...base, details: null })).toBe('');
	});
});

describe('list entries (BUGS L395)', () => {
	test('IP ranges: an address or a CIDR range, IPv4 or IPv6', () => {
		for (const ok of ['192.168.1.0/24', '10.0.0.5', '0.0.0.0/0', '2001:db8::/32', '::1'])
			expect(isAddressRange(ok), ok).toBe(true);
		for (const bad of ['not-a-cidr', '999.1.1.1/77', '10.0.0.0/33', '10.0.0', '2001:db8::/129', '1.2.3.4/'])
			expect(isAddressRange(bad), bad).toBe(false);
	});

	test('relay servers: a host name or an address, with a port or without', () => {
		for (const ok of [
			'relay1.example.com:21117',
			'relay2.example.com',
			'10.0.0.1',
			'10.0.0.1:21117',
			'[2001:db8::1]:21117'
		])
			expect(isRelayAddress(ok), ok).toBe(true);
		for (const bad of [
			'relay one.example.com',
			'relay.example.com:99999',
			'relay.example.com:',
			'https://relay.example.com',
			'-x'
		])
			expect(isRelayAddress(bad), bad).toBe(false);
	});
});

describe('which app applies which setting (neodesk-client#28, #39)', () => {
	const FEATURES = [
		'allow_audio',
		'allow_clipboard',
		'allow_file_transfer',
		'allow_printing',
		'allow_recording'
	];

	/** The answer as this server gives it: NeoDesk Desktop and NeoDesk Companion each apply some settings */
	function applying(): ResolvedPolicies {
		const r = resolved();
		r.features = {
			...r.features!,
			device_app_applies: true,
			desktop_app_applies: FEATURES,
			receiver_applies: FEATURES,
			headless_applies: ['allow_file_transfer']
		};
		r.network = {
			...r.network!,
			applied_by: 'server_and_device',
			timing: 'server_minute_and_device_next_check',
			desktop_app_applies: ['ip_allowlist', 'ip_blocklist'],
			receiver_applies: ['ip_allowlist', 'ip_blocklist'],
			server_applies: ['allowed_relay_servers', 'block_direct_p2p']
		};
		r.connection = { ...r.connection!, desktop_app_applies: ['mode'], receiver_applies: ['mode'] };
		r.security = {
			...r.security!,
			desktop_app_applies: ['allowed_operators', 'share_idle_time'],
			receiver_applies: ['allow_shell_signed_out', 'allow_uninstall', 'allowed_operators', 'share_idle_time'],
			headless_applies: ['allow_shell', 'auto_update_headless', 'shell_login']
		};
		return r;
	}

	test('settings split by app, in page order; the server applies the routes of the network group, the apps its IP ranges', () => {
		const r = applying();
		expect(whoApplies('connection', r)).toEqual({
			both: ['connection.mode'],
			desktop: [],
			companion: [],
			headless: [],
			none: [
				'connection.max_session_duration_minutes',
				'connection.idle_lock_timeout_minutes',
				'connection.wallpaper'
			],
			server: []
		});
		expect(whoApplies('security', r)).toEqual({
			both: ['security.allowed_operators', 'security.share_idle_time'],
			desktop: [],
			companion: ['security.allow_uninstall', 'security.allow_shell_signed_out'],
			headless: ['security.allow_shell', 'security.shell_login', 'security.auto_update_headless'],
			none: [
				'security.require_2fa',
				'security.password_min_length',
				'security.password_require_special',
				'security.password_max_age_days'
			],
			server: []
		});
		expect(whoApplies('features', r)?.both).toEqual([
			'features.allow_file_transfer',
			'features.allow_clipboard',
			'features.allow_audio',
			'features.allow_recording',
			'features.allow_printing'
		]);
		expect(whoApplies('features', r)?.none).toEqual([]);
		expect(whoApplies('features', r)?.headless).toEqual(['features.allow_file_transfer']);
		expect(whoApplies('network', r)).toEqual({
			both: ['network.ip_allowlist', 'network.ip_blocklist'],
			desktop: [],
			companion: [],
			headless: [],
			none: [],
			server: ['network.block_direct_p2p', 'network.allowed_relay_servers']
		});
		expect(whoApplies('connection', null)).toBeNull();
	});

	test('a server from before server_applies: a network group the server applies has no app notice', () => {
		expect(whoApplies('network', resolved())).toBeNull();
	});

	test('a server that only says device_app_applies: the desktop app applies the whole group', () => {
		const r = resolved();
		r.update = { ...r.update!, device_app_applies: true };
		expect(whoApplies('update', r)).toEqual({
			both: [],
			desktop: ['update.auto_update', 'update.channel'],
			companion: [],
			headless: [],
			none: [],
			server: []
		});
	});

	test('in words: both apps, one app, then the rest; the desktop app only when enrolled on HTTPS', () => {
		const r = applying();
		expect(appliesWords(whoApplies('security', r)!)).toBe(
			"NeoDesk Desktop and NeoDesk Companion apply policies.allowed_operators, NeoDesk Desktop only when it's enrolled and the console is on HTTPS. " +
				'NeoDesk Desktop and NeoDesk Companion apply policies.share_idle_time. ' +
				'Only NeoDesk Companion applies policies.allow_uninstall and policies.allow_shell_signed_out. ' +
				'NeoDesk on servers without a desktop applies policies.allow_shell, policies.shell_login, and policies.auto_update_headless. ' +
				"The other settings here aren't applied by any app yet."
		);
		expect(appliesWords(whoApplies('features', resolved())!)).toBe(
			'Neither NeoDesk Desktop nor NeoDesk Companion applies this group yet. It is saved and handed to devices that ask.'
		);
		expect(appliesWords(whoApplies('features', r)!)).toBe(
			'NeoDesk Desktop and NeoDesk Companion apply policies.allow_file_transfer, policies.allow_clipboard, policies.allow_audio, policies.allow_recording, and policies.allow_printing, ' +
				"NeoDesk Desktop only when it's enrolled and the console is on HTTPS. " +
				'NeoDesk on servers without a desktop applies policies.allow_file_transfer.'
		);
		expect(appliesWords(whoApplies('network', r)!)).toBe(
			"NeoDesk Desktop and NeoDesk Companion apply policies.ip_allowlist and policies.ip_blocklist, NeoDesk Desktop only when it's enrolled and the console is on HTTPS."
		);
		// The update settings come with the heartbeat: no enrollment or HTTPS needed (#498)
		expect(
			appliesWords({ both: [], desktop: ['update.auto_update', 'update.channel'], companion: [], none: [] })
		).toBe('Only NeoDesk Desktop applies policies.auto_update and policies.update_channel.');
		expect(
			appliesWords({ both: ['update.auto_update'], desktop: ['update.channel'], companion: [], none: [] })
		).toBe(
			'NeoDesk Desktop and NeoDesk Companion apply policies.auto_update. Only NeoDesk Desktop applies policies.update_channel.'
		);
	});

	test('which apps apply a group: from which version for the settings they were late to; RustDesk apps none', () => {
		const r = applying();
		const stock =
			"RustDesk apps from rustdesk.com don't read the policy, so a computer running one isn't held to these settings.";
		expect(clientWords(whoApplies('connection', r)!)).toBe(stock);
		expect(clientWords(whoApplies('features', r)!)).toBe(
			'NeoDesk Desktop applies policies.allow_file_transfer, policies.allow_clipboard, policies.allow_audio, policies.allow_recording, and policies.allow_printing from version 1.6.0-rc.2 on, NeoDesk Companion from version 0.0.15 on. Older versions ignore them. ' +
				stock
		);
		expect(clientWords(whoApplies('network', r)!)).toBe(
			'NeoDesk Desktop applies policies.ip_allowlist from version 1.6.0-rc.2 on, NeoDesk Companion from version 0.0.15 on. Older versions ignore them. ' +
				'NeoDesk Desktop applies policies.ip_blocklist from version 1.7.1 on, NeoDesk Companion from version 1.7.1 on. Older versions ignore them. ' +
				stock
		);
		expect(clientWords(whoApplies('update', r)!)).toBe('');
	});
});
