import * as v from 'valibot';
import { afterEach, describe, expect, test, vi } from 'vitest';
import { ApiError } from '../../../src/lib/api/client.ts';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';
import {
	ComplianceRow,
	fleetAvailability,
	isUnavailable,
	listFleetOrgs,
	listResources,
	listTasks,
	Resource,
	cancelTask,
	runTask,
	Task,
	taskOutput,
	taskRuns
} from '../../../src/lib/api/fleet.ts';
import {
	addressFor,
	canRetry,
	canRunNow,
	checkKey,
	complianceSummary,
	onceToInput,
	onceToServer,
	runOpen,
	runStatusKey,
	runTone,
	scanned,
	filterResources,
	filterTasks,
	newTaskUrl,
	resourceActive,
	resourceTypeKey,
	scopeKey,
	score,
	scoreLevel,
	tabFrom,
	taskForFrom,
	taskNumbers,
	taskProblem,
	taskSchedule,
	urlForTab,
	withoutTaskFor
} from '../../../src/lib/canvas/fleet.ts';

const task = (extra: Partial<Task> = {}): Task => v.parse(Task, { id: 1, name: 'Patch', ...extra });
const resource = (extra: Partial<Resource> = {}): Resource =>
	v.parse(Resource, { id: 1, name: 'Printer', ...extra });

function reply(status: number, body: unknown) {
	return new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });
}

afterEach(() => vi.unstubAllGlobals());

describe('tabs', () => {
	test('?tab= picks a tab; anything else is Resources', () => {
		expect(tabFrom('builder')).toBe('builder');
		expect(tabFrom('nope')).toBe('resources');
		expect(tabFrom(null)).toBe('resources');
		expect(urlForTab(new URL('http://x/fleet?a=1'), 'compliance').search).toBe('?a=1&tab=compliance');
	});
});

describe('resources', () => {
	test('type and scope names; an unknown one shows as it is', () => {
		expect(resourceTypeKey('network_drive')).toBe('fleet.type_network_drive');
		expect(resourceTypeKey('fax')).toBeNull();
		expect(scopeKey('')).toBe('fleet.scope_org');
		expect(scopeKey('device')).toBe('fleet.scope_device');
		expect(scopeKey('site')).toBeNull();
	});

	test('active unless the server says otherwise', () => {
		expect(resourceActive(resource())).toBe(true);
		expect(resourceActive(resource({ active: false }))).toBe(false);
		expect(resourceActive(resource({ active: 0 }))).toBe(false);
	});

	test('the type filter', () => {
		const list = [resource({ type: 'dns' }), resource({ id: '2', type: 'vpn' })];
		expect(filterResources(list, 'vpn').map((r) => r.id)).toEqual(['2']);
		expect(filterResources(list, '')).toHaveLength(2);
	});

	test('the address label and example follow the type', () => {
		expect(addressFor('dns')).toEqual({ labelKey: 'fleet.address_dns', example: '8.8.8.8, 1.1.1.1' });
		expect(addressFor('vpn').labelKey).toBe('fleet.address_vpn');
		expect(addressFor('printer')).toEqual({ labelKey: 'fleet.address', example: '\\\\server\\printer' });
	});
});

describe('tasks', () => {
	test('search looks at the name and the devices', () => {
		const list = [
			task({ name: 'Patch Tuesday', targets: 'pc-1' }),
			task({ id: '2', name: 'Reboot', device_id: 'KIOSK-7' })
		];
		expect(filterTasks(list, 'tues').map((x) => x.id)).toEqual(['1']);
		expect(filterTasks(list, 'kiosk').map((x) => x.id)).toEqual(['2']);
		expect(filterTasks(list, '  ')).toHaveLength(2);
	});

	test('schedules: right away, cron, once at a time', () => {
		expect(taskSchedule(task())).toEqual({ kind: 'immediate' });
		expect(taskSchedule(task({ schedule_type: 'cron', cron: '0 3 * * *' }))).toEqual({
			kind: 'cron',
			value: '0 3 * * *'
		});
		const once = taskSchedule(task({ schedule_type: 'once', schedule_value: '2026-11-10T08:00' }));
		expect(once.kind === 'once' && once.date?.getHours()).toBe(8);
		const bad = taskSchedule(task({ schedule_type: 'once', schedule_value: 'soon' }));
		expect(bad).toEqual({ kind: 'once', value: 'soon', date: null });
	});

	test('the form asks for a name, devices, then a time unless it runs right away', () => {
		const ok = { name: 'a', targets: 'b', schedule_type: 'immediate', schedule_value: '' };
		expect(taskProblem(ok)).toBeNull();
		expect(taskProblem({ ...ok, name: '' })?.key).toBe('fleet.name_required');
		expect(taskProblem({ ...ok, targets: '' })?.key).toBe('fleet.targets_required');
		expect(taskProblem({ ...ok, schedule_type: 'cron' })).toEqual({
			field: 'schedule',
			key: 'fleet.schedule_required'
		});
	});

	test('Retry only for a failed task with a device that failed or timed out', () => {
		expect(canRetry(task({ status: 'failed', counts: { failed: 1, unsupported: 2 } }))).toBe(true);
		expect(canRetry(task({ status: 'failed', counts: { timeout: 1, success: 3 } }))).toBe(true);
		expect(canRetry(task({ status: 'failed', counts: { unsupported: 2, success: 1 } }))).toBe(false);
		expect(canRetry(task({ status: 'success', counts: { success: 1 } }))).toBe(false);
		expect(canRetry(task({ status: 'failed' }))).toBe(true);
	});

	test('the task list keeps the run counts', async () => {
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => reply(200, { tasks: [{ id: 4, status: 'failed', counts: { unsupported: 1 } }] }))
		);
		const list = await listTasks('');
		expect(list[0]?.counts).toEqual({ unsupported: 1 });
		expect(list.map(canRetry)).toEqual([false]);
	});

	test('retries and time limit: empty or invalid become 0 and 300', () => {
		expect(taskNumbers('2', '600')).toEqual({ retries: 2, timeout_seconds: 600 });
		expect(taskNumbers('', 'x')).toEqual({ retries: 0, timeout_seconds: 300 });
	});
});

