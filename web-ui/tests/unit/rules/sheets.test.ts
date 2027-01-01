/**
 * The rule sheet (Alerts and automation) and the policy sheet (Data loss
 * prevention): what they show for a choice, what they refuse, and the body
 * they send.
 */
import { cleanup, render, screen } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import RuleSheet from '../../../src/routes/(console)/automation/RuleSheet.svelte';
import PolicySheet from '../../../src/routes/(console)/dataguard/PolicySheet.svelte';
import type { AlertRule } from '../../../src/lib/api/automation.ts';
import type { DlpPolicy } from '../../../src/lib/api/dataguard.ts';
import { dismissAll } from '#lib/ui/toasts.svelte.ts';

interface Call {
	method: string;
	path: string;
	body: unknown;
}
let calls: Call[] = [];
/** Answers to GET requests by path; anything else answers { success: true } */
let answers: Record<string, unknown> = {};

beforeEach(() => {
	calls = [];
	answers = {};
	vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
		const url = new URL(input, location.origin);
		const method = init.method ?? 'GET';
		const body = typeof init.body === 'string' ? (JSON.parse(init.body) as unknown) : undefined;
		calls.push({ method, path: url.pathname, body });
		const data = (method === 'GET' && answers[url.pathname]) || { success: true };
		return {
			ok: true,
			status: 200,
			redirected: false,
			url: url.href,
			headers: new Headers({ 'content-type': 'application/json' }),
			json: async () => data,
			text: async () => JSON.stringify(data)
		} as unknown as Response;
	});
});

afterEach(() => {
	cleanup();
	dismissAll();
	vi.unstubAllGlobals();
});

const writes = () => calls.filter((c) => c.method !== 'GET');

