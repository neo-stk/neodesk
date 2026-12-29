// @vitest-environment node
/**
 * Notification channels as recipients without a DOM: the mail addresses
 * as the server checks them (mail.PlainAddressList), channel ids kept as
 * text, the picker's list with gone channels, the events patch of the
 * help request and chat settings, and the rules list's summary.
 */
import { describe, expect, test } from 'vitest';
import type { ChannelName, ChannelTarget } from '../../../src/lib/api/channels.ts';
import {
	checkAddresses,
	eventPatches,
	isPlainAddress,
	joinIds,
	parseAddresses,
	pickerEntries,
	recipientSummary,
	sameIds,
	serviceName,
	splitIds,
	subscribed
} from '../../../src/lib/channels/model.ts';

describe('mail addresses', () => {
	test('plain addresses pass as the server takes them', () => {
		for (const ok of [
			'a@b.de',
			'ops.team+alerts@mail.example.com',
			"o'neil@x.io",
			'a@b',
			'x@xn--bcher-kva.de'
		])
			expect(isPlainAddress(ok), ok).toBe(true);
	});

	test('display names, spaces, double dots, IP-like and hex domains are refused', () => {
		for (const bad of [
			'Ops <ops@x.de>',
			'a b@x.de',
			'a..b@x.de',
			'.a@x.de',
			'@x.de',
			'a@',
			'a@x..de',
			'a@-x.de',
			'a@x-.de',
			'a@1.2.3.4',
			'a@x.0x10',
			'a@x.0x',
			'a@x_y.de',
			'ä@x.de',
			'a@bücher.de',
			'a"b@x.de',
			`${'l'.repeat(65)}@x.de`,
			`a@${'d'.repeat(64)}.de`
		])
			expect(isPlainAddress(bad), bad).toBe(false);
	});

	test('commas and line breaks separate; blanks and repeats are left out', () => {
		expect(parseAddresses(' a@x.de,\n\nb@y.de ,\r\nA@X.DE, \t,c@z.de\t')).toEqual([
			'a@x.de',
			'b@y.de',
			'c@z.de'
		]);
		expect(parseAddresses('')).toEqual([]);
	});

	test('the stored text is the addresses joined with ", "; the first bad one is named', () => {
		expect(checkAddresses('a@x.de\nb@y.de')).toEqual({ ok: true, value: 'a@x.de, b@y.de' });
		expect(checkAddresses('  ')).toEqual({ ok: true, value: '' });
		expect(checkAddresses('a@x.de, nope, b@y')).toEqual({ ok: false, address: 'nope' });
		// A semicolon is no separator: the whole entry is named
		expect(checkAddresses('a@x.de; b@y.de')).toEqual({ ok: false, address: 'a@x.de; b@y.de' });
	});
});

describe('channel ids', () => {
	test('a step stores the ids joined with commas, without blanks or repeats', () => {
		expect(joinIds(['t1', ' t2 ', '', 't1'])).toBe('t1,t2');
		expect(joinIds([])).toBe('');
		expect(splitIds(' t1, ,t2,t1 ')).toEqual(['t1', 't2']);
		expect(splitIds(undefined)).toEqual([]);
	});

	test('picks compare as sets', () => {
		expect(sameIds(['a', 'b'], ['b', 'a'])).toBe(true);
		expect(sameIds(['a'], ['a', 'b'])).toBe(false);
		expect(sameIds([], [])).toBe(true);
	});

	test('service names are not translated', () => {
		expect(serviceName('teams')).toBe('Microsoft Teams');
		expect(serviceName('ntfy')).toBe('ntfy');
		expect(serviceName('other')).toBe('other');
	});

	test('a picked id no channel has any more is listed after the channels as deleted', () => {
		const channels: ChannelName[] = [
			{ id: 'a', name: 'Ops', kind: 'slack', enabled: true },
			{ id: 'b', name: 'Pager', kind: 'ntfy', enabled: false, scope_name: 'Acme' }
		];
		expect(pickerEntries(channels, ['b', 'gone', 'theirs'], ['theirs'])).toEqual([
			{ id: 'a', name: 'Ops', kind: 'slack', enabled: true, limitedTo: '', deleted: false, outside: false },
			{
				id: 'b',
				name: 'Pager',
				kind: 'ntfy',
				enabled: false,
				limitedTo: 'Acme',
				deleted: false,
				outside: false
			},
			{ id: 'gone', name: '', kind: '', enabled: false, limitedTo: '', deleted: true, outside: false },
			{ id: 'theirs', name: '', kind: '', enabled: false, limitedTo: '', deleted: false, outside: true }
		]);
	});
});

describe('subscriptions', () => {
	const targets: ChannelTarget[] = [
		{ id: 'a', name: 'Ops', kind: 'slack', enabled: true, events: ['alert.raised', 'chat.waiting'] },
		{ id: 'b', name: 'Desk', kind: 'teams', enabled: true, events: ['help_request.opened'] },
		{ id: 'c', name: 'Phone', kind: 'ntfy', enabled: true, events: [] }
	];

	test('ticked are the channels whose events contain the type', () => {
		expect(subscribed(targets, 'chat.waiting')).toEqual(['a']);
		expect(subscribed(targets, 'help_request.opened')).toEqual(['b']);
	});

	test('only channels whose tick changed are patched, adding or removing just that type', () => {
		expect(eventPatches(targets, 'chat.waiting', ['c'])).toEqual([
			{ id: 'a', events: ['alert.raised'] },
			{ id: 'c', events: ['chat.waiting'] }
		]);
		expect(eventPatches(targets, 'help_request.opened', ['b'])).toEqual([]);
		expect(eventPatches(targets, 'help_request.opened', [])).toEqual([{ id: 'b', events: [] }]);
	});
});

describe('rules list', () => {
	const words = { addresses: (n: number) => `${n} addr`, deleted: 'Deleted channel', outside: 'Theirs' };
	const channels: ChannelName[] = [{ id: 'a', name: 'Ops', kind: 'slack', enabled: true }];

	test('addresses counted, channels by name and service, gone ones as deleted', () => {
		expect(recipientSummary('a@x.de, b@y.de', ['a', 'z'], channels, words)).toBe(
			'2 addr, Ops (Slack), Deleted channel'
		);
		expect(recipientSummary('', [], channels, words)).toBe('');
		expect(recipientSummary('', ['a'], channels, words)).toBe('Ops (Slack)');
	});
});
