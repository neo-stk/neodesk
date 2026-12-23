/**
 * Alerts read from Wazuh in the console, against recorded answers of the
 * alert routes (console/routes/wazuh/alerts.go): a connection's import
 * through a reload and one Read now, a device's alerts in its Security tab
 * with the paged list, the list of all imported alerts with its filters,
 * the rule type "Wazuh alert" saved through the real rule routes, and an
 * account without device.security_view that sees nothing and asks for
 * nothing.
 */
import type { APIResponse, Page, Route } from '@playwright/test';
import { expect, expectNoAxeViolations, test } from './fixtures.ts';
import { authFile, UI } from './roles.ts';

const base = '/api/integrations/wazuh/connections';

async function api(page: Page) {
	const boot = await page.request.fetch('/api/console/bootstrap', {
		headers: { Accept: 'application/json' }
	});
	const { csrf_token: csrfToken } = (await boot.json()) as { csrf_token: string };
	const headers = { Accept: 'application/json', 'X-CSRF-Token': csrfToken };
	return (method: string, url: string, data?: object) => page.request.fetch(url, { method, headers, data });
}

async function data<T>(response: APIResponse): Promise<T> {
	expect(response.ok(), `${response.status()} ${await response.text()}`).toBe(true);
	return ((await response.json()) as { data: T }).data;
}

const reply = (route: Route, result: object) => route.fulfill({ json: { success: true, data: result } });

const when = '2026-12-07T04:30:00Z';

function importAnswer(id: string, over: Record<string, unknown> = {}) {
	return {
		connection_id: id,
		enabled: false,
		min_level: 7,
		keep_days: 30,
		backfill_hours: 0,
		reach_minutes: 60,
		state: 'off',
		reason: '',
		stalled_since_at: null,
		last_run_at: null,
		last_ok_at: null,
		start_at: null,
		live_at: null,
		read_up_to_at: null,
		lag_seconds: 0,
		last_error: '',
		request_count: 0,
		requests_per_poll_count: 2,
		page_size_count: 0,
		page_shape: '',
		sweep_started_at: null,
		reread_lag_seconds: 0,
		last_sweep_started_at: null,
		sweep_count: 0,
		imported_count: 0,
		collapsed_count: 0,
		about_neodesk_count: 0,
		unreadable_count: 0,
		skipped_foreign_count: 0,
		future_count: 0,
		late_count: 0,
		pruned_count: 0,
		capped_count: 0,
		expired_count: 0,
		unfit_count: 0,
		raised_count: 0,
		work_waiting_count: 0,
		work_failed_count: 0,
		pending_count: 0,
		row_count: 0,
		capped_at: null,
		...over
	};
}

function alertRow(id: number, over: Record<string, unknown> = {}) {
	return {
		id,
		connection_id: 'connection-1',
		connection_name: 'Endpoint lab',
		manager: 'wazuh-manager',
		alert_id: `1765000000.${id}`,
		occurred_at: when,
		first_at: when,
		last_at: when,
		alert_count: 1,
		imported_at: when,
		live: true,
		late: false,
		current_feed: true,
		agent_id: '001',
		agent_name: 'fixture-agent',
		device_id: '900100001',
		org_id: '',
		level: 10,
		rule_id: '5710',
		description: 'sshd: attempt to login using a non-existent user',
		groups: ['syslog', 'sshd', 'authentication_failed'],
		mitre_ids: ['T1110.001'],
		data: { srcip: '10.0.0.5', srcuser: 'admin' },
		about_neodesk: false,
		own_event: false,
		hidden_count: 0,
		raise_state: 'done',
		...over
	};
}

