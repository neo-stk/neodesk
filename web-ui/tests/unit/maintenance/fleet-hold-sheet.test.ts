/**
 * The task sheet offers "Hold alerts" for a repeating task and when a task
 * is changed, and sends what the task keeps, because the API server holds
 * the devices of every run of it (#618).
 */
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import TaskSheet from '../../../src/routes/(console)/fleet/TaskSheet.svelte';
import type { Task } from '../../../src/lib/api/fleet.ts';

let sent: { method: string; url: string; body: Record<string, unknown> }[];

beforeEach(() => {
	sent = [];
	vi.stubGlobal('fetch', async (input: string, init?: RequestInit) => {
		const url = new URL(input, location.origin);
		sent.push({
			method: init?.method ?? 'GET',
			url: url.pathname,
			body: JSON.parse(String(init?.body ?? '{}'))
		});
		const data = { success: true, id: 5 };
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
	vi.unstubAllGlobals();
});

const nightly = {
	id: '5',
	name: 'Nightly restart',
	type: 'restart',
	targets: 'D1, D2',
	schedule_type: 'cron',
	schedule_value: '0 3 * * *',
	script: '',
	retries: 0,
	timeout: 300,
	hold_alerts: true
} as unknown as Task;

const hold = () => screen.getByRole('checkbox', { name: /maintenance\.fleet_hold/ }) as HTMLInputElement;

test('a repeating task that holds alerts shows it ticked and keeps it on save', async () => {
	render(TaskSheet, { task: nightly, unavailable: false, onclose: () => {}, onsaved: () => {} });
	expect(hold().checked).toBe(true);
	await fireEvent.click(screen.getByRole('button', { name: 'fleet.save' }));
	await vi.waitFor(() => expect(sent.some((r) => r.method === 'PUT')).toBe(true));
	const put = sent.find((r) => r.method === 'PUT')!;
	expect(put.url).toBe('/api/panel/fleet/tasks/5');
	expect(put.body.hold_alerts).toBe(true);
});

test('unticking it on a changed task sends it off', async () => {
	render(TaskSheet, { task: nightly, unavailable: false, onclose: () => {}, onsaved: () => {} });
	await fireEvent.click(hold());
	await fireEvent.click(screen.getByRole('button', { name: 'fleet.save' }));
	await vi.waitFor(() => expect(sent.some((r) => r.method === 'PUT')).toBe(true));
	expect(sent.find((r) => r.method === 'PUT')!.body.hold_alerts).toBe(false);
});

test('copy file tasks use separate fields, serialize JSON on save, and parse existing JSON when editing', async () => {
	render(TaskSheet, { task: null, targets: 'D1', unavailable: false, onclose: () => {}, onsaved: () => {} });
	await fireEvent.input(screen.getByRole('textbox', { name: 'fleet.col_task_name' }), {
		target: { value: 'Deploy agent config' }
	});
	await fireEvent.change(screen.getByRole('combobox', { name: 'fleet.col_task_type' }), {
		target: { value: 'file_deploy' }
	});

	expect(screen.queryByRole('textbox', { name: 'fleet.script_content' })).toBeNull();
	await fireEvent.input(screen.getByRole('textbox', { name: 'fleet.prop_source' }), {
		target: { value: 'https://example.org/app.conf' }
	});
	await fireEvent.input(screen.getByRole('textbox', { name: 'fleet.prop_destination' }), {
		target: { value: '/etc/app.conf' }
	});
	await fireEvent.input(screen.getByRole('textbox', { name: 'fleet.copy_sha256' }), {
		target: { value: 'a'.repeat(64) }
	});
	await fireEvent.click(screen.getByRole('button', { name: 'fleet.create_task' }));

	await vi.waitFor(() => expect(sent.some((r) => r.method === 'POST')).toBe(true));
	const post = sent.find((r) => r.method === 'POST')!;
	expect(JSON.parse(String(post.body.script))).toEqual({
		url: 'https://example.org/app.conf',
		path: '/etc/app.conf',
		sha256: 'a'.repeat(64)
	});
	cleanup();

	const existingCopy = {
		...nightly,
		id: '9',
		name: 'Existing copy',
		type: 'file_deploy',
		script: JSON.stringify({ url: 'https://example.org/a.bin', path: '/opt/a.bin' })
	} as unknown as Task;
	render(TaskSheet, { task: existingCopy, unavailable: false, onclose: () => {}, onsaved: () => {} });
	expect(screen.getByRole('textbox', { name: 'fleet.prop_source' })).toHaveValue('https://example.org/a.bin');
	expect(screen.getByRole('textbox', { name: 'fleet.prop_destination' })).toHaveValue('/opt/a.bin');
});

test('install tasks show package input and restart tasks hide the script section', async () => {
	render(TaskSheet, { task: null, targets: 'D1', unavailable: false, onclose: () => {}, onsaved: () => {} });
	const typeSelect = screen.getByRole('combobox', { name: 'fleet.col_task_type' });

	await fireEvent.change(typeSelect, { target: { value: 'install' } });
	expect(screen.getByRole('textbox', { name: 'fleet.prop_package' })).toBeTruthy();
	expect(screen.queryByRole('textbox', { name: 'fleet.script_content' })).toBeNull();

	await fireEvent.change(typeSelect, { target: { value: 'restart' } });
	expect(screen.queryByRole('textbox', { name: 'fleet.prop_package' })).toBeNull();
	expect(screen.queryByRole('textbox', { name: 'fleet.script_content' })).toBeNull();
});
