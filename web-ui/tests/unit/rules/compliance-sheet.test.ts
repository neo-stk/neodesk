import { render, screen } from '@testing-library/svelte';
import { expect, test, vi } from 'vitest';

const complianceDetails = vi.fn();
vi.mock('#lib/api/fleet.ts', () => ({ complianceDetails }));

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