test('keeps the Wazuh alert import through a reload and says what one read did', async ({ page }) => {
	const call = await api(page);
	const { id } = await data<{ id: string }>(
		await call('POST', base, {
			name: `Alert import ${Date.now().toString(36)}`,
			api_url: 'https://wazuh.example.com:55000'
		})
	);
	const path = `${base}/${id}/alert-import`;
	let stored = importAnswer(id);
	const patches: object[] = [];
	let polls = 0;
	try {
		await page.route(`**${path}`, async (route) => {
			if (route.request().method() === 'PATCH') {
				const body = route.request().postDataJSON() as Record<string, unknown>;
				patches.push(body);
				stored = importAnswer(id, { ...stored, ...body, state: body.enabled ? 'waiting' : stored.state });
			}
			await reply(route, stored);
		});
		await page.route(`**${path}/poll`, async (route) => {
			polls += 1;
			// The run found two new alerts; the reader then stops on the indexer
			stored = importAnswer(id, {
				...stored,
				state: 'stalled',
				reason: 'The indexer answered the same page twice; the reader stays at its position.',
				stalled_since_at: when,
				last_run_at: when,
				read_up_to_at: when,
				imported_count: 2,
				row_count: 2
			});
			await reply(route, {
				connection_id: id,
				new_count: 2,
				collapsed_count: 0,
				duplicate_count: 1,
				late_count: 0,
				neodesk_count: 0,
				unreadable_count: 0,
				skipped_foreign_count: 0,
				future_count: 0,
				hidden_count: 0,
				handed_count: 2,
				raised_count: 1,
				unfit_count: 0,
				request_count: 2,
				caught_up: true,
				behind: false,
				raising: false,
				rechecked: false,
				swept: false,
				not_reading: '',
				stalled: '',
				duration_ms: 120,
				error: ''
			});
		});

		const settings = `${UI}/settings?tab=integrations&wazuhConnection=${id}#wazuh-section`;
		await page.goto(settings);
		const block = page.getByRole('region', { name: 'Alerts from Wazuh', exact: true });
		await expect(block.getByText('The import is off.', { exact: false })).toBeVisible();
		await expect(block.getByRole('button', { name: 'Read now' })).toHaveCount(0);

		// Outside the server's limits: refused on the field, nothing sent
		await block.getByLabel('Days kept').fill('400');
		await block.getByRole('button', { name: 'Save', exact: true }).click();
		await expect(block.getByText('Enter a whole number from 1 to 365.')).toBeVisible();
		expect(patches).toEqual([]);

		await block.getByLabel('Days kept').fill('14');
		await block.getByLabel('Lowest level').fill('3');
		await block.getByRole('checkbox', { name: 'Import alerts' }).check();
		await block.getByRole('button', { name: 'Save', exact: true }).click();
		const ask = page.getByRole('dialog', { name: 'Import alerts from this Wazuh?' });
		await expect(ask).toContainText('Alert rules of the type "Wazuh alert" can then raise NeoDesk alerts');
		await ask.getByRole('button', { name: 'Import alerts', exact: true }).click();
		await expect(block.getByText('The import is on.', { exact: false })).toBeVisible();
		expect(patches).toEqual([{ enabled: true, min_level: 3, keep_days: 14 }]);

		await page.reload();
		await expect(block.getByText('The import is on.', { exact: false })).toBeVisible();
		await expect(block.getByLabel('Lowest level')).toHaveValue('3');
		await expect(block.getByLabel('Days kept')).toHaveValue('14');
		await expect(block.getByRole('checkbox', { name: 'Import alerts' })).toBeChecked();
		await expectNoAxeViolations(page, '#wazuh-alert-import');

		await block.getByRole('button', { name: 'Read now' }).click();
		await expect(block.getByText('This read found everything up to now.')).toBeVisible();
		await expect(block.getByText('New', { exact: true })).toBeVisible();
		// The import's own numbers carry the same label as what this run did
		await expect(block.getByText('NeoDesk alerts raised', { exact: true }).first()).toBeVisible();
		await expect(block.getByText('The import has stopped', { exact: false })).toBeVisible();
		await expect(block.getByText('The indexer answered the same page twice', { exact: false })).toBeVisible();
		await expect(block.getByRole('link', { name: 'Show imported alerts' })).toHaveAttribute(
			'href',
			new RegExp(`/settings/wazuh/alerts\\?connection=${id}$`)
		);
		expect(polls).toBe(1);
		// What the run did goes with the next reload of the block
		await block.getByRole('button', { name: 'Refresh', exact: true }).click();
		await expect(block.getByText('This read found everything up to now.')).toHaveCount(0);
		await expect(block.getByText('The import has stopped', { exact: false })).toBeVisible();
	} finally {
		await call('DELETE', `${base}/${id}`);
	}
});