describe('rule sheet', () => {
	test('custom rules hide comparison and threshold and need no threshold', async () => {
		const user = userEvent.setup();
		const onsaved = vi.fn();
		render(RuleSheet, { rule: null, onclose: () => {}, onsaved });
		const threshold = screen.getByLabelText('automation.condition_value');
		expect(threshold).toBeVisible();
		await user.selectOptions(screen.getByLabelText('automation.condition_type'), 'custom');
		expect(threshold).not.toBeVisible();
		await user.type(screen.getByLabelText('automation.rule_name'), 'Manual');
		await user.click(screen.getByRole('button', { name: 'automation.create_rule' }));
		await vi.waitFor(() => expect(onsaved).toHaveBeenCalled());
		expect(writes()).toEqual([
			{
				method: 'POST',
				path: '/api/automation/rules',
				body: expect.objectContaining({
					name: 'Manual',
					condition_type: 'custom',
					condition_value: 0,
					enabled: true
				})
			}
		]);
	});

	test('a threshold is required for measured rules; nothing is sent without it', async () => {
		const user = userEvent.setup();
		render(RuleSheet, { rule: null, onclose: () => {}, onsaved: () => {} });
		await user.type(screen.getByLabelText('automation.rule_name'), 'CPU');
		await user.click(screen.getByRole('button', { name: 'automation.create_rule' }));
		expect(screen.getByLabelText('automation.condition_value')).toHaveAttribute('aria-invalid', 'true');
		expect(writes()).toEqual([]);
	});

	test('the condition says when the server checks it', async () => {
		const user = userEvent.setup();
		render(RuleSheet, { rule: null, onclose: () => {}, onsaved: () => {} });
		const condition = screen.getByLabelText('automation.condition_type');
		expect(condition).toHaveAccessibleDescription('Checked with each usage report from a device.');
		await user.selectOptions(condition, 'offline_duration');
		expect(condition).toHaveAccessibleDescription(
			"Checked once a minute. A paused computer doesn't count as offline: it is on and only takes no connections."
		);
		await user.selectOptions(condition, 'custom');
		expect(condition).toHaveAccessibleDescription(/raises no alerts by itself/);
	});

	test('all devices by default: the device ID field shows only for one device, and is then needed', async () => {
		const user = userEvent.setup();
		const onsaved = vi.fn();
		render(RuleSheet, { rule: null, onclose: () => {}, onsaved });
		screen.getByRole('radiogroup', { name: 'automation.scope_device' });
		expect(screen.getByRole('radio', { name: 'automation.scope_all' })).toBeChecked();
		const id = screen.getByLabelText('Device ID');
		expect(id).not.toBeVisible();
		await user.click(screen.getByRole('radio', { name: 'One device' }));
		expect(id).toBeVisible();
		await user.type(screen.getByLabelText('automation.rule_name'), 'CPU');
		await user.type(screen.getByLabelText('automation.condition_value'), '90');
		await user.click(screen.getByRole('button', { name: 'automation.create_rule' }));
		expect(id).toHaveAttribute('aria-invalid', 'true');
		expect(writes()).toEqual([]);
		await user.type(id, '900100001');
		await user.click(screen.getByRole('button', { name: 'automation.create_rule' }));
		await vi.waitFor(() => expect(onsaved).toHaveBeenCalled());
		expect(writes()[0]?.body).toMatchObject({ scope_device_id: '900100001' });
	});

	test('a date field rule picks a date field the account sees and sends its key, the days and lte', async () => {
		answers['/api/device-fields'] = {
			success: true,
			data: {
				sees_restricted: false,
				fields: [
					{ id: 1, org_id: '', key: 'warranty_end', label: 'Warranty end', type: 'date', restricted: false },
					{ id: 2, org_id: '', key: 'customer', label: 'Customer', type: 'text', restricted: false },
					{ id: 3, org_id: '', key: 'lease_end', label: 'Lease end', type: 'date', restricted: true }
				]
			}
		};
		const user = userEvent.setup();
		const onsaved = vi.fn();
		render(RuleSheet, { rule: null, onclose: () => {}, onsaved });
		const condition = screen.getByLabelText('automation.condition_type');
		expect(screen.getByText('automation.rule_effect')).toBeTruthy();
		await user.selectOptions(condition, 'date_field_within');
		expect(condition).toHaveAccessibleDescription(/Checked once a day/);
		// A date rule is checked on save and once a day, not on the next value (#635)
		expect(screen.getByText('automation.rule_effect_date')).toBeTruthy();
		expect(screen.queryByText('automation.rule_effect')).toBeNull();
		expect(screen.queryByLabelText('automation.condition_op')).toBeNull();
		const field = screen.getByLabelText('Date field');
		await vi.waitFor(() => expect(field).toBeEnabled());
		// Date fields only, and no restricted field the account can't read
		const options = [...field.querySelectorAll('option')].map((o) => o.value);
		expect(options).toEqual(['', 'warranty_end']);
		await user.type(screen.getByLabelText('automation.rule_name'), 'Warranty');
		await user.type(screen.getByLabelText('Days ahead'), '30');
		await user.click(screen.getByRole('button', { name: 'automation.create_rule' }));
		expect(field).toHaveAttribute('aria-invalid', 'true');
		expect(writes()).toEqual([]);
		await user.selectOptions(field, 'warranty_end');
		await user.click(screen.getByRole('button', { name: 'automation.create_rule' }));
		await vi.waitFor(() => expect(onsaved).toHaveBeenCalled());
		expect(writes()[0]).toMatchObject({
			method: 'POST',
			path: '/api/automation/rules',
			body: {
				condition_type: 'date_field_within',
				condition_field: 'warranty_end',
				condition_value: 30,
				condition_op: 'lte'
			}
		});
	});

	test('editing a disabled rule keeps it disabled and sends PATCH', async () => {
		const user = userEvent.setup();
		const rule: AlertRule = {
			id: '7',
			name: 'Offline',
			description: '',
			enabled: false,
			condition_type: 'offline_duration',
			condition_op: 'gte',
			condition_value: 3600,
			severity: 'warning',
			scope_device_id: '900100001',
			cooldown_seconds: 300,
			notify_emails: '',
			condition_field: null,
			created_by: '',
			created_at: ''
		};
		const onsaved = vi.fn();
		render(RuleSheet, { rule, onclose: () => {}, onsaved });
		expect(screen.getByLabelText('automation.enabled')).not.toBeChecked();
		await user.click(screen.getByRole('button', { name: 'actions.save' }));
		await vi.waitFor(() => expect(onsaved).toHaveBeenCalled());
		expect(writes()[0]).toMatchObject({
			method: 'PATCH',
			path: '/api/automation/rules/7',
			body: { enabled: false, condition_value: 3600, scope_device_id: '900100001' }
		});
	});
});

