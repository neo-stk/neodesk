// @vitest-environment node
import { describe, expect, test } from 'vitest';
import type { AlertRule } from '../../../src/lib/api/automation.ts';
import {
	checkedWhenKey,
	commandTone,
	isAcknowledged,
	labelFor,
	ruleBody,
	ruleValues,
	runsForApps,
	severityTone,
	tabFrom,
	truncate,
	unitKey,
	urlForTab
} from '../../../src/lib/rules/automation.ts';

const rule = (over: Partial<AlertRule> = {}): AlertRule => ({
	id: '7',
	name: 'CPU high',
	description: '',
	enabled: false,
	condition_type: 'cpu_usage',
	condition_op: 'gte',
	condition_value: 90,
	severity: 'critical',
	scope_device_id: null,
	cooldown_seconds: 300,
	notify_emails: '',
	condition_field: null,
	created_by: 'admin',
	created_at: '',
	...over
});

describe('tabs in the URL', () => {
	test('unknown or missing ?tab= opens the rules', () => {
		expect(tabFrom(null)).toBe('rules');
		expect(tabFrom('nope')).toBe('rules');
		expect(tabFrom('alerts')).toBe('alerts');
		expect(tabFrom('commands')).toBe('commands');
		// Without device.connect there is no commands tab
		expect(tabFrom('commands', false)).toBe('rules');
		expect(tabFrom('alerts', false)).toBe('alerts');
	});

	test('rules drops the parameter, the others set it, other parameters stay', () => {
		const url = new URL('http://x/app/automation?tab=alerts&q=1');
		expect(urlForTab(url, 'rules').search).toBe('?q=1');
		expect(urlForTab(url, 'commands').searchParams.get('tab')).toBe('commands');
		expect(urlForTab(url, 'commands').searchParams.get('q')).toBe('1');
	});
});

describe('rule form', () => {
	test('a new rule starts enabled; an edited one keeps its state (P2)', () => {
		expect(ruleValues(null).enabled).toBe(true);
		expect(ruleValues(rule({ enabled: false })).enabled).toBe(false);
		expect(ruleValues(rule({ enabled: true })).enabled).toBe(true);
	});

	test('the body sends the enabled switch as it is', () => {
		const check = ruleBody({ ...ruleValues(null), name: 'x', condition_value: 80, enabled: false });
		expect(check.ok && check.body.enabled).toBe(false);
	});

	test('the mail addresses go as notify_emails joined with ", "; a bad one is named', () => {
		const base = { ...ruleValues(null), name: 'x', condition_value: 80 };
		const check = ruleBody({ ...base, notify_emails: 'ops@x.de\n oncall@y.de,' });
		expect(check.ok && check.body.notify_emails).toBe('ops@x.de, oncall@y.de');
		const none = ruleBody(base);
		expect(none.ok && none.body.notify_emails).toBe('');
		expect(ruleBody({ ...base, notify_emails: 'ops@x.de, Ops <a@b.de>' })).toEqual({
			ok: false,
			field: 'notify_emails',
			address: 'Ops <a@b.de>'
		});
		// An edited rule shows its stored addresses
		expect(ruleValues(rule({ notify_emails: 'a@x.de, b@y.de' })).notify_emails).toBe('a@x.de, b@y.de');
	});

	test('name and threshold are required, except the threshold of a custom rule', () => {
		expect(ruleBody({ ...ruleValues(null), name: '  ', condition_value: 1 })).toEqual({
			ok: false,
			field: 'name'
		});
		expect(ruleBody({ ...ruleValues(null), name: 'x', condition_value: null })).toEqual({
			ok: false,
			field: 'condition_value'
		});
		const custom = ruleBody({
			...ruleValues(null),
			name: 'x',
			condition_type: 'custom',
			condition_value: null
		});
		expect(custom.ok && custom.body.condition_value).toBe(0);
	});

	test('an empty device scope means all devices; text is trimmed', () => {
		const check = ruleBody({
			...ruleValues(null),
			name: ' Disk ',
			description: ' d ',
			condition_value: 0,
			scope_device_id: '  '
		});
		expect(check.ok && check.body).toMatchObject({
			name: 'Disk',
			description: 'd',
			condition_value: 0,
			scope_device_id: null
		});
	});
});

