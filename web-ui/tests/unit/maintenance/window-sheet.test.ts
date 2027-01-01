/**
 * The sheet of a maintenance window sends the minutes somebody typed: the
 * length of a window that starts now, the length of one that repeats, and
 * the grace time, each as its own field.
 */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import Sheet from '../../../src/routes/(console)/automation/MaintenanceSheet.svelte';
import { dismissAll } from '#lib/ui/toasts.svelte.ts';

let sent: Record<string, unknown>[] = [];

beforeEach(() => {
	sent = [];
	vi.stubGlobal('fetch', async (_input: string, init?: RequestInit) => {
		sent.push(JSON.parse(String(init?.body)));
		return Response.json({ success: true, data: { window: { id: 'w1', starts_at: null, ends_at: null } } });
	});
});

afterEach(() => {
	cleanup();
	dismissAll();
	vi.unstubAllGlobals();
});

const type = (label: RegExp, value: string) =>
	fireEvent.input(screen.getByLabelText(label), { target: { value } });

async function create(kind: string | null, fields: [RegExp, string][]) {
	const onsaved = vi.fn();
	render(Sheet, { window: null, serverZone: 'Europe/Berlin', onclose: vi.fn(), onsaved });
	if (kind) await fireEvent.click(screen.getByRole('radio', { name: kind }));
	await type(/maintenance\.name/, 'Patch night');
	await type(/maintenance\.scope/, 'dev-1');
	for (const [label, value] of fields) await type(label, value);
	await fireEvent.click(screen.getByRole('button', { name: 'maintenance.create' }));
	await waitFor(() => expect(onsaved).toHaveBeenCalled());
	return sent[0];
}

test('a window that starts now lasts the minutes typed', async () => {
	const body = await create(null, [
		[/maintenance\.length/, '45'],
		[/maintenance\.grace/, '5']
	]);
	expect(body).toMatchObject({ minutes: 45, grace_minutes: 5 });
	expect(body).not.toHaveProperty('duration_minutes');
});

test('a window on a cron expression lasts the minutes typed', async () => {
	const body = await create('maintenance.kind_cron', [
		[/maintenance\.cron/, '0 22 * * 1'],
		[/maintenance\.length/, '90'],
		[/maintenance\.grace/, '0']
	]);
	expect(body).toMatchObject({ schedule: 'cron', duration_minutes: 90, grace_minutes: 0 });
	expect(body).not.toHaveProperty('minutes');
});
