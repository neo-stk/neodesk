// @vitest-environment node
/**
 * Custom roles in every role list: their label instead of the stored
 * name, after the built-in roles, given by super admins and by global
 * admins who hold every permission of the role; the built-in lists stay
 * as they were when the server has no custom roles.
 */
import { afterEach, describe, expect, test } from 'vitest';
import { session } from '../../../src/lib/state/session.svelte.ts';
import {
	assignableRoles,
	roleChoices,
	roleDescription,
	roleLabel,
	roleOrder,
	ROLE_ORDER,
	roleTitle
} from '../../../src/lib/people/users.ts';
import { roleOptions } from '#lib/settings/pickers.ts';
import { passkeyRoles, PASSKEY_ROLES } from '../../../src/lib/settings/signin-roles.ts';
import {
	customRoleFallback,
	customRoles,
	setCustomRoles
} from '../../../src/lib/state/custom-roles.svelte.ts';

const texts: Record<string, string> = {
	'users.role_operator': 'Remote operator',
	'users.role_desc_operator': 'Connects to devices.'
};
const t = (key: string) => texts[key] ?? key;

const HELPDESK = {
	name: 'custom_helpdesk',
	custom: true,
	label: 'Service desk',
	description: 'First line support',
	permissions: ['device.view', 'device.connect']
};
const AUDITOR = { name: 'custom_auditor', custom: true, label: 'Auditor', permissions: ['audit.view'] };

afterEach(() => {
	customRoles.list = [];
	customRoles.loaded = false;
});

describe('the custom role list', () => {
	test('takes only the custom roles of the server list, in its order', () => {
		setCustomRoles([{ name: 'operator', permissions: ['device.view'] }, HELPDESK, AUDITOR]);
		expect(customRoles.list.map((r) => r.name)).toEqual(['custom_helpdesk', 'custom_auditor']);
		expect(customRoles.loaded).toBe(true);
		expect(customRoles.list[1]?.description).toBe('');
	});
});

describe('roleLabel', () => {
	test('a custom role reads as its label', () => {
		// Unknown yet: its word
		expect(roleLabel('custom_helpdesk', t)).toBe('Helpdesk');
		setCustomRoles([HELPDESK]);
		expect(roleLabel('custom_helpdesk', t)).toBe('Service desk');
		expect(roleTitle('custom_helpdesk', t)).toBe('Service desk');
	});

	test('a custom role the console can not list reads as its word; other names stay as they are', () => {
		expect(roleLabel('custom_help_desk', t)).toBe('Help desk');
		expect(customRoleFallback('custom_x')).toBe('X');
		expect(roleLabel('operator', t)).toBe('Remote operator');
		expect(roleLabel('wizard', t)).toBe('wizard');
	});

	test('a role sentence: the custom role description, the built-in sentence, nothing for an unknown role', () => {
		setCustomRoles([HELPDESK]);
		expect(roleDescription('custom_helpdesk', t)).toBe('First line support');
		expect(roleDescription('operator', t)).toBe('Connects to devices.');
		expect(roleDescription('wizard', t)).toBe('');
	});
});

describe('who may give a custom role', () => {
	test('without custom roles the lists are the built-in ones', () => {
		expect(roleOrder()).toEqual([...ROLE_ORDER]);
		expect(assignableRoles('super_admin')).toEqual([...ROLE_ORDER]);
		expect(assignableRoles('global_admin', [], [])).toEqual(['viewer', 'guest_issuer', 'operator', 'pro']);
	});

	test('super admins give every custom role, after the built-in roles', () => {
		setCustomRoles([HELPDESK, AUDITOR]);
		expect(assignableRoles('super_admin')).toEqual([...ROLE_ORDER, 'custom_helpdesk', 'custom_auditor']);
		expect(assignableRoles('admin')).toEqual(assignableRoles('super_admin'));
	});

	test('global admins give a custom role only when they hold every permission it has', () => {
		setCustomRoles([HELPDESK, AUDITOR]);
		const held = ['device.view', 'device.connect', 'user.view'];
		expect(assignableRoles('global_admin', customRoles.list, held)).toEqual([
			'viewer',
			'guest_issuer',
			'operator',
			'pro',
			'custom_helpdesk'
		]);
	});

	test('nobody else gives a custom role', () => {
		setCustomRoles([HELPDESK]);
		for (const r of ['server_admin', 'operator', 'custom_helpdesk', '', null])
			expect(assignableRoles(r, customRoles.list, ['device.view', 'device.connect'])).toEqual([]);
	});

	test('the user sheet offers custom roles, and keeps an unknown custom role visible and locked', () => {
		setCustomRoles([HELPDESK]);
		const choices = roleChoices('super_admin', { role: 'custom_gone', auth_provider: 'local' });
		expect(choices.map((c) => c.role).slice(-2)).toEqual(['custom_helpdesk', 'custom_gone']);
		expect(choices.find((c) => c.role === 'custom_helpdesk')?.disabled).toBe(false);
		expect(choices.find((c) => c.role === 'custom_gone')?.disabled).toBe(true);
	});
});

describe('pickers', () => {
	test('a custom role option has its label and its description as the hint', () => {
		const options = roleOptions([{ name: 'operator' }, HELPDESK], t);
		expect(options).toEqual([
			{ value: 'operator', label: 'Remote operator', hint: 'Connects to devices.' },
			{ value: 'custom_helpdesk', label: 'Service desk', hint: 'First line support' }
		]);
	});

	test('the passkey rule offers the custom roles and keeps a stored one it can not list', () => {
		expect(passkeyRoles([], [])).toEqual(PASSKEY_ROLES);
		expect(passkeyRoles(['viewer', 'custom_gone'], ['custom_helpdesk'])).toEqual([
			...PASSKEY_ROLES,
			'custom_helpdesk',
			'custom_gone'
		]);
		setCustomRoles([HELPDESK]);
		expect(passkeyRoles()).toEqual([...PASSKEY_ROLES, 'custom_helpdesk']);
	});
});

describe('the account own custom role', () => {
	afterEach(() => {
		session.user = null;
	});

	test('reads as the label the bootstrap sent when the roles can not be listed', () => {
		setCustomRoles([]);
		session.user = {
			id: 7,
			username: 'hd',
			role: 'custom_helpdesk',
			role_label: 'Helpdesk team',
			preferred_language: null,
			avatar_version: null
		};
		expect(customRoleFallback('custom_helpdesk')).toBe('Helpdesk team');
		expect(roleLabel('custom_helpdesk', (k) => k)).toBe('Helpdesk team');
		// Another custom role still reads as its word
		expect(customRoleFallback('custom_night_shift')).toBe('Night shift');
	});
});