describe('compliance', () => {
	test('levels: 80 and up meets the rules, 50 and up a warning, else critical', () => {
		expect([scoreLevel(80), scoreLevel(79), scoreLevel(50), scoreLevel(49)]).toEqual([
			'good',
			'warning',
			'warning',
			'danger'
		]);
		expect(score({ score: 140 })).toBe(100);
		expect(score({ score: null })).toBe(0);
	});

	test('the summary line', () => {
		const rows = [90, 85, 60, 10].map((s) => v.parse(ComplianceRow, { device_id: 'd' + s, score: s }));
		expect(complianceSummary(rows)).toEqual({
			count: 4,
			compliant: 2,
			warning: 1,
			critical: 1,
			score: 61,
			unscanned: 0
		});
		expect(complianceSummary([])).toEqual({
			count: 0,
			compliant: 0,
			warning: 0,
			critical: 0,
			score: 0,
			unscanned: 0
		});
	});

	test('a device never scanned has no score and stays out of the summary', () => {
		const rows = [
			v.parse(ComplianceRow, { device_id: 'a', score: 90 }),
			v.parse(ComplianceRow, { device_id: 'b', score: null })
		];
		expect(rows.map(scanned)).toEqual([true, false]);
		expect(complianceSummary(rows)).toEqual({
			count: 1,
			compliant: 1,
			warning: 0,
			critical: 0,
			score: 90,
			unscanned: 1
		});
		// 0 is a score
		expect(scanned(v.parse(ComplianceRow, { device_id: 'c', score: 0 }))).toBe(true);
	});

	test('a device whose latest scan failed stays out of the summary even with a previous score', () => {
		const rows = [
			v.parse(ComplianceRow, { device_id: 'a', score: 90, status: 'ok' }),
			v.parse(ComplianceRow, { device_id: 'b', score: 100, status: 'error' }),
			v.parse(ComplianceRow, { device_id: 'c', score: null, status: 'error' })
		];
		expect(complianceSummary(rows)).toEqual({
			count: 1,
			compliant: 1,
			warning: 0,
			critical: 0,
			score: 90,
			unscanned: 0
		});
	});

	test('checks and run states have their words', () => {
		expect(checkKey('firewall')).toBe('fleet.check_firewall');
		expect(checkKey('usb_ports')).toBeNull();
		expect(runStatusKey('pending')).toBe('fleet.run_waiting');
		expect(runStatusKey('timeout')).toBe('fleet.status_timeout');
		expect(runStatusKey('success')).toBe('fleet.status_success');
		// A device outside the device scope of the task's account (#382)
		expect(runStatusKey('skipped')).toBe('updates.step_skipped');
		expect([
			runTone('timeout'),
			runTone('unsupported'),
			runTone('skipped'),
			runTone('success'),
			runTone('')
		]).toEqual(['failed', 'warning', 'warning', 'success', 'pending']);
	});
});

describe('run now and cancel', () => {
	test('Cancel while the last run is open, Run now once it is done (#381)', () => {
		const open = [
			task({ status: 'running', last_run: '2026-12-01T10:00:00Z' }),
			task({ status: 'pending', last_run: '2026-12-01T10:00:00Z' })
		];
		const done = [
			task({ status: 'pending' }),
			task({ status: 'success', last_run: '2026-12-01T10:00:00Z' }),
			task({ status: 'failed', last_run: '2026-12-01T10:00:00Z' }),
			task({ status: 'cancelled', last_run: '2026-12-01T10:00:00Z' })
		];
		expect(open.map((x) => [runOpen(x), canRunNow(x)])).toEqual([
			[true, false],
			[true, false]
		]);
		expect(done.map((x) => [runOpen(x), canRunNow(x)])).toEqual(done.map(() => [false, true]));
		expect(runStatusKey('cancelled')).toBe('fleet.status_cancelled');
	});

	test('they post to the run and cancel routes of the task', async () => {
		const calls = vi.fn(async () => reply(200, { success: true }));
		vi.stubGlobal('fetch', calls);
		await runTask('7');
		await cancelTask('a b');
		const sent = calls.mock.calls.map((c) => {
			const [url, init] = c as unknown as [string, RequestInit];
			return `${init.method} ${new URL(String(url), 'http://x').pathname}`;
		});
		expect(sent).toEqual(['POST /api/panel/fleet/tasks/7/run', 'POST /api/panel/fleet/tasks/a%20b/cancel']);
	});
});

