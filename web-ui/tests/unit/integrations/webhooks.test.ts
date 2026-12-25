// @vitest-environment node
/**
 * Settings › Integrations › Webhooks without a DOM (lib/integrations/webhooks.ts):
 * the state of a target, the event groups, the custom header rows with
 * masked values, the sheet's checks and body, and the server's refusals.
 */
import { describe, expect, test } from 'vitest';
import { MASK, type Target } from '../../../src/lib/api/integrations.ts';
import {
	durationText,
	groupEvents,
	groupState,
	headerProblem,
	headerRows,
	headersBody,
	isHttpUrl,
	keepsStored,
	mayRedeliver,
	prettyJson,
	refusedField,
	setGroup,
	switchedOff,
	targetState,
	toggleEvent,
	urlHost,
	webhookBody,
	webhookProblems,
	webhookValues
} from '../../../src/lib/integrations/webhooks.ts';

const ALL = ['alert.raised', 'alert.acknowledged', 'device.online', 'device.offline', 'ticket.created'];

function target(over: Partial<Target> = {}): Target {
	return {
		id: 'int_1',
		kind: 'webhook',
		name: 'Hook',
		url: 'https://hooks.example.com:8443/neodesk',
		events: ['alert.raised'],
		scope_type: '',
		scope_id: '',
		headers: {},
		secret: '',
		secrets: {},
		settings: {},
		enabled: true,
		disabled_reason: '',
		notice: '',
		failures: 0,
		failing_since: null,
		last_success_at: null,
		last_failure_at: null,
		created_by: 'admin',
		created_at: null,
		updated_at: null,
		...over
	} as Target;
}

describe('the state of a target', () => {
	test('on, off by a person, or switched off by the server for failures or 410 Gone', () => {
		expect(targetState({ enabled: true, notice: 'failures', disabled_reason: '' })).toBe('on');
		expect(targetState({ enabled: false, notice: '', disabled_reason: '' })).toBe('off');
		expect(targetState({ enabled: false, notice: 'failures', disabled_reason: '' })).toBe('failures');
		expect(targetState({ enabled: false, notice: '', disabled_reason: 'gone' })).toBe('gone');
		expect(targetState({ enabled: false, notice: '', disabled_reason: 'manual' })).toBe('off');
	});

	test('the notice lists only what the server switched off, of every kind', () => {
		const list = [
			target({ id: 'a', enabled: false, notice: 'gone' }),
			target({ id: 'b', enabled: false }),
			target({ id: 'c', kind: 'slack', enabled: false, disabled_reason: 'failures' }),
			target({ id: 'd' })
		];
		expect(switchedOff(list).map((t) => t.id)).toEqual(['a', 'c']);
	});

	test('the host of an address, or the address when it is none', () => {
		expect(urlHost('https://hooks.example.com:8443/x?y=1')).toBe('hooks.example.com:8443');
		expect(urlHost('not a url')).toBe('not a url');
	});
});

describe('events', () => {
	test('group by the part before the dot in the server order', () => {
		expect(groupEvents(ALL)).toEqual([
			{ id: 'alert', events: ['alert.raised', 'alert.acknowledged'] },
			{ id: 'device', events: ['device.online', 'device.offline'] },
			{ id: 'ticket', events: ['ticket.created'] }
		]);
	});

	test('a group box ticks and unticks all of it and keeps the server order', () => {
		const [alerts, devices] = groupEvents(ALL);
		expect(setGroup(['ticket.created'], devices!, true, ALL)).toEqual([
			'device.online',
			'device.offline',
			'ticket.created'
		]);
		expect(setGroup(['alert.raised', 'device.online'], alerts!, false, ALL)).toEqual(['device.online']);
		expect(groupState(['alert.raised'], alerts!)).toBe('some');
		expect(groupState(['alert.raised', 'alert.acknowledged'], alerts!)).toBe('all');
		expect(groupState([], alerts!)).toBe('none');
	});

	test('an event the server no longer lists stays ticked until it is unticked', () => {
		expect(toggleEvent(['old.event'], 'alert.raised', true, ALL)).toEqual(['alert.raised', 'old.event']);
	});
});

describe('custom headers', () => {
	test('stored headers come back masked and keep their value while the name stays', () => {
		const rows = headerRows({ 'X-Token': MASK, Authorization: MASK });
		expect(rows.map((r) => r.name)).toEqual(['Authorization', 'X-Token']);
		expect(keepsStored(rows[0]!)).toBe(true);
		expect(keepsStored({ ...rows[0]!, name: 'authorization ' })).toBe(true);
		expect(keepsStored({ ...rows[0]!, name: 'X-Other' })).toBe(false);
		expect(headersBody(rows)).toEqual({ Authorization: MASK, 'X-Token': MASK });
	});

	test('a renamed header needs a value of its own', () => {
		const rows = [{ name: 'X-Renamed', value: MASK, stored: 'X-Token' }];
		expect(headerProblem(rows)).toEqual({ index: 0, problem: 'header_value_missing' });
	});

	test('names, reserved headers, duplicates and line breaks are refused', () => {
		expect(headerProblem([{ name: 'Bad Name', value: 'x', stored: '' }])?.problem).toBe(
			'header_name_invalid'
		);
		expect(headerProblem([{ name: 'Content-Type', value: 'x', stored: '' }])?.problem).toBe(
			'header_reserved'
		);
		expect(headerProblem([{ name: 'X-NeoDesk-Event', value: 'x', stored: '' }])?.problem).toBe(
			'header_reserved'
		);
		expect(
			headerProblem([
				{ name: 'X-A', value: '1', stored: '' },
				{ name: 'x-a', value: '2', stored: '' }
			])
		).toEqual({ index: 1, problem: 'header_duplicate' });
		expect(headerProblem([{ name: 'X-A', value: 'a\r\nb', stored: '' }])?.problem).toBe(
			'header_value_invalid'
		);
		expect(headerProblem([{ name: '', value: '', stored: '' }])).toBeNull();
		expect(headersBody([{ name: '', value: '', stored: '' }])).toEqual({});
	});

	test('at most 20 headers', () => {
		const rows = Array.from({ length: 21 }, (_, i) => ({ name: `X-${i}`, value: 'v', stored: '' }));
		expect(headerProblem(rows)).toEqual({ index: 20, problem: 'too_many' });
		expect(headerProblem(rows.slice(0, 20))).toBeNull();
	});
});

