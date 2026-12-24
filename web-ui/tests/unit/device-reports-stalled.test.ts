import { cleanup, render, screen } from '@testing-library/svelte';
import { afterEach, expect, test } from 'vitest';
import OverviewTab from '../../src/lib/devices/panel/OverviewTab.svelte';
import type { PanelDevice } from '../../src/lib/devices/panel-logic.ts';

afterEach(cleanup);

const show = (over: Record<string, unknown>) => {
	const device = {
		id: '900100002',
		hostname: 'kiosk-1',
		online: true,
		device_type: 'rustdesk',
		telemetry: { snapshots: {}, reports_stalled: { reason: 'missing', since: '2026-12-20T10:00:00Z' } },
		...over
	} as unknown as PanelDevice;
	render(OverviewTab, { device, folders: [], editing: false });
};

test.each([
	['rejected', /can't open its reports/],
	['unsealed', /couldn't get this server's key/],
	['missing', /no report arrives/]
])('an online computer that reports nothing says why: %s', (reason, text) => {
	show({ telemetry: { reports_stalled: { reason, since: '2026-12-20T10:00:00Z' } } });
	expect(screen.getByText(/^No reports since .*2026/)).toBeInTheDocument();
	expect(screen.getByText(text)).toBeInTheDocument();
});

test.each([
	['one that reports', { telemetry: { snapshots: {} } }],
	['an offline one', { online: false }],
	['a reason this page does not know', { telemetry: { reports_stalled: { reason: 'other', since: '' } } }]
])('no notice for %s', (_name, over) => {
	show(over);
	expect(screen.queryByText(/^No reports since/)).toBeNull();
});
