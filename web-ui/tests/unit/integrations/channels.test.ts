// @vitest-environment node
/**
 * Settings › Integrations › Notification channels without a DOM
 * (lib/integrations/channels.ts): what each service asks for, the checks,
 * the body the sheet sends with masked secrets, the quick picks of events
 * and the server's refusals.
 */
import { describe, expect, test } from 'vitest';
import { MASK, type Target } from '../../../src/lib/api/integrations.ts';
import {
	CHANNEL_KINDS,
	channelBody,
	channelProblems,
	channelValues,
	eventsShort,
	fieldsOf,
	priorities,
	quickPickEvents,
	quickPickOn,
	refusedChannelField,
	serviceName,
	toggleQuickPick,
	withKind,
	type ChannelValues
} from '../../../src/lib/integrations/channels.ts';

const ALL = [
	'alert.raised',
	'alert.acknowledged',
	'device.online',
	'device.offline',
	'help_request.opened',
	'help_request.closed',
	'ticket.created',
	'ticket.changed',
	'ticket.commented',
	'ticket.closed',
	'chat.waiting',
	'workflow.alert',
	'workflow.message'
];

function channel(over: Partial<Target> = {}): Target {
	return {
		id: 'int_9',
		kind: 'slack',
		name: 'Ops',
		url: '',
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

const fresh = (over: Partial<ChannelValues>): ChannelValues => ({ ...channelValues(null, ALL), ...over });

describe('the services', () => {
	test('each asks only for what it needs', () => {
		const keys = Object.fromEntries(
			CHANNEL_KINDS.map((k) => [k, fieldsOf(k).map((f) => `${f.where}.${f.key}${f.required ? '!' : ''}`)])
		);
		expect(keys).toEqual({
			slack: ['secrets.webhook_url!'],
			teams: ['secrets.webhook_url!'],
			discord: ['secrets.webhook_url!'],
			ntfy: ['settings.server', 'settings.topic!', 'settings.priority', 'secrets.token'],
			gotify: ['settings.server!', 'settings.priority', 'secrets.token!'],
			pushover: ['secrets.user_key!', 'secrets.app_token!', 'settings.priority']
		});
	});

	test('the priorities run over each service range', () => {
		const prio = (k: (typeof CHANNEL_KINDS)[number]) =>
			priorities(fieldsOf(k).find((f) => f.key === 'priority')!);
		expect(prio('ntfy')).toEqual([1, 2, 3, 4, 5]);
		expect(prio('gotify')).toEqual([0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10]);
		expect(prio('pushover')).toEqual([-2, -1, 0, 1]);
	});

	test('names are the services own', () => {
		expect(serviceName('teams')).toBe('Microsoft Teams');
		expect(serviceName('ntfy')).toBe('ntfy');
		expect(serviceName('webhook')).toBe('webhook');
	});
});

describe('a new channel', () => {
	test('starts with alerts, help requests and chat, of the events the server lists', () => {
		expect(channelValues(null, ALL).events).toEqual(['alert.raised', 'help_request.opened', 'chat.waiting']);
		expect(channelValues(null, ['alert.raised', 'device.offline']).events).toEqual(['alert.raised']);
	});

	test('picking a service sets its default priority', () => {
		expect(withKind(fresh({}), 'ntfy').priority).toBe('3');
		expect(withKind(fresh({}), 'gotify').priority).toBe('5');
		expect(withKind(fresh({}), 'pushover').priority).toBe('0');
		expect(withKind(fresh({ priority: '4' }), 'slack').priority).toBe('');
	});

	test('needs a service, a name and each required field, but no events', () => {
		expect(channelProblems(fresh({ events: [] }))).toEqual({
			kind: 'kind_missing',
			name: 'name_missing'
		});
		expect(channelProblems(fresh({ kind: 'slack', name: 'Ops' }))).toEqual({ webhook_url: 'value_missing' });
		expect(channelProblems(withKind(fresh({ name: 'Phone' }), 'pushover'))).toEqual({
			user_key: 'value_missing',
			app_token: 'value_missing'
		});
		expect(channelProblems(withKind(fresh({ name: 'G' }), 'gotify'))).toEqual({
			server: 'value_missing',
			token: 'value_missing'
		});
		// ntfy needs only the topic; its server and token are optional
		expect(channelProblems(withKind(fresh({ name: 'N' }), 'ntfy'))).toEqual({ topic: 'value_missing' });
	});

	test('addresses, topics and priorities are checked', () => {
		expect(
			channelProblems(fresh({ kind: 'discord', name: 'D', webhook_url: 'discord.com/api/webhooks/1' }))
		).toEqual({ webhook_url: 'url_invalid' });
		expect(
			channelProblems(withKind(fresh({ name: 'N', server: 'ntfy.example', topic: 'has space' }), 'ntfy'))
		).toEqual({ server: 'url_invalid', topic: 'topic_invalid' });
		expect(
			channelProblems({ ...withKind(fresh({ name: 'N', topic: 'neodesk-alerts' }), 'ntfy'), priority: '6' })
		).toEqual({
			priority: 'priority_invalid'
		});
		expect(channelProblems(withKind(fresh({ name: 'N', topic: 'neodesk_alerts-1' }), 'ntfy'))).toEqual({});
	});

	test('is sent with its kind, the service fields in settings and secrets, nothing else', () => {
		const v = withKind(
			fresh({
				name: ' Phones ',
				topic: ' neodesk-alerts ',
				server: '',
				token: 'tk_secret',
				webhook_url: 'https://left.over/from-slack',
				language: 'de',
				time_zone: 'Europe/Berlin'
			}),
			'ntfy'
		);
		expect(channelBody({ ...v, priority: '4' }, true)).toEqual({
			kind: 'ntfy',
			name: 'Phones',
			events: ['alert.raised', 'help_request.opened', 'chat.waiting'],
			scope_type: '',
			scope_id: '',
			settings: {
				language: 'de',
				time_zone: 'Europe/Berlin',
				server: '',
				topic: 'neodesk-alerts',
				priority: 4
			},
			secrets: { token: 'tk_secret' },
			enabled: true
		});
	});

	test('a slack channel sends its webhook URL as a secret, no url field', () => {
		const body = channelBody(
			fresh({ kind: 'slack', name: 'Ops', webhook_url: ' https://hooks.slack.com/services/T/B/x ' }),
			true
		);
		expect(body.secrets).toEqual({ webhook_url: 'https://hooks.slack.com/services/T/B/x' });
		expect(body).not.toHaveProperty('url');
		expect(body).not.toHaveProperty('headers');
		expect(body.settings).toEqual({ language: '', time_zone: '' });
	});
});

describe('a stored channel', () => {
	const stored = channel({
		kind: 'pushover',
		events: ['alert.raised', 'device.offline'],
		secrets: { user_key: MASK, app_token: MASK },
		settings: { priority: 1, language: 'fr', time_zone: 'Europe/Paris' },
		scope_type: 'organization',
		scope_id: 'org_2'
	});

	test('fills the sheet with its masked secrets and settings', () => {
		const v = channelValues(stored, ALL);
		expect(v).toMatchObject({
			kind: 'pushover',
			user_key: MASK,
			app_token: MASK,
			priority: '1',
			language: 'fr',
			time_zone: 'Europe/Paris',
			scope_type: 'organization',
			scope_id: 'org_2'
		});
		// Its events stay as stored, not the defaults of a new one
		expect(v.events).toEqual(['alert.raised', 'device.offline']);
	});

	test('masked secrets pass the checks and go back as the mask, which keeps them', () => {
		const v = channelValues(stored, ALL);
		expect(channelProblems(v)).toEqual({});
		const body = channelBody(v, false);
		expect(body.secrets).toEqual({ user_key: MASK, app_token: MASK });
		expect(body).not.toHaveProperty('kind');
	});

	test('a new secret replaces the stored one, an emptied optional one removes it', () => {
		const ntfy = channel({
			kind: 'ntfy',
			secrets: { token: MASK },
			settings: { topic: 'alerts', priority: 2 }
		});
		const v = channelValues(ntfy, ALL);
		expect(v.priority).toBe('2');
		expect(channelBody({ ...v, token: '' }, false).secrets).toEqual({ token: '' });
		expect(channelBody({ ...v, token: 'tk_new' }, false).secrets).toEqual({ token: 'tk_new' });
		// An emptied required secret is refused before it is sent
		expect(channelProblems({ ...channelValues(stored, ALL), user_key: '' })).toEqual({
			user_key: 'value_missing'
		});
	});

	test('a secret the server does not name is empty, and a mask is never sent for a new channel', () => {
		const v = channelValues(channel({ kind: 'ntfy', settings: { topic: 'alerts' } }), ALL);
		expect(v.token).toBe('');
		expect(v.priority).toBe('3');
		expect(channelBody({ ...v, token: MASK }, true).secrets).toEqual({ token: '' });
	});
});

describe('quick picks', () => {
	test('tick a group in one click and untick it in the next', () => {
		const on = toggleQuickPick('tickets', ['alert.raised'], ALL);
		expect(on).toEqual([
			'alert.raised',
			'ticket.created',
			'ticket.changed',
			'ticket.commented',
			'ticket.closed'
		]);
		expect(quickPickOn('tickets', on, ALL)).toBe(true);
		expect(toggleQuickPick('tickets', on, ALL)).toEqual(['alert.raised']);
	});

	test('a partly ticked group gets the rest', () => {
		expect(quickPickOn('help', ['help_request.opened'], ALL)).toBe(false);
		expect(toggleQuickPick('help', ['help_request.opened'], ALL)).toEqual([
			'help_request.opened',
			'chat.waiting'
		]);
	});

	test('pick what they name', () => {
		expect(quickPickEvents('alerts', ALL)).toEqual(['alert.raised', 'alert.acknowledged']);
		expect(quickPickEvents('offline', ALL)).toEqual(['device.offline']);
		expect(quickPickEvents('offline', ['alert.raised'])).toEqual([]);
		expect(quickPickOn('offline', [], ['alert.raised'])).toBe(false);
	});

	test('keep an event the server no longer lists', () => {
		expect(toggleQuickPick('offline', ['old.event'], ALL)).toEqual(['device.offline', 'old.event']);
	});
});

describe('the list', () => {
	test('names two events and counts the rest', () => {
		const label = (e: string) => e.toUpperCase();
		const more = (n: number) => `and ${n} more`;
		expect(eventsShort(['a', 'b', 'c', 'd'], label, more)).toBe('A, B and 2 more');
		expect(eventsShort(['a', 'b'], label, more)).toBe('A, B');
		expect(eventsShort(['a'], label, more)).toBe('A');
	});
});

describe('refusals of the server', () => {
	test('land on the field of the setting or secret they name', () => {
		expect(refusedChannelField('invalid_secrets.webhook_url')).toBe('webhook_url');
		expect(refusedChannelField('invalid_settings.topic')).toBe('topic');
		expect(refusedChannelField('invalid_settings.priority')).toBe('priority');
		expect(refusedChannelField('invalid_settings.time_zone')).toBe('time_zone');
		expect(refusedChannelField('invalid_settings.language')).toBe('language');
		expect(refusedChannelField('invalid_scope_type')).toBe('scope_id');
		expect(refusedChannelField('invalid_events')).toBe('events');
		expect(refusedChannelField('invalid_settings.unknown')).toBeNull();
		expect(refusedChannelField('invalid_url')).toBeNull();
		expect(refusedChannelField('not_found')).toBeNull();
	});
});