describe('the webhook sheet', () => {
	test('checks name, address, events and scope before sending', () => {
		const v = webhookValues(null);
		expect(webhookProblems(v)).toEqual({
			name: 'name_missing',
			url: 'url_missing',
			events: 'events_missing'
		});
		expect(
			webhookProblems({
				...v,
				name: 'x'.repeat(81),
				url: 'ftp://example.com',
				events: ['alert.raised'],
				scope_type: 'organization'
			})
		).toEqual({ name: 'name_long', url: 'url_invalid', scope_id: 'scope_missing' });
		expect(isHttpUrl('http://10.0.0.5:8080/hook')).toBe(true);
		expect(isHttpUrl('https://')).toBe(false);
	});

	test('stored header values are needed again for another server, not for another path', () => {
		const stored = 'https://hooks.example.com/in';
		const v = webhookValues(target({ url: stored, headers: { Authorization: MASK } }));
		for (const url of ['https://hooks.example.com/out', ' https://HOOKS.example.com:443/in '])
			expect(webhookProblems({ ...v, url }, stored)).toEqual({});
		for (const url of ['https://other.example.com/in', 'http://hooks.example.com/in'])
			expect(webhookProblems({ ...v, url }, stored)).toEqual({ headers: 'header_value_missing' });
		const typed = [{ name: 'Authorization', value: 'Bearer u', stored: 'Authorization' }];
		expect(webhookProblems({ ...v, url: 'https://other.example.com/in', headers: typed }, stored)).toEqual(
			{}
		);
	});

	test('a new webhook is sent with its kind, a change without it', () => {
		const v = {
			...webhookValues(null),
			name: ' Hook ',
			url: ' https://h.example/x ',
			events: ['alert.raised']
		};
		expect(webhookBody(v, true)).toEqual({
			kind: 'webhook',
			name: 'Hook',
			url: 'https://h.example/x',
			events: ['alert.raised'],
			scope_type: '',
			scope_id: '',
			headers: {},
			enabled: true
		});
		expect(webhookBody(v, false)).not.toHaveProperty('kind');
	});

	test('a stored webhook fills the sheet, its header values masked', () => {
		const v = webhookValues(
			target({ scope_type: 'device_group', scope_id: '7', headers: { Authorization: MASK } })
		);
		expect(v.scope_type).toBe('device_group');
		expect(v.scope_id).toBe('7');
		expect(v.headers).toEqual([{ name: 'Authorization', value: MASK, stored: 'Authorization' }]);
		// A scope the console doesn't know is sent as all devices
		expect(webhookValues(target({ scope_type: 'site', scope_id: '3' })).scope_type).toBe('');
	});

	test('the server refusal names its field', () => {
		expect(refusedField('invalid_url')).toBe('url');
		expect(refusedField('invalid_scope_type')).toBe('scope_id');
		expect(refusedField('invalid_headers')).toBe('headers');
		expect(refusedField('invalid_secret')).toBeNull();
		expect(refusedField('forbidden')).toBeNull();
		expect(refusedField(null)).toBeNull();
	});
});

describe('the delivery log', () => {
	test('any delivery that ended can be sent again, a pending one sooner', () => {
		expect(['succeeded', 'failed', 'cancelled', 'pending'].map((status) => mayRedeliver({ status }))).toEqual(
			[true, true, true, true]
		);
		expect(mayRedeliver({ status: 'claimed' })).toBe(false);
	});

	test('durations and bodies read well', () => {
		expect(durationText(340.4)).toBe('340 ms');
		expect(durationText(1234)).toBe('1.2 sec');
		expect(prettyJson('{"a":1}')).toBe('{\n  "a": 1\n}');
		expect(prettyJson('plain text')).toBe('plain text');
		expect(prettyJson(null)).toBe('null');
	});
});

describe('file names', () => {
	test('a webhook sends them only when switched on; a save of an existing one sends the setting', () => {
		const v = {
			...webhookValues(null),
			name: 'Hook',
			url: 'https://hooks.example.com',
			events: ['session.file_transfer']
		};
		expect(webhookBody(v, true)).not.toHaveProperty('settings');
		expect(webhookBody({ ...v, fileNames: true }, true).settings).toEqual({ include_file_names: true });
		expect(webhookBody(v, false).settings).toEqual({});
	});
});
