// @vitest-environment node
/**
 * Devices › Add computers (/devices/add): which tabs an account gets and
 * which one ?tab= opens.
 */
import { describe, expect, test } from 'vitest';
import { ADD_TABS, addTabs, pickAddTab } from '../../../src/lib/devices-area/add-computers.ts';

const can = (list: string[]) => (p: string) => list.includes(p);

describe('the tabs of Add devices', () => {
	test('in their order: quick setup (invites + silent install), tokens & codes, companion, servers, manual setup', () => {
		expect([...ADD_TABS]).toEqual(['invites', 'tokens', 'companion', 'server', 'manual']);
	});

	test('each tab asks the combined permission of what it holds', () => {
		const all = addTabs({ can: () => true, role: 'super_admin' });
		expect(all).toEqual(['invites', 'tokens', 'companion', 'server', 'manual']);
		// An operator who approves joins gets Quick setup, Tokens & codes (pairing), Servers and Manual setup
		expect(addTabs({ can: can(['enrollment.approve']), role: 'operator' })).toEqual([
			'invites',
			'tokens',
			'server',
			'manual'
		]);
		expect(addTabs({ can: can(['enrollment.manage']), role: 'admin' })).toEqual([
			'invites',
			'tokens',
			'companion',
			'manual'
		]);
		//enrollment.manage on a non-admin gets Quick setup (silent install), Tokens & codes and Manual setup
		expect(addTabs({ can: can(['enrollment.manage']), role: 'operator' })).toEqual([
			'invites',
			'tokens',
			'manual'
		]);
		// Manual setup is for the accounts that let computers join; the
		// default technician, viewer and guest issuer get no tab
		expect(addTabs({ can: can([]), role: 'viewer' })).toEqual([]);
		expect(
			addTabs({ can: can(['device.view', 'device.connect', 'guest.create']), role: 'operator' })
		).toEqual([]);
		expect(addTabs({ can: can(['device.view', 'guest.create']), role: 'guest_issuer' })).toEqual([]);
	});

	test('?tab= opens a tab the account has; anything else opens the first one', () => {
		const tabs = addTabs({ can: can(['enrollment.approve']), role: 'operator' });
		expect(pickAddTab('pairing', tabs)).toBe('tokens');
		expect(pickAddTab('PAIRING', tabs)).toBe('tokens');
		expect(pickAddTab('tokens', tabs)).toBe('tokens');
		expect(pickAddTab(null, tabs)).toBe('invites');
		expect(pickAddTab('companion', ['manual'])).toBe('manual');
	});

	test('legacy tab ids open their merged tab', () => {
		const all = addTabs({ can: () => true, role: 'super_admin' });
		expect(pickAddTab('agents', all)).toBe('companion');
		expect(pickAddTab('Receiver', all)).toBe('invites');
		expect(pickAddTab('silent-install', all)).toBe('invites');
		expect(pickAddTab('pairing', all)).toBe('tokens');
		// Without the tab, the first one as for any other id
		expect(pickAddTab('agents', ['invites', 'manual'])).toBe('invites');
	});
});