describe('fleet API', () => {
	test('lists come bare, as { data } or under their key', async () => {
		for (const body of [
			[{ id: 1, name: 'A' }],
			{ data: [{ id: 1, name: 'A' }] },
			{ resources: [{ id: 1, name: 'A' }] }
		]) {
			vi.stubGlobal(
				'fetch',
				vi.fn(async () => reply(200, body))
			);
			const { resources, limited } = await listResources('org-1');
			expect(resources.map((r) => [r.id, r.name, r.type, r.can_edit])).toEqual([['1', 'A', '', true]]);
			expect(limited).toBe(false);
		}
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => reply(200, { tasks: [{ id: 'x', name: null, retries: '2' }] }))
		);
		expect((await listTasks(''))[0]).toMatchObject({ id: 'x', name: '', retries: '2' });
	});

	test('the organizations come from the fleet route, which keeps to the account (#383)', async () => {
		const calls = vi.fn(async () =>
			reply(200, { success: true, organizations: [{ id: 'acme', name: 'Acme' }], limited: true })
		);
		vi.stubGlobal('fetch', calls);
		const out = await listFleetOrgs();
		expect([out.organizations.map((o) => o.id), out.limited]).toEqual([['acme'], true]);
		expect(String((calls.mock.calls[0] as unknown[] | undefined)?.[0])).toContain(
			'/api/panel/fleet/organizations'
		);
	});

	test('a 404 from Go means the server offers no fleet tasks', async () => {
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => reply(404, { error: 'not found' }))
		);
		const err = await listResources('org-1').catch((e: unknown) => e);
		expect(isUnavailable(err)).toBe(true);
		expect(isUnavailable(new ApiError('x', 500))).toBe(false);
	});

	test('availability: the console answers, or null when it is older than the question', async () => {
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => reply(200, { success: true, available: false }))
		);
		expect(await fleetAvailability()).toBe(false);
		const calls = vi.fn(async () => reply(404, { error: 'Not found' }));
		vi.stubGlobal('fetch', calls);
		expect(await fleetAvailability()).toBeNull();
		expect(String((calls.mock.calls[0] as unknown[] | undefined)?.[0])).toContain(
			'/api/panel/fleet/availability'
		);
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => reply(403, { error: 'Permission denied: org.manage_devices' }))
		);
		await expect(fleetAvailability()).rejects.toBeInstanceOf(ApiError);
	});

	test('a "once" time goes to the server as a moment and comes back on the reader\'s clock', () => {
		setFormatPrefs({ timeZone: 'Asia/Tokyo' });
		try {
			const local = '2026-11-27T14:30';
			const sent = onceToServer(local);
			expect(sent).toBe('2026-11-27T05:30:00.000Z');
			expect(onceToInput(sent)).toBe(local);
			expect(onceToServer('soon')).toBe('soon');
			expect(onceToInput('')).toBe('');
			expect(onceToInput('soon')).toBe('');
		} finally {
			setFormatPrefs({ timeZone: '' });
		}
	});

	test("a task's runs come with its output", async () => {
		vi.stubGlobal(
			'fetch',
			vi.fn(async () =>
				reply(200, {
					output: '[d1] success\nok\n',
					runs: [{ id: 3, device_id: 'd1', hostname: 'pc', status: 'success', exit_code: 0, attempt: 1 }]
				})
			)
		);
		const out = await taskRuns('7');
		expect(out.output).toBe('[d1] success\nok\n');
		expect(out.runs).toHaveLength(1);
		expect(out.runs[0]).toMatchObject({
			id: '3',
			device_id: 'd1',
			status: 'success',
			exit_code: 0,
			finished_at: ''
		});
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => reply(200, { log: 'old' }))
		);
		expect(await taskRuns('7')).toEqual({ output: 'old', runs: [], next_run: '' });
	});

	test('task output is output or log', async () => {
		vi.stubGlobal(
			'fetch',
			vi.fn(async () => reply(200, { log: 'done\n' }))
		);
		expect(await taskOutput('7')).toBe('done\n');
	});
});

describe('a new task for one device (the device list)', () => {
	test('the link opens Tasks with the device, and the page reads it back', () => {
		const url = new URL(newTaskUrl('123 456&x'), 'https://console.test');
		expect(tabFrom(url.searchParams.get('tab'))).toBe('tasks');
		expect(taskForFrom(url)).toBe('123 456&x');
	});

	test('no device without ?task_for=, and dropping it keeps the tab', () => {
		expect(taskForFrom(new URL('https://console.test/fleet?tab=tasks'))).toBe('');
		const rest = withoutTaskFor(new URL('https://console.test/fleet?tab=tasks&task_for=42'));
		expect(rest.search).toBe('?tab=tasks');
	});
});
