import { cleanup, render, screen } from '@testing-library/svelte';
import { afterEach, expect, test, vi } from 'vitest';

const complianceDetails = vi.fn();
vi.mock('#lib/api/fleet.ts', () => ({ complianceDetails }));

afterEach(() => {
	cleanup();
	complianceDetails.mockReset();
});

test('a device without a scan still shows the software it reported', async () => {
	complianceDetails.mockResolvedValue({
		last_scan: '',
		status: '',
		checks: [],
		software: [{ name: '7-Zip', version: '24.09', publisher: 'Igor Pavlov' }]
	});
	const ComplianceSheet = (await import('../../../src/routes/(console)/fleet/ComplianceSheet.svelte'))
		.default;
	render(ComplianceSheet, { deviceId: 'D1', title: 'D1', onclose: () => {} });
	expect(await screen.findByText('7-Zip')).toBeTruthy();
	expect(screen.getByText('fleet.no_scan_yet')).toBeTruthy();
	expect(screen.queryByText('fleet.checks_title')).toBeNull();
});

test('a failed scan is shown clearly both without a prior scan and alongside an earlier scan', async () => {
	const ComplianceSheet = (await import('../../../src/routes/(console)/fleet/ComplianceSheet.svelte'))
		.default;

	complianceDetails.mockResolvedValueOnce({
		last_scan: '',
		status: 'error',
		checks: [],
		software: []
	});
	render(ComplianceSheet, { deviceId: 'D1', title: 'D1', onclose: () => {} });
	expect(await screen.findByText('fleet.scan_error')).toBeTruthy();
	expect(screen.queryByText('fleet.no_scan_yet')).toBeNull();
	cleanup();

	complianceDetails.mockResolvedValueOnce({
		last_scan: '2026-12-30T08:00:00Z',
		status: 'error',
		checks: [{ key: 'firewall', ok: true, detail: 'enabled' }],
		software: []
	});
	render(ComplianceSheet, { deviceId: 'D2', title: 'D2', onclose: () => {} });
	expect(await screen.findByText('fleet.scan_error')).toBeTruthy();
	expect(screen.getByText('enabled')).toBeTruthy();
});
