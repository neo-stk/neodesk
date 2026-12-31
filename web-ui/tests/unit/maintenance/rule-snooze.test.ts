// @vitest-environment node
import { describe, expect, test } from 'vitest';
import type { AlertRule, Snooze } from '../../../src/lib/api/automation.ts';
import {
	deviceMutes,
	longOffRules,
	snoozeAnswer,
	snoozeQuestion,
	snoozeStatus
} from '../../../src/lib/maintenance/rule-snooze.ts';

const t = (key: string, values?: Record<string, string | number>) =>
	values ? `${key} ${JSON.stringify(values)}` : key;
const at = (ms: number) => `@${ms}`;

describe('status of a paused or muted rule', () => {
	test('paused names the end and who paused it', () => {
		expect(snoozeStatus({ pause_ends_at: 5000, paused_by: 'linus', muted_devices: null }, t, at)).toEqual({
			paused: 'maintenance.rule_paused_until_by {"time":"@5000","name":"linus"}',
			muted: null
		});
		expect(snoozeStatus({ pause_ends_at: 5000, paused_by: '', muted_devices: null }, t, at).paused).toBe(
			'maintenance.rule_paused_until {"time":"@5000"}'
		);
	});
	test('a pause of the brake has no end and names the connections it is for', () => {
		const rule = { pause_ends_at: null, paused_by: 'brake', muted_devices: null };
		expect(snoozeStatus(rule, t, at).paused).toBe('network.status_paused');
		expect(snoozeStatus({ ...rule, paused_for: ['Fernhill', 'Acme'] }, t, at).paused).toBe(
			'network.status_paused: Fernhill, Acme'
		);
	});
	test('muted counts the devices, one and many apart', () => {
		expect(snoozeStatus({ pause_ends_at: null, paused_by: '', muted_devices: 1 }, t, at)).toEqual({
			paused: null,
			muted: 'maintenance.rule_muted_one {"count":1}'
		});
		expect(snoozeStatus({ pause_ends_at: null, paused_by: '', muted_devices: 3 }, t, at).muted).toBe(
			'maintenance.rule_muted_many {"count":3}'
		);
	});
	test('a rule neither paused nor muted says nothing', () => {
		expect(snoozeStatus({ pause_ends_at: null, paused_by: '', muted_devices: null }, t, at)).toEqual({
			paused: null,
			muted: null
		});
	});
});

describe('the questions', () => {
	test('turning a rule off offers the four pauses and "Turn off for good"', () => {
		const q = snoozeQuestion('turn_off', t, { rule: 'CPU' });
		expect(q.choices.map((c) => c.value)).toEqual(['1h', '4h', 'tomorrow', 'custom']);
		expect(q.choices.map((c) => c.title)).toEqual([
			'maintenance.rule_snooze_1h',
			'maintenance.rule_snooze_4h',
			'maintenance.rule_snooze_tomorrow',
			'maintenance.rule_snooze_custom'
		]);
		expect(q.title).toBe('maintenance.rule_turn_off_title');
		expect(q.offLabel).toBe('maintenance.rule_turn_off_for_good');
		expect(q.confirmLabel).toBe('maintenance.rule_pause_confirm');
	});
	test('pausing and muting have no way to turn the rule off', () => {
		expect(snoozeQuestion('pause', t, { rule: 'CPU' }).offLabel).toBeNull();
		const mute = snoozeQuestion('mute', t, { rule: 'CPU', device: '123' });
		expect(mute.offLabel).toBeNull();
		expect(mute.confirmLabel).toBe('maintenance.rule_mute_confirm');
		expect(mute.message).toBe('maintenance.rule_mute_message {"name":"CPU","device":"123"}');
	});
	test('an answer is an end in the future, none for a date in the past', () => {
		const now = new Date(2026, 10, 30, 10, 0);
		expect(snoozeAnswer('4h', now)).toEqual({
			ends_at: new Date(now.getTime() + 4 * 3600_000).toISOString()
		});
		expect(snoozeAnswer('custom', now, '2026-11-29T10:00')).toBeNull();
	});
});

describe('lists on the rules tab', () => {
	const rule = (id: string, name: string, extra: Partial<AlertRule>) => ({ id, name, ...extra }) as AlertRule;
	test('the rules off more than 30 days, by name; paused or recently off ones not', () => {
		const now = new Date('2026-11-30T12:00:00Z');
		const rules = [
			rule('1', 'Zeta', { enabled: false, updated_at: '2026-09-01T08:00:00.000Z' }),
			rule('2', 'Alpha', { enabled: false, updated_at: '2026-10-01T08:00:00.000Z' }),
			rule('3', 'Paused', { enabled: false, updated_at: '2026-10-01T08:00:00.000Z', pause_ends_at: 1 }),
			rule('4', 'Recent', { enabled: false, updated_at: '2026-11-28T08:00:00.000Z' }),
			rule('5', 'On', { enabled: true, updated_at: '2026-01-01T08:00:00.000Z' })
		];
		expect(longOffRules(rules, now).map((r) => r.name)).toEqual(['Alpha', 'Zeta']);
	});
	test('the mutes are the snoozes with a device', () => {
		const list = [
			{ id: 'a', device_id: '' },
			{ id: 'b', device_id: '123' }
		] as Snooze[];
		expect(deviceMutes(list).map((s) => s.id)).toEqual(['b']);
	});
});
