/**
 * Quiet hours on the Automation page: the rules list says when a rule is
 * quiet, and the rule sheet saves them after the rule with PUT, removes
 * them with DELETE when switched off, and sends nothing when they are
 * unchanged.
 */
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

const pageState = vi.hoisted(() => ({ url: new URL('http://localhost/app/automation'), state: {} }));
vi.mock('$app/state', () => ({ page: pageState }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(), pushState: vi.fn(), replaceState: vi.fn() }));

import Page from '../../../src/routes/(console)/automation/+page.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';
import { dismissAll } from '#lib/ui/toasts.svelte.ts';

let calls: { method: string; path: string; body: unknown }[] = [];
const base = {
	enabled: true,
	condition_type: 'cpu_usage',
	condition_op: 'gt',
	condition_value: 90,
	severity: 'warning'
};
const RULES = [
	{ id: 1, name: 'CPU high', ...base },
	{
		id: 2,
		name: 'Disk full',
		...base,
		quiet_hours: {
			days: ['mon', 'tue', 'wed', 'thu', 'fri'],
			start_time: '22:00',
			end_time: '07:00',
			time_zone: '',
			summary: 'send',
			bypass_severity: 'critical'
		}
	}
];

beforeEach(() => {
	calls = [];
	vi.stubGlobal('fetch', async (input: string, init?: RequestInit) => {
		const url = new URL(input, location.origin);
		const method = init?.method ?? 'GET';
		calls.push({ method, path: url.pathname, body: init?.body ? JSON.parse(String(init.body)) : null });
		const data =
			url.pathname === '/api/automation/rules' ? { rules: RULES, total: RULES.length } : { success: true };
		return Response.json(data);
	});
	session.isSuperAdmin = false;
	session.permissions = ['server.config', 'device.view', 'audit.view'];
	session.user = {
		id: 1,
		username: 'demo',
		role: 'server_admin',
		preferred_language: null,
		avatar_version: null
	};
});

afterEach(() => {
	cleanup();
	dismissAll();
	vi.unstubAllGlobals();
	session.permissions = [];
	session.user = null;
});

const writes = () => calls.filter((c) => c.method !== 'GET').map((c) => ({ ...c }));

async function openSheet(index: number) {
	const edits = await screen.findAllByRole('button', { name: 'actions.edit' });
	await fireEvent.click(edits[index]!);
	return screen.findByRole('checkbox', { name: /^maintenance\.rule_quiet_on/ });
}

describe('quiet hours on the Automation page', () => {
	test('the rules list says when a rule is quiet', async () => {
		render(Page);
		// The test has no strings: the summary key stands for "Quiet Mon–Fri 22:00–07:00"
		expect(await screen.findByText('maintenance.rule_quiet_summary')).toBeVisible();
		expect(screen.getAllByText('maintenance.rule_quiet_summary')).toHaveLength(1);
	});

	test('switched on in the sheet, they are saved after the rule with PUT', async () => {
		render(Page);
		const on = await openSheet(0);
		expect(on).not.toBeChecked();
		await fireEvent.click(on);
		await fireEvent.click(screen.getByRole('checkbox', { name: 'days.sat' }));
		await fireEvent.click(screen.getByRole('button', { name: 'actions.save' }));
		await vi.waitFor(() =>
			expect(writes().map((w) => `${w.method} ${w.path}`)).toEqual([
				'PATCH /api/automation/rules/1',
				'PUT /api/automation/rules/1/quiet-hours'
			])
		);
		expect(writes()[1]!.body).toEqual({
			days: ['mon', 'tue', 'wed', 'thu', 'fri', 'sat'],
			start_time: '22:00',
			end_time: '07:00',
			time_zone: '',
			summary: 'send',
			bypass_severity: 'critical'
		});
	});

	test('switched off, they are removed with DELETE', async () => {
		render(Page);
		const on = await openSheet(1);
		expect(on).toBeChecked();
		await fireEvent.click(on);
		await fireEvent.click(screen.getByRole('button', { name: 'actions.save' }));
		await vi.waitFor(() =>
			expect(writes().map((w) => `${w.method} ${w.path}`)).toEqual([
				'PATCH /api/automation/rules/2',
				'DELETE /api/automation/rules/2/quiet-hours'
			])
		);
	});

	test('unchanged, saving the rule sends nothing for them; no day picked stops the save', async () => {
		render(Page);
		await openSheet(1);
		await fireEvent.click(screen.getByRole('button', { name: 'actions.save' }));
		await vi.waitFor(() =>
			expect(writes().map((w) => `${w.method} ${w.path}`)).toEqual(['PATCH /api/automation/rules/2'])
		);
		cleanup();
		calls = [];
		render(Page);
		await openSheet(1);
		for (const d of ['mon', 'tue', 'wed', 'thu', 'fri'])
			await fireEvent.click(screen.getByRole('checkbox', { name: `days.${d}` }));
		await fireEvent.click(screen.getByRole('button', { name: 'actions.save' }));
		expect(await screen.findByRole('alert')).toHaveTextContent('maintenance.rule_quiet_days_required');
		expect(writes()).toEqual([]);
	});
});
