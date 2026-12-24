// @vitest-environment node
import * as v from 'valibot';
import { describe, expect, test } from 'vitest';
import { WakeRoute, wakeRouteText } from '../../../src/lib/util/wake-route.ts';

/** tf that answers the key with its parameters, so a test sees which sentence was picked */
const tf = (key: string, _fallback: string, params?: Record<string, string | number>) =>
	`${key} node=${params?.node} site=${params?.site} mac=${params?.mac} broadcast=${params?.broadcast}`;

/** tf that fills the English fallback in */
const english = (_key: string, fallback: string, params?: Record<string, string | number>) =>
	fallback.replace(/\{(\w+)\}/g, (_, name: string) => String(params?.[name] ?? ''));

const branch = { site: { id: 's1', name: 'Branch' }, node: { id: 'n1', name: 'branch-1' } };

describe('the route of a wake-on-LAN packet', () => {
	test('a packet the relay node sent names the node and the site', () => {
		const got = wakeRouteText({ via: 'node', ...branch }, english);
		expect(got.tone).toBe('ok');
		expect(got.text).toBe(
			'The relay node branch-1 at the site Branch sent the wake-up packet into its network.'
		);
	});

	test('a node that is too old is named with the word update, as a warning', () => {
		const got = wakeRouteText({ via: 'server', reason: 'node_outdated', ...branch }, english);
		expect(got.tone).toBe('warning');
		expect(got.text).toContain('The relay node branch-1 at the site Branch needs an update');
		expect(got.text).toContain('only reaches computers in the server');
	});

	test.each([
		['node_offline', 'wake.node_offline', 'warning'],
		['node_failed', 'wake.node_failed', 'warning'],
		['no_node', 'wake.no_node', 'warning'],
		['no_site', 'wake.no_site', 'ok']
	])(
		'reason %s is its own sentence, and says the packet stays in the network of the server',
		(reason, key, tone) => {
			const got = wakeRouteText({ via: 'server', reason, ...branch }, tf);
			expect(got.tone).toBe(tone);
			expect(got.text).toBe(
				`${key} node=branch-1 site=Branch mac= broadcast= wake.server_only node=undefined site=undefined mac=undefined broadcast=undefined`
			);
		}
	);

	test('an address no device has names the address and where the server sent it', () => {
		const got = wakeRouteText({ via: 'server', reason: 'no_device' }, english, {
			mac: 'AA:BB',
			broadcast: '10.0.0.255'
		});
		expect(got.tone).toBe('ok');
		expect(got.text).toBe(
			'The server sent a wake-up packet to AA:BB through 10.0.0.255. No computer at a site has this address.'
		);
	});

	test('an answer without a route still gets a sentence', () => {
		const route = v.parse(WakeRoute, { status: 'sent', mac: 'AA' });
		expect(wakeRouteText(route, english).text).toBe('Magic packet sent');
	});

	test('a node without a name shows its id', () => {
		const got = wakeRouteText({ via: 'node', site: { id: 's1' }, node: { id: 'n1' } }, english);
		expect(got.text).toContain('relay node n1 at the site s1');
	});
});
