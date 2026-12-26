/**
 * Pausing alert rules on the Automation page: a paused rule says until
 * when and by whom, Disable asks whether a pause would do before it turns
 * the rule off, and an alert's menu mutes its rule for its device.
 */
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

const pageState = vi.hoisted(() => ({ url: new URL('http://localhost/app/automation'), state: {} }));
vi.mock('$app/state', () => ({ page: pageState }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(), pushState: vi.fn(), replaceState: vi.fn() }));

import Page from '../../../src/routes/(console)/automation/+page.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';
import { dismissAll } from '#lib/ui/toasts.svelte.ts';

let calls: { method: string; path: string; body: unknown }[] = [];
const RULES = [
	{
		id: 1,
		name: 'CPU high',
		enabled: true,
		condition_type: 'cpu_usage',
		condition_op: 'gt',
		condition_value: 90,
		severity: 'warning'
	},
	{
		id: 2,
		name: 'Disk full',
		enabled: true,
		condition_type: 'disk_usage',
		severity: 'critical',
		pause_ends_at: '2026-12-24T09:00:00.000Z',
		paused_by: 'linus',
		muted_devices: 2
	},
	{ id: 3, name: 'Old rule', enabled: false, updated_at: '2026-01-01T08:00:00.000Z' }
];

beforeEach(() => {
	calls = [];
	vi.stubGlobal('fetch', async (input: string, init?: RequestInit) => {
		const url = new URL(input, location.origin);
		const method = init?.method ?? 'GET';
		calls.push({
			method,
			path: url.pathname + url.search,
			body: init?.body ? JSON.parse(String(init.body)) : null
		});
		const data =
			url.pathname === '/api/automation/rules'
				? { rules: RULES, total: RULES.length }
				: url.pathname === '/api/automation/alerts'
					? {
							alerts: [{ id: 9, rule_id: 1, rule_name: 'CPU high', device_id: '123456', severity: 'warning' }]
						}
					: url.pathname === '/api/automation/snoozes'
						? {
								snoozes: [
									{
										id: 'sz_1',
										rule_id: 2,
										device_id: '777',
										ends_at: '2026-12-01T00:00:00.000Z',
										created_by: 'linus',
										rule_name: 'Disk full'
									}
								]
							}
						: { success: true };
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
	pageState.url = new URL('http://localhost/app/automation');
});

const writes = () => calls.filter((c) => c.method !== 'GET');

describe('pausing rules on the Automation page', () => {
	test('a paused rule says until when and by whom, a muted one for how many devices', async () => {
		render(Page);
		expect(await screen.findByText(/^maintenance\.rule_paused_until_by/)).toBeVisible();
		expect(screen.getByText('maintenance.rule_muted_many')).toBeVisible();
		// The mute of rule 2 for device 777 is listed with Unmute
		expect(screen.getByRole('button', { name: 'maintenance.rule_unmute' })).toBeVisible();
		// Rule 3 is off since January: the hint names it
		expect(
			within(screen.getByTestId('long-off-hint')).getByRole('button', { name: 'Old rule' })
		).toBeVisible();
	});

	test('Disable asks whether a pause would do; "Turn off for good" still turns the rule off', async () => {
		render(Page);
		const menus = await screen.findAllByRole('button', { name: 'automation.rule_actions' });
		await fireEvent.click(menus[0]!);
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'automation.disable_rule' }));
		const dialog = await screen.findByRole('dialog', { name: 'maintenance.rule_turn_off_title' });
		expect(writes()).toEqual([]);
		expect(within(dialog).getAllByRole('radio')).toHaveLength(4);
		await fireEvent.click(within(dialog).getByRole('button', { name: 'maintenance.rule_turn_off_for_good' }));
		await vi.waitFor(() =>
			expect(writes()).toEqual([
				{ method: 'PATCH', path: '/api/automation/rules/1', body: { enabled: false } }
			])
		);
	});

	test('Disable, then Pause with 4 hours, pauses the rule and leaves it on', async () => {
		render(Page);
		const menus = await screen.findAllByRole('button', { name: 'automation.rule_actions' });
		await fireEvent.click(menus[0]!);
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'automation.disable_rule' }));
		const dialog = await screen.findByRole('dialog', { name: 'maintenance.rule_turn_off_title' });
		await fireEvent.click(within(dialog).getByRole('radio', { name: 'maintenance.rule_snooze_4h' }));
		const before = Date.now();
		await fireEvent.click(within(dialog).getByRole('button', { name: 'maintenance.rule_pause_confirm' }));
		await vi.waitFor(() => expect(writes()).toHaveLength(1));
		const [w] = writes();
		expect(w!.method).toBe('POST');
		expect(w!.path).toBe('/api/automation/rules/1/pause');
		const until = Date.parse((w!.body as { ends_at: string }).ends_at);
		expect(until).toBeGreaterThanOrEqual(before + 4 * 3600_000);
		expect(until).toBeLessThan(before + 4 * 3600_000 + 60_000);
	});

	test('a paused rule has Resume now, which ends the pause', async () => {
		render(Page);
		const menus = await screen.findAllByRole('button', { name: 'automation.rule_actions' });
		await fireEvent.click(menus[1]!);
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'maintenance.rule_resume_menu' }));
		await vi.waitFor(() =>
			expect(writes()).toEqual([{ method: 'DELETE', path: '/api/automation/rules/2/pause', body: null }])
		);
	});

	test('unticking Enabled in the rule sheet asks too; a pause keeps the rule on and is saved after it', async () => {
		render(Page);
		const edits = await screen.findAllByRole('button', { name: 'actions.edit' });
		await fireEvent.click(edits[0]!);
		const enabled = await screen.findByRole('checkbox', { name: /^automation\.enabled/ });
		expect(enabled).toBeChecked();
		await fireEvent.click(enabled);
		const dialog = await screen.findByRole('dialog', { name: 'maintenance.rule_turn_off_title' });
		expect(enabled).toBeChecked();
		await fireEvent.click(within(dialog).getByRole('button', { name: 'maintenance.rule_pause_confirm' }));
		expect(enabled).toBeChecked();
		await fireEvent.click(screen.getByRole('button', { name: 'actions.save' }));
		await vi.waitFor(() =>
			expect(writes().map((w) => `${w.method} ${w.path}`)).toEqual([
				'PATCH /api/automation/rules/1',
				'POST /api/automation/rules/1/pause'
			])
		);
		expect((writes()[0]!.body as { enabled: boolean }).enabled).toBe(true);
	});

	test('"Turn off for good" in the rule sheet unticks Enabled and pauses nothing', async () => {
		render(Page);
		const edits = await screen.findAllByRole('button', { name: 'actions.edit' });
		await fireEvent.click(edits[0]!);
		const enabled = await screen.findByRole('checkbox', { name: /^automation\.enabled/ });
		await fireEvent.click(enabled);
		const dialog = await screen.findByRole('dialog', { name: 'maintenance.rule_turn_off_title' });
		await fireEvent.click(within(dialog).getByRole('button', { name: 'maintenance.rule_turn_off_for_good' }));
		expect(enabled).not.toBeChecked();
		await fireEvent.click(screen.getByRole('button', { name: 'actions.save' }));
		await vi.waitFor(() =>
			expect(writes().map((w) => `${w.method} ${w.path}`)).toEqual(['PATCH /api/automation/rules/1'])
		);
		expect((writes()[0]!.body as { enabled: boolean }).enabled).toBe(false);
	});

	test("an alert's menu mutes its rule for its device", async () => {
		pageState.url = new URL('http://localhost/app/automation?tab=alerts');
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'maintenance.alert_actions' }));
		await fireEvent.click(await screen.findByRole('menuitem', { name: 'maintenance.alert_mute_menu…' }));
		const dialog = await screen.findByRole('dialog', { name: 'maintenance.rule_mute_title' });
		await fireEvent.click(within(dialog).getByRole('button', { name: 'maintenance.rule_mute_confirm' }));
		await vi.waitFor(() => expect(writes()).toHaveLength(1));
		expect(writes()[0]).toMatchObject({
			method: 'POST',
			path: '/api/automation/rules/1/mute',
			body: { device_id: '123456' }
		});
	});
});