test("shows a device's Wazuh alerts, pages them only while open, and lists every imported alert", async ({
	page,
	browser,
	baseURL,
	browserName
}) => {
	test.skip(browserName !== 'chromium', 'exercises both account permissions and advances the Chromium clock');
	const device = '900100001';
	const detail = `/api/devices/${device}`;
	const securityPath = `${detail}/wazuh`;
	const listPath = `${securityPath}/alerts`;
	const requests: URL[] = [];
	const hostile = '<img src=x onerror=alert(1)>';
	async function enableTab(contextPage: Page) {
		await contextPage.route(
			(url) => url.pathname === detail,
			async (route) => {
				const response = await route.fetch();
				const answer = await response.json();
				if (answer.data) answer.data.agent_sync_enabled = true;
				await route.fulfill({ response, json: answer });
			}
		);
	}
	const bands = (low: number, medium: number, high: number, critical: number) => ({
		low_count: low,
		medium_count: medium,
		high_count: high,
		critical_count: critical
	});

	await enableTab(page);
	await page.clock.install({ time: new Date('2026-12-07T04:30:40Z') });
	await page.route(
		(url) => url.pathname === securityPath || url.pathname.startsWith(`${securityPath}/`),
		async (route) => {
			const url = new URL(route.request().url());
			requests.push(url);
			if (url.pathname === securityPath) {
				await reply(route, {
					device_id: device,
					agent_sync_enabled: true,
					agent_states: [],
					agents: [
						{
							agent_version: 'recorded-registration',
							connection_id: 'connection-1',
							connection_name: 'Endpoint lab',
							agent_id: '001',
							name: 'fixture-agent',
							os: { name: 'Ubuntu', platform: 'ubuntu', version: '24.04', arch: 'x86_64' },
							version: 'Wazuh v4.14.11',
							outdated: false,
							manager: false,
							status: 'active',
							last_keepalive_at: when,
							groups: ['default'],
							device_id: device,
							device_name: 'demo-reception-01',
							link_kind: 'manual',
							linked_by: '',
							gone_at: null,
							dashboard_url: '',
							state: null,
							alerts: {
								importing: true,
								last_day: bands(4, 2, 1, 0),
								last_week: bands(9, 5, 3, 1),
								total_count: 30
							}
						}
					]
				});
				return;
			}
			const offset = Number(url.searchParams.get('offset'));
			await reply(route, {
				alerts: offset
					? [alertRow(26, { rule_id: '5712', description: 'Second page alert' })]
					: [
							alertRow(1, {
								level: 15,
								description: hostile,
								alert_count: 4,
								first_at: '2026-12-07T04:20:00Z',
								data: { win: { eventdata: { targetUserName: '<script>x</script>' } } }
							}),
							alertRow(2, { raise_state: 'none', about_neodesk: true, own_event: true })
						],
				total_count: 30,
				offset,
				limit: 25
			});
		}
	);
	await page.goto(`${UI}/devices?open=${device}`);
	const panel = page.getByRole('dialog');
	await panel.getByRole('tab', { name: 'Security', exact: true }).click();
	const alerts = panel.getByRole('region', { name: 'Alerts', exact: true });
	const counts = alerts.getByRole('table', { name: 'Alerts by level' });
	await expect(counts.getByRole('row', { name: /^Critical/ }).getByRole('cell')).toHaveText(['0', '1']);
	await expect(counts.getByRole('row', { name: /^Low/ }).getByRole('cell')).toHaveText(['4', '9']);
	// The summary comes with the device's answer; the list is not asked for yet
	expect(requests.every((url) => url.pathname === securityPath)).toBe(true);

	await alerts.getByRole('button', { name: 'Show all' }).click();
	const first = panel.getByRole('listitem').filter({ hasText: hostile });
	await expect(first).toBeVisible();
	expect(requests.at(-1)?.pathname).toBe(listPath);
	expect(requests.at(-1)?.searchParams.get('connection_id')).toBe('connection-1');
	// The row says how often it repeated before it is opened
	await expect(first.locator('summary')).toContainText('4 times');
	await first.getByText(hostile, { exact: true }).click();
	await expect(first.locator('dd').getByText('4 times')).toBeVisible();
	await expect(first.getByText('Checked by the alert rules')).toBeVisible();
	await expect(first.getByText('T1110.001')).toBeVisible();
	await expect(first.locator('pre')).toContainText('"targetUserName": "<script>x</script>"');
	await expect(page.locator('img[src="x"]')).toHaveCount(0);
	const own = panel.getByRole('listitem').filter({ hasText: 'non-existent user' });
	await own.locator('summary').click();
	await expect(own).toContainText('Yes, an event of this server. It never raises a NeoDesk alert.');
	await expect(own).toContainText('Not for the alert rules');
	await expectNoAxeViolations(page, '.alerts-list');

	// Never polled while open
	const listCalls = () => requests.filter((url) => url.pathname === listPath).length;
	const before = listCalls();
	await page.clock.fastForward(65_000);
	await page.clock.runFor(1_000);
	expect(listCalls()).toBe(before);
	await panel.getByRole('button', { name: 'Next page', exact: true }).click();
	await expect(panel.getByText('Second page alert')).toBeVisible();
	expect(requests.at(-1)?.searchParams.get('offset')).toBe('25');
	await panel.getByLabel('Lowest level').fill('12');
	await panel.getByRole('button', { name: 'Apply filters' }).click();
	await expect.poll(() => requests.at(-1)?.searchParams.get('min_level')).toBe('12');
	expect(requests.at(-1)?.searchParams.get('offset')).toBe('0');
	await panel.getByRole('button', { name: 'Back to Security' }).click();
	await expect(alerts.getByRole('button', { name: 'Show all' })).toBeFocused();

	// Every imported alert, also of agents linked to no device
	const all: URL[] = [];
	await page.route('**/api/integrations/wazuh/alerts?*', async (route) => {
		const url = new URL(route.request().url());
		all.push(url);
		await reply(route, {
			alerts: [
				alertRow(1),
				alertRow(3, { device_id: '', agent_name: 'build-server', description: 'Unlinked agent alert' })
			],
			total_count: 2,
			offset: 0,
			limit: 25
		});
	});
	await page.goto(`${UI}/settings/wazuh/alerts`);
	await expect(page.getByText('also those of agents linked to no device', { exact: false })).toBeVisible();
	const unlinked = page.getByRole('listitem').filter({ hasText: 'Unlinked agent alert' });
	await unlinked.locator('summary').click();
	await expect(unlinked).toContainText('No device');
	await expectNoAxeViolations(page, '.wazuh-alerts');
	await page.getByLabel('Lowest level').fill('10');
	await page.getByLabel('Wazuh rule ID').fill('5710');
	await page.getByLabel('Device link').selectOption('no');
	await page.getByLabel('About NeoDesk events').selectOption('no');
	await page.getByRole('button', { name: 'Apply filters' }).click();
	await expect(page).toHaveURL(/min_level=10/);
	await expect
		.poll(() => Object.fromEntries(all.at(-1)?.searchParams ?? []))
		.toMatchObject({ min_level: '10', rule_id: '5710', linked: 'no', about_neodesk: 'no', offset: '0' });
	await page.reload();
	await expect(page.getByLabel('Wazuh rule ID')).toHaveValue('5710');
	const linked = page.getByRole('listitem').filter({ hasText: 'non-existent user' });
	await linked.locator('summary').click();
	await linked.getByRole('button', { name: device }).click();
	await expect(page.getByRole('dialog').getByRole('tab', { name: 'Security', selected: true })).toBeVisible();

	// Without device.security_view: no tab, and no request to the alert routes, also after a poll
	const operator = await browser.newContext({ baseURL, storageState: authFile('operator') });
	try {
		const restricted = await operator.newPage();
		await enableTab(restricted);
		await restricted.clock.install();
		const asked: string[] = [];
		restricted.on('request', (request) => {
			const p = new URL(request.url()).pathname;
			if (p.includes('/wazuh/alert') || p.startsWith(securityPath)) asked.push(request.url());
		});
		await restricted.goto(`${UI}/devices?open=${device}`);
		await expect(
			restricted.getByRole('dialog').getByRole('tab', { name: 'Overview', exact: true })
		).toBeVisible();
		const polled = restricted.waitForResponse((response) => new URL(response.url()).pathname === detail);
		await restricted.clock.fastForward(65_000);
		await polled;
		await restricted.clock.runFor(1_000);
		await expect(restricted.getByRole('tab', { name: 'Security', exact: true })).toHaveCount(0);
		await restricted.goto(`${UI}/`);
		await expect(restricted.getByRole('main')).toBeVisible();
		await restricted.clock.fastForward(35_000);
		await restricted.clock.runFor(1_000);
		expect(asked).toEqual([]);
	} finally {
		await operator.close();
	}
});

