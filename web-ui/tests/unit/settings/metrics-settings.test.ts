/**
 * Settings › General › Prometheus metrics: the server's metrics settings
 * read-only. Each row shows the value in force and where it comes from,
 * none has a control, the token shows only as set, and the first row says
 * where /metrics answers.
 */
import { cleanup, render, screen, within } from '@testing-library/svelte';
import { afterEach, describe, expect, test, vi } from 'vitest';
import { serve } from './serve.ts';

vi.mock('$app/state', () => ({ page: { url: new URL('http://localhost/settings'), state: {} } }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));

import MetricsSettings from '../../../src/lib/settings/MetricsSettings.svelte';

const setting = (key: string, env: string, value: unknown, def: unknown, fromEnv = false) => ({
	key,
	env_var: env,
	value,
	default: def,
	value_source: fromEnv ? 'environment' : 'default'
});

function answer(over: Record<string, unknown> = {}) {
	return {
		available: true,
		enabled: true,
		settings: [
			setting('enabled', 'METRICS_ENABLED', true, true),
			setting('db', 'METRICS_DB', false, true, true),
			setting('http_buckets', 'METRICS_HTTP_BUCKETS', [0.1, 0.5, 2], [0.005, 0.01], true),
			setting('listen', 'METRICS_LISTEN', '', ''),
			setting('ip_allowlist', 'METRICS_IP_ALLOWLIST', ['10.0.0.0/8', '192.0.2.7'], [], true),
			setting('token', 'METRICS_TOKEN', true, false, true),
			setting('something_newer', 'METRICS_SOMETHING', true, true)
		],
		endpoints: [
			{ target: 'server', port: 21114 },
			{ target: 'console', port: 3375 }
		],
		...over
	};
}

const row = (id: string) => {
	const el = document.getElementById(id);
	if (!el) throw new Error(`no row ${id}`);
	return el;
};

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

describe('the metrics settings', () => {
	test('each row shows its value and where it comes from, with no control to change it', async () => {
		serve({ 'GET /api/settings/metrics': answer() });
		render(MetricsSettings);
		await screen.findByText('Server: API port 21114');
		expect(screen.getByText('Console: port 3375')).toBeTruthy();

		const db = within(row('metrics-db'));
		expect(db.getByText('Off')).toBeTruthy();
		expect(
			db.getByText('Set in the environment file (METRICS_DB), change it there and restart the server')
		).toBeTruthy();
		const enabled = within(row('metrics-enabled'));
		expect(enabled.getByText('On')).toBeTruthy();
		expect(enabled.getByText('Built-in default')).toBeTruthy();
		expect(within(row('metrics-http-buckets')).getByText('0.1, 0.5, 2')).toBeTruthy();
		expect(within(row('metrics-listen')).getByText('None, /metrics is on the API port')).toBeTruthy();
		expect(within(row('metrics-ip-allowlist')).getByText('10.0.0.0/8, 192.0.2.7')).toBeTruthy();

		// Read-only: no input, switch, select or button in the section (the docs link is the only control)
		const group = row('metrics-settings');
		expect(group.querySelectorAll('input, select, textarea, button, [role="switch"]')).toHaveLength(0);
		expect(
			within(group).getByRole('link', { name: 'Set up monitoring with Prometheus' }).getAttribute('href')
		).toBe('https://neode.sk/docs/operations/monitoring');
		// A setting this page does not know is left out
		expect(document.getElementById('metrics-something-newer')).toBeNull();
	});

	test('the token shows as set', async () => {
		serve({ 'GET /api/settings/metrics': answer() });
		render(MetricsSettings);
		const token = within(await screen.findByText('Bearer token').then(() => row('metrics-token')));
		expect(token.getByText('Set')).toBeTruthy();
	});

	test('a token that is not set says so', async () => {
		const a = answer();
		a.settings = a.settings.map((s) =>
			s.key === 'token' ? setting('token', 'METRICS_TOKEN', false, false) : s
		);
		serve({ 'GET /api/settings/metrics': a });
		render(MetricsSettings);
		await screen.findByText('Bearer token');
		expect(within(row('metrics-token')).getByText('Not set')).toBeTruthy();
	});

	test('metrics off: /metrics answers nowhere', async () => {
		serve({ 'GET /api/settings/metrics': answer({ enabled: false, endpoints: [] }) });
		render(MetricsSettings);
		expect(await screen.findByText('Nowhere, metrics are off')).toBeTruthy();
	});

	test('a server that sent no settings says so instead of showing rows', async () => {
		serve({ 'GET /api/settings/metrics': answer({ available: false, settings: [], endpoints: [] }) });
		render(MetricsSettings);
		expect(
			await screen.findByText(
				'The server did not send its metrics settings. Look them up in its environment file.'
			)
		).toBeTruthy();
		expect(document.getElementById('metrics-endpoints')).toBeNull();
	});
});
