// @vitest-environment node
/**
 * The Permissions page logic for a custom role: it has no defaults, so its
 * draft holds what it has, a switch sets the value itself, the batch gives
 * (true) or takes away (false), and the count line has no "changed from
 * the default". Also the words for what still uses a role and for the
 * server's refusals.
 */
import { describe, expect, test } from 'vitest';
import {
	batchBody,
	countLineKey,
	customDraftValues,
	liveEffective,
	roleDraftValues,
	roleErrorText,
	roleUsesList,
	switchValue
} from '../../../src/lib/people/permissions.ts';

/** A reader who writes 1234 as 1.234 */
const german = (n: number) => n.toLocaleString('de-DE');

const ALL = ['device.view', 'device.connect', 'user.create', 'user.delete'];
const FIXED = { 'user.create': 'assigns_no_role', 'user.delete': 'assigns_no_role' };
const custom = {
	name: 'custom_helpdesk',
	custom: true,
	is_super_admin: false,
	permissions: ['device.view'],
	fixed: FIXED
};
const operator = {
	name: 'operator',
	custom: false,
	is_super_admin: false,
	permissions: ['device.view'],
	fixed: {}
};

const texts: Record<string, string> = {
	'permissions.uses_accounts_one': '1 account',
	'permissions.uses_accounts': '{count} accounts',
	'permissions.uses_keys_one': '1 API key',
	'permissions.uses_keys': '{count} API keys',
	'permissions.uses_ldap': 'the LDAP settings',
	'permissions.uses_passkeys': 'the passkey sign-in settings',
	'permissions.err_label_taken': 'Another role has this name.',
	'permissions.err_role_limit': 'A server can have at most {count} custom roles.',
	'permissions.err_not_held': "You can't give a role a permission you don't have: {name}.",
	'permissions.perm_device_connect': 'Connect to devices',
	'permissions.save_failed': 'Could not save.'
};
const t = (key: string, params?: Record<string, string | number>) => {
	let text = texts[key] ?? key;
	for (const [k, v] of Object.entries(params ?? {})) text = text.replace(`{${k}}`, String(v));
	return text;
};

describe('the draft of a custom role', () => {
	test('holds true for what the role has and false for the rest, never null', () => {
		const values = customDraftValues(ALL, new Set(['device.view', 'user.create']), FIXED);
		expect(values).toEqual({
			'device.view': true,
			'device.connect': false,
			// Fixed for a custom role: off
			'user.create': false,
			'user.delete': false
		});
	});

	test('a built-in role keeps its overrides as the draft', () => {
		const overrides = [
			{ role: 'operator', permission: 'device.connect', granted: true },
			{ role: 'custom_helpdesk', permission: 'device.view', granted: true }
		];
		expect(roleDraftValues(operator, ALL, overrides, new Set(['device.view']))).toEqual({
			'device.view': null,
			'device.connect': true,
			'user.create': null,
			'user.delete': null
		});
		expect(roleDraftValues(custom, ALL, overrides, new Set(['device.view']))['device.view']).toBe(true);
	});

	test('what the role has with the unsaved changes is what the draft says', () => {
		const loaded = customDraftValues(ALL, new Set(['device.view']), FIXED);
		const values = { ...loaded, 'device.view': false, 'device.connect': true };
		// The server still says device.view; the draft took it away
		const live = liveEffective(custom, new Set(['device.view']), loaded, values, ALL);
		expect([...live]).toEqual(['device.connect']);
	});

	test('a switch sets the value itself; for a built-in role it goes back to the default', () => {
		expect(switchValue(custom, 'device.view', false, true)).toBe(false);
		expect(switchValue(custom, 'device.connect', true, false)).toBe(true);
		// Operator has device.view by default: turning it on again is the default, not an override
		expect(switchValue(operator, 'device.view', true, false)).toBe(null);
	});

	test('the batch gives and takes away, with no null', () => {
		expect(
			batchBody([
				{ field: 'device.view', toValue: false },
				{ field: 'device.connect', toValue: true }
			])
		).toEqual([
			{ permission: 'device.view', granted: false },
			{ permission: 'device.connect', granted: true }
		]);
	});

	test('the count line of a custom role says nothing about defaults', () => {
		expect(countLineKey(custom)).toBe('permissions.role_summary_custom');
		expect(countLineKey(operator)).toBe('permissions.role_summary');
	});
});

describe('what still uses a role', () => {
	test('counts and the parts of Settings in words', () => {
		expect(
			roleUsesList({ accounts: 3, api_keys: 1, settings: ['ldap', 'passkeys'], in_use: true }, t, String)
		).toEqual(['3 accounts', '1 API key', 'the LDAP settings', 'the passkey sign-in settings']);
		expect(roleUsesList({ accounts: 1, api_keys: 0, settings: [], in_use: true }, t, String)).toEqual([
			'1 account'
		]);
		// A part the console has no words for is named as the server does
		expect(roleUsesList({ accounts: 0, api_keys: 0, settings: ['radius'], in_use: true }, t, String)).toEqual(
			['radius']
		);
		// The counts go through the reader's number format
		expect(roleUsesList({ accounts: 1234, api_keys: 0, settings: [], in_use: true }, t, german)).toEqual([
			'1.234 accounts'
		]);
	});
});

describe('the server refusals', () => {
	test('in the console language, with the permission named', () => {
		expect(
			roleErrorText({ code: 'role_label_taken', message: 'Another role has this name' }, t, String)
		).toBe('Another role has this name.');
		expect(roleErrorText({ code: 'role_limit', message: 'x' }, t, String)).toBe(
			'A server can have at most 50 custom roles.'
		);
		expect(roleErrorText({ code: 'role_limit', message: 'x' }, t, (n) => `<${n}>`)).toBe(
			'A server can have at most <50> custom roles.'
		);
		expect(
			roleErrorText(
				{
					code: 'permission_not_held',
					message: "You can't give a role a permission you don't have: device.connect"
				},
				t,
				String
			)
		).toBe("You can't give a role a permission you don't have: Connect to devices.");
		// Other refusals keep the server's text
		expect(roleErrorText({ code: null, message: 'A built-in role has this name' }, t, String)).toBe(
			'A built-in role has this name'
		);
		expect(roleErrorText({}, t, String)).toBe('Could not save.');
	});
});