test('saves an alert rule of the type "Wazuh alert" and keeps it editable when no import runs', async ({
	page
}) => {
	const call = await api(page);
	let importing = true;
	await page.route('**/api/server/status', async (route) => {
		const response = await route.fetch();
		const answer = await response.json();
		if (answer.data) answer.data.wazuh_alert_import = importing;
		await route.fulfill({ response, json: answer });
	});
	const name = `Wazuh brute force ${Date.now().toString(36)}`;
	let ruleId = '';
	try {
		await page.goto(`${UI}/automation`);
		await page.getByRole('button', { name: 'Create rule' }).first().click();
		const sheet = page.locator('.rule-sheet');
		await sheet.getByLabel('Rule name').fill(name);
		const condition = sheet.getByLabel('Condition', { exact: true });
		await expect(condition.locator('option', { hasText: 'Wazuh alert' })).toHaveCount(1);
		await condition.selectOption({ label: 'Wazuh alert' });
		await expect(sheet.getByLabel('Threshold')).toBeHidden();
		await expect(sheet.getByText('Checked each time NeoDesk reads alerts from Wazuh.')).toBeVisible();
		await sheet.getByLabel('Lowest level').fill('10');
		await sheet.getByLabel('Rule groups').fill('authentication_failed, sshd');
		await sheet.getByLabel('Wazuh rule IDs').fill('5710, nope');
		await sheet.getByRole('checkbox', { name: 'Also alerts of agents linked to no device' }).check();
		await sheet.getByRole('checkbox', { name: 'Open a ticket' }).check();
		await expect(
			sheet.getByText("Alerts about this server's own events never raise a NeoDesk alert", { exact: false })
		).toBeVisible();
		await sheet.getByLabel('Most alerts an hour').fill('20');
		await sheet.getByRole('button', { name: 'Create rule' }).click();
		await expect(sheet.getByText('"nope" is not a valid entry.')).toBeVisible();
		await sheet.getByLabel('Wazuh rule IDs').fill('5710');
		const made = page.waitForResponse(
			(r) => r.request().method() === 'POST' && r.url().endsWith('/api/automation/rules')
		);
		await sheet.getByRole('button', { name: 'Create rule' }).click();
		const answer = await made;
		expect(answer.ok()).toBe(true);
		ruleId = String(((await answer.json()) as { rule: { id: number } }).rule.id);
		await expect(sheet).toBeHidden();

		const listed = (await (await call('GET', '/api/automation/rules')).json()) as {
			rules: {
				id: number;
				condition_type: string;
				condition_op: string;
				condition_value: number;
				wazuh: object;
			}[];
		};
		const rules = listed.rules;
		const saved = rules.find((r) => String(r.id) === ruleId);
		expect(saved).toMatchObject({
			condition_type: 'wazuh_alert',
			condition_op: 'gte',
			condition_value: 10,
			wazuh: {
				min_level: 10,
				groups: ['authentication_failed', 'sshd'],
				rule_ids: ['5710'],
				unlinked: true,
				open_ticket: true,
				neodesk_events: false,
				brake_per_hour_count: 20
			}
		});

		// No connection imports now: the rule stays editable and says it raises nothing
		importing = false;
		await page.reload();
		await page.getByRole('row').filter({ hasText: name }).click();
		await expect(sheet.getByLabel('Condition', { exact: true })).toHaveValue('wazuh_alert');
		await expect(
			sheet.getByText('This rule raises nothing until an import is switched on.', { exact: false })
		).toBeVisible();
		await expect(sheet.getByLabel('Rule groups')).toHaveValue('authentication_failed, sshd');
		await expect(sheet.getByLabel('Most alerts an hour')).toHaveValue('20');
		await sheet.getByRole('button', { name: 'Cancel' }).click();

		// A new rule isn't offered the type then
		await page.getByRole('button', { name: 'Create rule' }).first().click();
		await expect(
			sheet.getByLabel('Condition', { exact: true }).locator('option', { hasText: 'Wazuh alert' })
		).toHaveCount(0);
	} finally {
		if (ruleId) await call('DELETE', `/api/automation/rules/${ruleId}`);
	}
});