describe('display', () => {
	test('severities and command states map to the five tones', () => {
		expect(severityTone('critical')).toBe('danger');
		expect(severityTone('high')).toBe('danger');
		expect(severityTone('warning')).toBe('warning');
		expect(severityTone('info')).toBe('neutral');
		expect(commandTone('failed')).toBe('danger');
		expect(commandTone('completed')).toBe('good');
		expect(commandTone('pending')).toBe('waiting');
		expect(commandTone('cancelled')).toBe('neutral');
	});

	test('the threshold unit follows what the rule watches', () => {
		expect(unitKey('cpu_usage')).toBe('automation.unit_percent');
		expect(unitKey('offline_duration')).toBe('automation.unit_seconds');
		expect(unitKey('custom')).toBeNull();
	});

	test('unknown values show as they are', () => {
		const t = (k: string) => (k === 'automation.op_gt' ? 'Greater than' : k);
		expect(labelFor(t, 'op', 'gt')).toBe('Greater than');
		expect(labelFor(t, 'op', 'between')).toBe('between');
	});

	test('an alert is acknowledged by the flag or the time', () => {
		expect(isAcknowledged({ acknowledged: false, acknowledged_at: '' })).toBe(false);
		expect(isAcknowledged({ acknowledged: true, acknowledged_at: '' })).toBe(true);
		expect(isAcknowledged({ acknowledged: false, acknowledged_at: '2026-11-09 10:00:00' })).toBe(true);
	});

	test('long payloads are cut for the table', () => {
		expect(truncate('a'.repeat(41))).toBe('a'.repeat(40) + '…');
		expect(truncate('short')).toBe('short');
	});
});

describe('date field rules', () => {
	const base = {
		...ruleValues(null),
		name: 'Warranty',
		condition_type: 'date_field_within',
		condition_value: 30
	};

	test('need a date field and a whole number of days from 0 to 3650', () => {
		expect(ruleBody({ ...base, condition_field: '' })).toEqual({ ok: false, field: 'condition_field' });
		for (const days of [-1, 1.5, 3651, null])
			expect(ruleBody({ ...base, condition_field: 'warranty_end', condition_value: days })).toEqual({
				ok: false,
				field: 'condition_value'
			});
		for (const days of [0, 3650])
			expect(ruleBody({ ...base, condition_field: 'k', condition_value: days }).ok).toBe(true);
	});

	test('send the key and compare with lte, whatever the comparison field held', () => {
		const check = ruleBody({ ...base, condition_field: 'warranty_end', condition_op: 'gt' });
		expect(check.ok && check.body.condition_field).toBe('warranty_end');
		expect(check.ok && check.body.condition_op).toBe('lte');
		expect(check.ok && check.body.condition_value).toBe(30);
	});

	test('other rules send no key, an edited date rule shows its key', () => {
		const cpu = ruleBody({
			...ruleValues(null),
			name: 'x',
			condition_value: 80,
			condition_field: 'warranty_end'
		});
		expect(cpu.ok && 'condition_field' in cpu.body).toBe(false);
		const edited = ruleValues(rule({ condition_type: 'date_field_within', condition_field: 'lease_end' }));
		expect(edited.condition_field).toBe('lease_end');
		expect(ruleValues(rule()).condition_field).toBe('');
	});

	test('count in days and are checked once a day', () => {
		expect(unitKey('date_field_within')).toBe('customfields.alert_days_unit');
		expect(checkedWhenKey('date_field_within')?.key).toBe('customfields.alert_checked');
	});
});

describe('rules on idle time', () => {
	const idle = { ...ruleValues(null), name: 'Idle', condition_type: 'idle_duration' };

	test('take "greater than" and ten minutes or more', () => {
		expect(ruleBody({ ...idle, condition_value: 600 }).ok).toBe(true);
		for (const v of [
			{ condition_value: 599 },
			{ condition_value: 7200, condition_op: 'lt' },
			{ condition_value: 600, condition_op: 'gte' }
		])
			expect(ruleBody({ ...idle, ...v })).toEqual({ ok: false, field: 'condition_value' });
	});

	test('one stored with another condition keeps it while the rest changes', () => {
		const v = { ...idle, condition_op: 'lt', condition_value: 120 };
		const stored = { ...v, description: '' };
		expect(runsForApps(v)).toBe(false);
		expect(ruleBody({ ...v, name: 'Renamed' }, stored).ok).toBe(true);
		expect(ruleBody({ ...v, condition_value: 60 }, stored).ok).toBe(false);
	});
});