describe('data loss prevention policy sheet', () => {
	const policy: DlpPolicy = {
		id: '32',
		name: 'Spreadsheets',
		description: '',
		policy_type: 'file_type',
		type: '',
		action: 'log',
		scope: '',
		enabled: true,
		show_file_names: false,
		rules: [{ key: 'file_ext', value: '.xlsx' }]
	};

	test('advanced options are open when the policy has rules', () => {
		render(PolicySheet, { policy, onclose: () => {}, onsaved: () => {}, ondeleted: () => {} });
		expect(screen.getByLabelText('dataguard.rules')).toBeVisible();
	});

	test('rules that are not a JSON list are refused, the section opens, nothing is sent', async () => {
		const user = userEvent.setup();
		render(PolicySheet, { policy: null, onclose: () => {}, onsaved: () => {}, ondeleted: () => {} });
		await user.type(screen.getByLabelText('dataguard.policy_name'), 'x');
		const details = document.querySelector('details');
		expect(details?.open).toBe(false);
		details!.open = true;
		await user.type(screen.getByLabelText('dataguard.rules'), '{{"a":1}');
		await user.click(screen.getByRole('button', { name: 'dataguard.create_policy' }));
		expect(screen.getByLabelText('dataguard.rules')).toHaveAttribute('aria-invalid', 'true');
		expect(writes()).toEqual([]);
	});

	test('all devices by default; only these devices shows a list of device IDs saved as the scope', async () => {
		const user = userEvent.setup();
		const onsaved = vi.fn();
		render(PolicySheet, { policy: null, onclose: () => {}, onsaved, ondeleted: () => {} });
		expect(screen.getByRole('radio', { name: 'dataguard.scope_all' })).toBeChecked();
		const add = screen.getByRole('button', { name: 'Add a device', hidden: true });
		expect(add).not.toBeVisible();
		await user.type(screen.getByLabelText('dataguard.policy_name'), 'USB');
		await user.click(screen.getByRole('radio', { name: 'Only these devices' }));
		expect(add).toBeVisible();
		// An empty list is refused: "only these devices" with none would cover nothing
		await user.click(screen.getByRole('button', { name: 'dataguard.create_policy' }));
		expect(screen.getByText('Add a device ID, or choose All devices.')).toBeVisible();
		expect(writes()).toEqual([]);
		await user.click(add);
		await user.type(screen.getByRole('textbox', { name: 'Device 1' }), '900100001');
		await user.click(add);
		await user.type(screen.getByRole('textbox', { name: 'Device 2' }), '900100002');
		await user.click(screen.getByRole('button', { name: 'dataguard.create_policy' }));
		await vi.waitFor(() => expect(onsaved).toHaveBeenCalled());
		expect(writes()[0]?.body).toMatchObject({ scope: '900100001,900100002' });
	});

	test('a stored scope opens as its list of devices, and All devices saves none', async () => {
		const user = userEvent.setup();
		const onsaved = vi.fn();
		render(PolicySheet, {
			policy: { ...policy, scope: '900100001, 900100002' },
			onclose: () => {},
			onsaved,
			ondeleted: () => {}
		});
		expect(screen.getByRole('radio', { name: 'Only these devices' })).toBeChecked();
		expect(screen.getByRole('textbox', { name: 'Device 2' })).toHaveValue('900100002');
		await user.click(screen.getByRole('radio', { name: 'dataguard.scope_all' }));
		await user.click(screen.getByRole('button', { name: 'dataguard.save_policy' }));
		await vi.waitFor(() => expect(onsaved).toHaveBeenCalled());
		expect(writes()[0]?.body).toMatchObject({ scope: null });
	});

	test('a stored policy with Allow needs Block or Log only before it saves', async () => {
		const user = userEvent.setup();
		const onsaved = vi.fn();
		render(PolicySheet, {
			policy: { ...policy, action: 'allow' },
			onclose: () => {},
			onsaved,
			ondeleted: () => {}
		});
		expect(screen.queryByLabelText(/dataguard\.action_allow/)).toBeNull();
		await user.click(screen.getByRole('button', { name: 'dataguard.save_policy' }));
		// beside the choices, and in the footer, as the choices may be out of view
		expect(screen.getAllByText('dataguard.action_required')).toHaveLength(2);
		expect(writes()).toEqual([]);
		await user.click(screen.getByLabelText(/dataguard\.action_log/));
		await user.click(screen.getByRole('button', { name: 'dataguard.save_policy' }));
		await vi.waitFor(() => expect(onsaved).toHaveBeenCalled());
		expect(writes()[0]?.body).toMatchObject({ action: 'log' });
	});

	test('saving sends the chosen action and the parsed rules', async () => {
		const user = userEvent.setup();
		const onsaved = vi.fn();
		render(PolicySheet, { policy, onclose: () => {}, onsaved, ondeleted: () => {} });
		await user.click(screen.getByLabelText(/dataguard\.action_block/));
		await user.click(screen.getByRole('button', { name: 'dataguard.save_policy' }));
		await vi.waitFor(() => expect(onsaved).toHaveBeenCalled());
		expect(writes()[0]).toMatchObject({
			method: 'PATCH',
			path: '/api/dataguard/policies/32',
			body: { action: 'block', rules: [{ key: 'file_ext', value: '.xlsx' }], policy_type: 'file_type' }
		});
	});
});