test('says what the first real run showed in English in German, and reads the import state again after the agents sync changes', async ({
	page,
	baseURL,
	browserName
}) => {
	test.skip(browserName !== 'chromium', 'one language run is enough');
	await page
		.context()
		.addCookies([{ name: 'neodesk_lang', value: 'de', domain: new URL(baseURL!).hostname, path: '/' }]);
	await page.addInitScript(() => localStorage.setItem('neodesk_lang', 'de'));
	const strings = await page.request.fetch('/api/console/strings/de');
	const words = (await strings.json()) as Record<string, Record<string, string>>;
	const w = (key: string) => {
		const [section, label] = key.split('.') as [string, string];
		const value = words[section]?.[label];
		if (!value) throw new Error(`Missing de string ${key}`);
		return value;
	};
	const call = await api(page);
	const { id } = await data<{ id: string }>(
		await call('POST', base, {
			name: `Alerts in German ${Date.now().toString(36)}`,
			api_url: 'https://wazuh.example.com:55000',
			sync: { agents: true }
		})
	);
	const path = `${base}/${id}/alert-import`;
	let agentsOn = true;
	let reads = 0;
	try {
		await page.route(`**${path}`, async (route) => {
			reads += 1;
			await reply(
				route,
				agentsOn
					? importAnswer(id, {
							enabled: true,
							state: 'ok',
							last_run_at: when,
							read_up_to_at: '2026-12-07T04:18:00Z',
							lag_seconds: 14,
							row_count: 3,
							imported_count: 11,
							capped_at: '2026-12-07T03:00:00Z'
						})
					: importAnswer(id, { enabled: true, state: 'no_agents', row_count: 3 })
			);
		});
		await page.route(`**${base}/${id}`, async (route) => {
			const body = route.request().postDataJSON() as { sync?: { agents?: boolean } } | null;
			if (route.request().method() === 'PATCH' && body?.sync?.agents === false) agentsOn = false;
			await route.continue();
		});
		await page.goto(`${UI}/settings?tab=integrations&wazuhConnection=${id}#wazuh-section`);
		const block = page.getByRole('region', { name: w('wazuh_alerts.title'), exact: true });
		// Caught up, the position isn't a delay next to the lag
		await expect(block.getByText(w('wazuh_alerts.state_ok'))).toBeVisible();
		await expect(block.getByText(w('wazuh_alerts.nothing_newer').split('{time}')[0]!.trim())).toBeVisible();
		await expect(
			block.getByText(w('wazuh_alerts.capped').split('{time}')[0]!.trim(), { exact: false })
		).toBeVisible();
		// Days kept names the cap, in the reader's number format
		await expect(block.getByLabel(w('wazuh_alerts.keep_days'))).toHaveAccessibleDescription(/200[.,]000/);

		// The agents sync switched off in the block above: the import block
		// reads its state again and says what is the case now
		const before = reads;
		const agents = page.getByRole('region', { name: w('wazuh_agents.agents'), exact: true });
		await agents.getByRole('checkbox', { name: w('wazuh_agents.sync') }).uncheck();
		await agents.getByRole('button', { name: w('actions.save'), exact: true }).click();
		await expect(block.getByText(w('wazuh_alerts.state_no_agents'))).toBeVisible();
		expect(reads).toBeGreaterThan(before);
	} finally {
		await call('DELETE', `${base}/${id}`);
	}

	// A device's rows: the count without opening, the one reason a row is
	// not for the rules, and the cooldown that held a row back
	const device = '900100001';
	const securityPath = `/api/devices/${device}/wazuh`;
	await page.route(
		(url) => url.pathname === `/api/devices/${device}`,
		async (route) => {
			const response = await route.fetch();
			const answer = await response.json();
			if (answer.data) answer.data.agent_sync_enabled = true;
			await route.fulfill({ response, json: answer });
		}
	);
	await page.route(
		(url) => url.pathname === securityPath || url.pathname.startsWith(`${securityPath}/`),
		async (route) => {
			const url = new URL(route.request().url());
			if (url.pathname === securityPath) {
				await reply(route, {
					device_id: device,
					agent_sync_enabled: true,
					agent_states: [],
					agents: [
						{
							agent_version: 'recorded-registration',
							connection_id: 'connection-1',
							connection_name: 'Endpoint lab',
							agent_id: '001',
							name: 'fixture-agent',
							os: { name: 'Ubuntu', platform: 'ubuntu', version: '24.04', arch: 'x86_64' },
							version: 'Wazuh v4.14.11',
							outdated: false,
							manager: false,
							status: 'active',
							last_keepalive_at: when,
							groups: ['default'],
							device_id: device,
							device_name: 'demo-reception-01',
							link_kind: 'manual',
							linked_by: '',
							gone_at: null,
							dashboard_url: '',
							state: {
								vulnerabilities_state: 'sync_disabled',
								vulnerabilities_at: null,
								vulnerabilities: null,
								sca_state: 'no_scan',
								sca_at: when,
								sca_next_at: '2026-12-07T05:30:00Z',
								sca: { score: null, last_scan_at: null, policies: [], policies_truncated: false },
								inventory_state: 'sync_disabled',
								inventory_at: null,
								inventory: null
							},
							alerts: {
								importing: true,
								last_day: { low_count: 9, medium_count: 0, high_count: 1, critical_count: 0 },
								last_week: { low_count: 9, medium_count: 0, high_count: 1, critical_count: 0 },
								total_count: 2
							}
						}
					]
				});
				return;
			}
			await reply(route, {
				alerts: [
					alertRow(1, { level: 5, alert_count: 9, first_at: '2026-12-07T04:29:50Z' }),
					alertRow(2, {
						rule_id: '5712',
						level: 10,
						description: 'sshd: brute force trying to get access to the system',
						held_back: { rule_name: 'Wazuh alert of level 12 or higher', after_ms: 4000 }
					}),
					alertRow(3, {
						raise_state: 'none',
						about_neodesk: true,
						own_event: true,
						description: 'NeoDesk: own event'
					}),
					// One rule raised an alert from it while another was in its cooldown
					alertRow(4, {
						level: 12,
						description: 'Raised by the server rule',
						raised_by: 'Wazuh alert of level 12 or higher',
						held_back: null
					})
				],
				total_count: 4,
				offset: 0,
				limit: 25
			});
		}
	);
	await page.goto(`${UI}/devices?open=${device}`);
	const panel = page.getByRole('dialog');
	await panel.getByRole('tab', { name: w('wazuh_agents.security'), exact: true }).click();
	await expect(panel.getByText(w('wazuh_state.sca_no_scan_next').split('{time}')[0]!.trim())).toBeVisible();
	await panel
		.getByRole('button', { name: w('wazuh_state.show_all') })
		.first()
		.click();
	const many = panel.getByRole('listitem').filter({ hasText: 'non-existent user' });
	await expect(many.locator('summary')).toContainText('9-mal');
	const held = panel.getByRole('listitem').filter({ hasText: 'brute force' });
	await held.locator('summary').click();
	await expect(held).toContainText(w('wazuh_alerts.held_back').split(':')[0]!);
	await expect(held).toContainText('Wazuh-Alarm ab Stufe 12');
	const own = panel.getByRole('listitem').filter({ hasText: 'NeoDesk: own event' });
	await own.locator('summary').click();
	await expect(own).toContainText(w('wazuh_alerts.raise_none_own'));
	const raised = panel.getByRole('listitem').filter({ hasText: 'Raised by the server rule' });
	await raised.locator('summary').click();
	await expect(raised).toContainText('NeoDesk-Alarm ausgelöst von Wazuh-Alarm ab Stufe 12');
	await expect(raised).not.toContainText(w('wazuh_alerts.held_back').split(':')[0]!);

	// The rule the server made and an alert raised from Wazuh, in German
	await page.route('**/api/automation/rules', (route) =>
		route.request().method() === 'GET'
			? route.fulfill({
					json: {
						success: true,
						data: [
							{
								id: 41,
								name: 'Wazuh alert of level 12 or higher',
								description: 'Made when the first Wazuh connection started reading alerts.',
								enabled: true,
								condition_type: 'wazuh_alert',
								condition_op: 'gte',
								condition_value: 12,
								severity: 'critical',
								scope_device_id: null,
								cooldown_seconds: 900,
								notify_emails: '',
								condition_field: null,
								created_by: 'system',
								created_at: when
							}
						]
					}
				})
			: route.continue()
	);
	await page.route(
		(url) => url.pathname === '/api/automation/alerts',
		(route) =>
			route.fulfill({
				json: {
					success: true,
					data:
						new URL(route.request().url()).searchParams.get('held') === 'only'
							? []
							: [
									{
										id: 6,
										rule_id: '41',
										rule_name: 'Wazuh alert of level 12 or higher',
										device_id: '523280558',
										severity: 'critical',
										message:
											'Wazuh alert of level 12 or higher: Wazuh rule 5712, level 12, on ndlab-linux (523280558): sshd: brute force',
										measured_value: 0,
										triggered_at: when,
										acknowledged: false,
										acknowledged_by: '',
										acknowledged_at: '',
										held_by: '',
										held_window_id: '',
										quiet: false,
										reading: {
											kind: 'wazuh',
											wazuh_rule: '5712',
											level: 12,
											device: 'ndlab-linux (523280558)',
											description: 'sshd: brute force'
										}
									}
								]
				}
			})
	);
	await page.goto(`${UI}/automation`);
	await expect(page.getByText('Wazuh-Alarm ab Stufe 12').first()).toBeVisible();
	await expect(
		page.getByText('Angelegt, als die erste Wazuh-Verbindung begann, Alarme zu lesen.')
	).toBeVisible();
	await page.goto(`${UI}/automation?tab=alerts`);
	await expect(
		page.getByText('Wazuh-Regel 5712, Stufe 12, auf ndlab-linux (523280558): sshd: brute force')
	).toBeVisible();
	await expect(page.getByText('Wazuh rule 5712')).toHaveCount(0);
});
