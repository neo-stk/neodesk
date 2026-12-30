import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import type { ComplianceRow } from '#lib/api/fleet.ts';

const listCompliance = vi.fn();
const scanDevice = vi.fn();

vi.mock('#lib/api/fleet.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/fleet.ts')>()),
	listCompliance,
	scanDevice
}));
vi.mock('#lib/state/session.svelte.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/state/session.svelte.ts')>()),
	can: () => true,
	canWrite: () => true
}));

beforeEach(() => {
	listCompliance.mockReset();
	scanDevice.mockReset();
});
afterEach(cleanup);

function row(id: string, extra: Partial<ComplianceRow> = {}): ComplianceRow {
	return {
		device_id: id,
		id,
		hostname: `host-${id}`,
		os: 'Linux',
		platform: 'linux',
		score: 90,
		issues: 0,
		last_scan: '2026-12-30T08:00:00Z',
		status: 'ok',
		...extra
	};
}

test('switching organizations clears stale rows and disables Scan all until the new list loads', async () => {
	let resolveOrgB!: (rows: ComplianceRow[]) => void;
	const orgBPromise = new Promise<ComplianceRow[]>((r) => (resolveOrgB = r));
	listCompliance.mockImplementation((org: string) => {
		if (org === 'org-a') return Promise.resolve([row('D-A1')]);
		return orgBPromise;
	});

	const ComplianceTab = (await import('../../../src/routes/(console)/fleet/ComplianceTab.svelte')).default;
	const { rerender } = render(ComplianceTab, {
		ready: true,
		unavailable: false,
		noticeId: 'n1',
		orgs: [
			{ id: 'org-a', name: 'Org A' },
			{ id: 'org-b', name: 'Org B' }
		],
		org: 'org-a'
	} as never);

	expect(await screen.findByText('D-A1')).toBeTruthy();
	const scanAllBtn = screen.getByRole('button', { name: 'fleet.scan_all' });
	expect(scanAllBtn).not.toBeDisabled();

	await rerender({
		ready: true,
		unavailable: false,
		noticeId: 'n1',
		orgs: [
			{ id: 'org-a', name: 'Org A' },
			{ id: 'org-b', name: 'Org B' }
		],
		org: 'org-b'
	} as never);

	await waitFor(() => expect(listCompliance).toHaveBeenCalledWith('org-b', expect.any(AbortSignal)));
	expect(screen.queryByText('D-A1')).toBeNull();
	expect(scanAllBtn).toBeDisabled();

	resolveOrgB([row('D-B1')]);
	expect(await screen.findByText('D-B1')).toBeTruthy();
	expect(scanAllBtn).not.toBeDisabled();
});

test('organization filter is disabled while Scan all is running', async () => {
	let resolveScan!: () => void;
	const scanPromise = new Promise<void>((r) => (resolveScan = r));
	listCompliance.mockResolvedValue([row('D-A1')]);
	scanDevice.mockReturnValueOnce(scanPromise);

	const ComplianceTab = (await import('../../../src/routes/(console)/fleet/ComplianceTab.svelte')).default;
	render(ComplianceTab, {
		ready: true,
		unavailable: false,
		noticeId: 'n1',
		orgs: [
			{ id: 'org-a', name: 'Org A' },
			{ id: 'org-b', name: 'Org B' }
		],
		org: 'org-a'
	} as never);

	expect(await screen.findByText('D-A1')).toBeTruthy();
	const select = screen.getByRole('combobox', { name: 'fleet.scope_org' });
	expect(select).not.toBeDisabled();

	await fireEvent.click(screen.getByRole('button', { name: 'fleet.scan_all' }));
	await waitFor(() => expect(scanDevice).toHaveBeenCalledWith('D-A1'));
	expect(select).toBeDisabled();

	resolveScan();
	await waitFor(() => expect(select).not.toBeDisabled());
});

test('failed compliance scans show an error both with and without a previous score', async () => {
	listCompliance.mockResolvedValue([
		row('D-FAIL-NEW', { score: null, last_scan: '', status: 'error' }),
		row('D-FAIL-OLD', { score: 85, last_scan: '2026-12-30T08:00:00Z', status: 'error' })
	]);

	const ComplianceTab = (await import('../../../src/routes/(console)/fleet/ComplianceTab.svelte')).default;
	render(ComplianceTab, {
		ready: true,
		unavailable: false,
		noticeId: 'n1',
		orgs: [{ id: 'org-a', name: 'Org A' }],
		org: 'org-a'
	} as never);

	expect(await screen.findByText('D-FAIL-NEW')).toBeTruthy();
	const newRow = screen.getByText('D-FAIL-NEW').closest('tr')!;
	const oldRow = screen.getByText('D-FAIL-OLD').closest('tr')!;
	expect(newRow.textContent).toContain('fleet.scan_error');
	expect(newRow.textContent).not.toContain('fleet.not_scanned');
	expect(oldRow.textContent).toContain('fleet.scan_error');
	expect(oldRow.textContent).toContain('fleet.compliant');
});

test('pending compliance scans refresh automatically until none are pending', async () => {
	vi.useFakeTimers();
	try {
		listCompliance
			.mockResolvedValueOnce([row('D-WAIT', { score: null, last_scan: '', status: 'pending' })])
			.mockResolvedValueOnce([row('D-WAIT', { score: 95, last_scan: '2026-12-30T08:05:00Z', status: 'ok' })]);

		const ComplianceTab = (await import('../../../src/routes/(console)/fleet/ComplianceTab.svelte')).default;
		render(ComplianceTab, {
			ready: true,
			unavailable: false,
			noticeId: 'n1',
			orgs: [{ id: 'org-a', name: 'Org A' }],
			org: 'org-a'
		} as never);

		await vi.waitFor(() => expect(listCompliance).toHaveBeenCalledTimes(1));
		await vi.advanceTimersByTimeAsync(5000);
		await vi.waitFor(() => expect(listCompliance).toHaveBeenCalledTimes(2));
		await vi.advanceTimersByTimeAsync(15000);
		expect(listCompliance).toHaveBeenCalledTimes(2);
	} finally {
		vi.useRealTimers();
	}
});
