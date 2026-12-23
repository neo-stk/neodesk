import type { APIResponse, Locator, Page, Route } from '@playwright/test';
import { expect, expectNoAxeViolations, test } from './fixtures.ts';
import { authFile, UI } from './roles.ts';
import { ownAddresses } from './sinks.ts';
import { wazuhFixture } from './wazuh-fixture.ts';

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

test('creates a Wazuh connection, reports failed and repeated tests, and enables file delivery', async ({
	page,
	browserName
}) => {
	// Only one connection on the stack can claim the events file.
	test.skip(browserName !== 'chromium', 'claims the shared event file once');
	test.setTimeout(110_000);
	const call = await api(page);
	const hosts = ownAddresses();
	const candidates = hosts.slice(0, process.env.E2E_CALLBACK_HOST ? 1 : 6);
	expect(hosts.length, 'the stack needs a callback host for the HTTPS fixture').toBeGreaterThan(0);
	const sink = await wazuhFixture(hosts);
	const name = `Wazuh office ${Date.now().toString(36)}`;
	const credentials = { ...sink.credentials, ca_certs: sink.cert };
	let host: string | undefined;
	try {
		// Choose an address the stack can reach, as for other outgoing integrations.
		for (const candidate of candidates) {
			const probe = await data<{ id: string }>(
				await call('POST', base, {
					name: 'Wazuh fixture probe',
					api_url: `https://${candidate}:${sink.port}`,
					...credentials
				})
			);
			try {
				const result = await data<{ stages: { id: string; state: string }[] }>(
					await call('POST', `${base}/${probe.id}/test`, {})
				);
				if (result.stages.some((stage) => stage.id === 'api.login' && stage.state === 'ok')) {
					host = candidate;
					break;
				}
			} finally {
				await call('DELETE', `${base}/${probe.id}`);
			}
		}
		expect(host, 'the stack must reach the HTTPS Wazuh fixture').toBeDefined();

		await page.setViewportSize({ width: 390, height: 844 });
		await page.goto(`${UI}/settings?tab=integrations#wazuh-section`);
		const section = page.getByRole('region', { name: 'Wazuh', exact: true });
		const add = section.getByRole('button', { name: 'Add Wazuh connection' });
		await expect(add).toBeEnabled();
		await add.focus();
		await page.keyboard.press('Enter');

		const create = page.getByRole('dialog', { name: 'Add Wazuh connection' });
		await expect(create.getByLabel('Name', { exact: true })).toBeFocused();
		await create.getByLabel('Name', { exact: true }).fill(name);
		await create.getByLabel('API address', { exact: true }).fill(`https://${host}:${sink.port}`);
		await create.getByLabel('CA certificates').fill(sink.cert);
		await create.getByRole('radio', { name: 'I created them myself' }).check();
		await create.getByLabel('API user', { exact: true }).fill(credentials.api_user);
		await create.getByLabel('API password', { exact: true }).fill(credentials.api_password);
		await expectNoAxeViolations(page, '.sheet');
		await create.getByRole('button', { name: 'Save', exact: true }).click();

		const detail = page.getByRole('dialog', { name, exact: true });
		await expect(detail).toBeVisible();
		const run = detail.getByRole('button', { name: 'Test connection' });
		await run.click();
		await expect(detail.getByRole('heading', { name: 'Missing permissions' })).toBeVisible();
		await expect(detail.getByText('agent:id:007', { exact: true })).toBeVisible();
		await expect(detail.getByText('API certificate', { exact: true })).toBeVisible();
		await expect(detail.getByText('API sign-in', { exact: true })).toBeVisible();
		await expect(detail.getByText('Connection test failed', { exact: true })).toBeVisible();
		await expectNoAxeViolations(page, '.sheet');

		sink.allowAgentRead();
		await run.click();
		await expect(detail.getByText('Connection test passed', { exact: true })).toBeVisible();
		await expect(detail.getByRole('heading', { name: 'Missing permissions' })).toHaveCount(0);

		const events = detail.getByRole('region', { name: 'Events to Wazuh', exact: true });
		const fileMode = events.getByRole('radio', { name: 'File', exact: true });
		await expect(fileMode).toBeChecked();
		await fileMode.focus();
		await page.keyboard.press('ArrowDown');
		await expect(events.getByRole('radio', { name: 'API', exact: true })).toBeChecked();
		await page.keyboard.press('ArrowUp');
		await expect(fileMode).toBeChecked();
		await events.getByRole('checkbox', { name: 'Send events to Wazuh', exact: true }).check();
		await events.getByRole('button', { name: 'Save event settings' }).click();
		await expect(events.getByText('Saved', { exact: true })).toBeVisible();
		await expect(events.getByText(/wazuh[\\/]neodesk\.json$/)).toBeVisible();
		await expect(events.getByRole('button', { name: 'Copy Event file path' })).toBeVisible();
		await expect(events.getByRole('button', { name: 'Copy Agent configuration' })).toBeVisible();
		await expectNoAxeViolations(page, '.sheet');
		expect(await detail.evaluate((sheet) => sheet.scrollWidth <= sheet.clientWidth)).toBe(true);
		expect(await detail.locator('.sheet-body').evaluate((body) => body.scrollWidth <= body.clientWidth)).toBe(
			true
		);
		await page.emulateMedia({ colorScheme: 'dark' });
		await expectNoAxeViolations(page, '.sheet');

		await events.getByRole('button', { name: 'Send a test event' }).click();
		await expect(events.getByText('Waiting for the test event', { exact: true })).toBeVisible();
		await expect(events.getByText('Arrival could not be checked', { exact: true })).toBeVisible({
			timeout: 20000
		});

		await page.keyboard.press('Escape');
		await expect(detail).toHaveCount(0);
		const row = section.getByRole('button', { name: new RegExp(name) });
		await expect(row.getByText('Sending events (File)')).toBeVisible();
		expect(
			await section.locator('.connections').evaluate((list) => list.scrollWidth <= list.clientWidth)
		).toBe(true);
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
		await row.click();
		await expect(detail.getByText('Connection test passed', { exact: true })).toBeVisible();
		await expect(detail.getByText('The connection changed during the test.', { exact: false })).toHaveCount(
			0
		);
	} finally {
		try {
			const list = await data<{ connections: { name: string; id: string }[] }>(await call('GET', base));
			for (const row of list.connections.filter((connection) => connection.name === name)) {
				await call('DELETE', `${base}/${row.id}`);
			}
		} finally {
			await sink.close();
		}
	}
});

test.describe('Wazuh connection permission', () => {
	test.use({ role: 'viewer' });

	test('hides the section and refuses the API without server settings permission', async ({ page }) => {
		await page.goto(`${UI}/settings?tab=integrations`);
		await expect(page.getByRole('button', { name: 'Add Wazuh connection' })).toHaveCount(0);
		await expect(page.getByRole('region', { name: 'Wazuh', exact: true })).toHaveCount(0);
		const response = await page.request.fetch(base, { headers: { Accept: 'application/json' } });
		expect(response.status()).toBe(403);
	});
});

test('follows a Wazuh pack run through a reload and links the event result to the pack', async ({
	page,
	problems
}) => {
	problems.allow.push(/http 409: POST .*\/pack\/install$/, /status of 409/);
	const call = await api(page);
	const name = `Pack manager ${Date.now().toString(36)}`;
	const { id } = await data<{ id: string }>(
		await call('POST', base, {
			name,
			api_url: 'https://wazuh.example.com:55000'
		})
	);
	const path = `${base}/${id}/pack`;
	const declarations = '<list>etc/lists/neodesk-work-hours</list>';
	const run = {
		id: 'one',
		operation: 'install',
		stage: 'validate',
		result: '',
		stages: [
			{ id: 'upload', state: 'ok', message: 'Uploaded the pack files.' },
			{ id: 'declare', state: 'waiting', message: 'Add the missing list declarations.' },
			{ id: 'restore', state: 'waiting', message: 'Wazuh refused requests for a while.' }
		],
		restored: false,
		to_restore: [],
		error: ''
	};
	const pack = {
		shipped: { version: 12, files: ['0011-neodesk_rules.xml', 'neodesk-work-hours'] },
		reload: 'reload',
		restart: null,
		cluster: false,
		interrupted: false,
		update_available: false
	};
	let started = false;
	let complete = false;
	let refused = false;
	let reads = 0;
	await page.route(`**${path}`, async (route) => {
		reads++;
		await route.fulfill({
			json: {
				success: true,
				data: {
					...pack,
					running: started && !complete,
					installed: complete
						? {
								version: 12,
								files: [],
								partial: ['0012-neodesk_correlation.xml'],
								missing_lists: ['neodesk-work-hours'],
								installed_at: '2026-12-06T09:00:00.000Z',
								installed_by: ''
							}
						: null,
					run: started ? { ...run, result: complete ? 'partial' : '' } : null
				}
			}
		});
	});
	await page.route(`**${path}/install`, async (route) => {
		if (!refused) {
			refused = true;
			await route.fulfill({
				status: 409,
				json: { success: false, code: 'pack_busy', error: 'Another pack run is in progress.' }
			});
			return;
		}
		started = true;
		await route.fulfill({ status: 202, json: { success: true, data: run } });
	});
	await page.route(`**${base}/${id}/events`, async (route) => {
		const response = await page.request.fetch(route.request().url(), {
			headers: { Accept: 'application/json' }
		});
		const body = await response.json();
		body.data.last_loopback = {
			state: 'not_found',
			stage: 'pipeline',
			message: 'The test event did not arrive.',
			delay_seconds: 0
		};
		await route.fulfill({ response, json: body });
	});
	try {
		await page.clock.install();
		await page.goto(`${UI}/settings?tab=integrations#wazuh-section`);
		await page.getByRole('button', { name: new RegExp(name) }).click();
		const region = page.getByRole('region', { name: 'Wazuh content pack' });
		const install = region.getByRole('button', { name: 'Install pack', exact: true });
		const confirm = page.getByRole('dialog', { name: 'Install pack', exact: true });
		await expect(install).toBeVisible();
		await install.click();
		await expect(confirm).toContainText('0011-neodesk_rules.xml');
		await expect(confirm).toContainText('analysisd');
		await expectNoAxeViolations(page, '.modal');
		await confirm.getByRole('button', { name: 'Install pack', exact: true }).click();
		await expect(region.getByText('Another pack run is in progress.')).toBeVisible();

		await install.click();
		await confirm.getByRole('button', { name: 'Install pack', exact: true }).click();
		await expect(region.getByText('Validating the configuration', { exact: true })).toBeVisible();
		await expect(region.getByText('Uploaded the pack files.')).toBeVisible();
		await expect(region.getByText('Waiting for you', { exact: true })).toBeVisible();
		await expect(region.getByText('Waiting', { exact: true })).toBeVisible();
		await expect(install).toHaveCount(0);

		await page.reload();
		await expect(region.getByText('Validating the configuration', { exact: true })).toBeVisible();
		complete = true;
		await expect(region.locator('pre')).toHaveText(declarations);
		await expect(region.getByRole('button', { name: 'Copy list declarations' })).toBeVisible();
		await expect(region.getByRole('button', { name: 'Install again' })).toBeVisible();
		await page.getByRole('link', { name: 'Open the Wazuh content pack' }).click();
		await expect(region).toBeFocused();
		await expectNoAxeViolations(page, '.sheet');

		// Prove the fake clock controls the poll before exercising teardown.
		const readWhileOpen = page.waitForResponse((response) => response.url().endsWith(path));
		await page.clock.fastForward(31_000);
		await readWhileOpen;

		await page.getByRole('button', { name: 'Close', exact: true }).last().click();
		await expect(region).toHaveCount(0);
		const readsAtClose = reads;
		const readAfterClose = page.waitForRequest((request) => request.url().endsWith(path), { timeout: 1_500 });
		await Promise.all([expect(readAfterClose).rejects.toThrow('Timeout'), page.clock.fastForward(31_000)]);
		expect(reads).toBe(readsAtClose);
	} finally {
		await call('DELETE', `${base}/${id}`);
	}
});

test('reviews a Wazuh agent suggestion and shows the linked agent only with the security permission', async ({
	page,
	browser,
	browserName,
	baseURL,
	problems
}) => {
	test.skip(
		browserName !== 'chromium',
		'the Wazuh agent sync exercises both account permissions in Chromium'
	);
	test.setTimeout(90_000);
	problems.allow.push(/http 409: DELETE .*\/agents\/002\/link\?agent_version=/, /status of 409/);
	const device = '900100001';
	const hosts = ownAddresses();
	const sink = await wazuhFixture(hosts, device);
	const call = await api(page);
	let connection = '';
	let syncError = '';
	try {
		for (const host of hosts.slice(0, process.env.E2E_CALLBACK_HOST ? 1 : 6)) {
			const { id } = await data<{ id: string }>(
				await call('POST', base, {
					name: 'Endpoint lab',
					api_url: `https://${host}:${sink.port}`,
					...sink.credentials,
					ca_certs: sink.cert,
					sync: { agents: true }
				})
			);
			connection = id;
			const sync = await data<{ complete: boolean; error: string }>(
				await call('POST', `${base}/${id}/sync`, {})
			);
			if (sync.complete && !sync.error) break;
			syncError = sync.error;
			await call('DELETE', `${base}/${id}`);
			connection = '';
		}
		expect(connection, `the stack must reach the HTTPS Wazuh fixture (${syncError})`).not.toBe('');

		await page.goto(`${UI}/devices?open=${device}`);
		const panel = page.getByRole('dialog');
		await panel.getByRole('tab', { name: 'Security', exact: true }).click();
		await expect(panel.getByText('This device has no linked Wazuh agent.')).toBeVisible();
		await panel.getByRole('link', { name: 'Review suggestions for this device' }).click();
		await page.getByLabel('Wazuh connection', { exact: true }).selectOption(connection);
		const suggestion = page.getByRole('row').filter({ hasText: 'pc-label-02' });
		await expect(suggestion).toContainText('Whoever administers that computer can set the label.');
		const selectPage = page.getByRole('checkbox', { name: 'Select all suggestions on this page' });
		await selectPage.focus();
		await page.keyboard.press('Space');
		await page.getByRole('button', { name: 'Confirm selected', exact: true }).click();
		await expect(page.getByText('1 link confirmed')).toBeVisible();

		await page.goto(`${UI}/devices?open=${device}`);
		await panel.getByRole('tab', { name: 'Security', exact: true }).click();
		await expect(panel.getByRole('heading', { name: 'pc-label-02' })).toBeVisible();
		await expect(panel.getByText('Connected', { exact: true })).toBeVisible();
		await expect(panel.getByText('Confirmed suggestion')).toBeVisible();

		await page.goto(`${UI}/settings/wazuh?connection=${connection}`);
		const agents = page.getByRole('table', { name: 'Wazuh agents' });
		await expect(
			agents.getByRole('button', { name: 'Link device to pc-label-01', exact: true })
		).toBeVisible();
		await expectNoAxeViolations(page, '.wazuh-list');
		await agents.getByRole('button', { name: 'Unlink pc-label-02', exact: true }).click();
		const unlink = page.getByRole('dialog', { name: 'Unlink pc-label-02 from its device?' });
		const linkPath = `${base}/${connection}/agents/002/link`;
		await data(await call('DELETE', linkPath));
		await data(await call('PUT', linkPath, { device_id: '900100003' }));
		await unlink.getByRole('button', { name: 'Unlink', exact: true }).click();
		await expect(page.getByText('This changed meanwhile.', { exact: false })).toBeVisible();
		await expect(agents.getByRole('row').filter({ hasText: 'pc-label-02' })).toContainText(
			'demo-accounts-01'
		);
		await data(await call('DELETE', linkPath));
		await data(await call('PUT', linkPath, { device_id: device }));
		await data(await call('PUT', `${base}/${connection}/agents/001/link`, { device_id: '900100002' }));
		await data(await call('POST', `${base}/${connection}/fields`, {}));
		await page.goto(`${UI}/settings?tab=integrations&wazuhConnection=${connection}#wazuh-section`);
		const settings = page.getByRole('region', { name: 'Wazuh agents', exact: true });
		await settings.getByLabel('Wazuh agent group').fill('another-group');
		await settings.getByRole('button', { name: 'Save', exact: true }).click();
		const change = page.getByRole('dialog', { name: 'Change the Wazuh agent group?' });
		await expect(change.getByText(/confirm links again/)).toBeVisible();
		await change.getByRole('button', { name: 'Cancel', exact: true }).click();

		let bookmark = '';
		for (const [preset, name] of [
			['Wazuh agent disconnected', 'demo-reception-02'],
			['No Wazuh agent', 'demo-accounts-01']
		]) {
			await page.goto(`${UI}/devices`);
			const presets = page.getByRole('button', { name: 'Wazuh agent', exact: true });
			await expect(presets).toBeVisible();
			await presets.click();
			await page.getByRole('menuitem', { name: preset, exact: true }).click();
			await expect(page.getByRole('row').filter({ hasText: name })).toBeVisible();
			await expect(page.getByRole('row').filter({ hasText: 'demo-reception-01' })).toHaveCount(0);
			bookmark = page.url();
		}
		await data(await call('PATCH', `${base}/${connection}`, { sync: { agents: false } }));
		await page.goto(bookmark);
		const unavailable = page.getByText('The Wazuh filter is unavailable. Devices are shown without it.');
		await expect(unavailable).toBeVisible();
		await expect(page.getByRole('button', { name: 'Wazuh agent', exact: true })).toHaveCount(0);
		await expect(page.getByRole('row').filter({ hasText: 'demo-reception-01' })).toBeVisible();

		await data(await call('PATCH', `${base}/${connection}`, { sync: { agents: true } }));
		await data(await call('DELETE', `${base}/${connection}/fields`));
		await page.reload();
		await expect(unavailable).toBeVisible();
		await expect(page.getByRole('button', { name: 'Wazuh agent', exact: true })).toHaveCount(0);
		await expect(page.getByRole('row').filter({ hasText: 'demo-reception-01' })).toBeVisible();

		const operator = await browser.newContext({ baseURL, storageState: authFile('operator') });
		try {
			const restricted = await operator.newPage();
			await restricted.clock.install();
			const requests: string[] = [];
			restricted.on('request', (request) => {
				if (new URL(request.url()).pathname === `/api/devices/${device}/wazuh`) requests.push(request.url());
			});
			await restricted.goto(`${UI}/devices?open=${device}`);
			await expect(
				restricted.getByRole('dialog').getByRole('tab', { name: 'Overview', exact: true })
			).toBeVisible();
			const polled = restricted.waitForResponse(
				(response) => new URL(response.url()).pathname === `/api/devices/${device}`
			);
			await restricted.clock.fastForward(65_000);
			await polled;
			await restricted.clock.runFor(1_000);
			await expect(restricted.getByRole('tab', { name: 'Security', exact: true })).toHaveCount(0);
			expect(requests).toEqual([]);
		} finally {
			await operator.close();
		}
	} finally {
		try {
			if (connection) await call('DELETE', `${base}/${connection}`);
		} finally {
			await sink.close();
		}
	}
});

test('reads Wazuh device state and pages only while a list is open', async ({
	page,
	browser,
	baseURL,
	browserName
}) => {
	test.skip(browserName !== 'chromium', 'exercises both account permissions and advances the Chromium clock');
	const device = '900100001';
	const detail = `/api/devices/${device}`;
	const securityPath = `${detail}/wazuh`;
	const finding = {
		id: 'GHSA-recorded-001',
		score: 9.8,
		severity: 'critical',
		package_name: '<img src=x onerror=alert(1)>',
		package_version: '3.12.3',
		detected_at: '2026-12-06T23:32:00Z',
		reference_urls: ['https://example.test/advisory', 'javascript:alert(1)']
	};
	const when = '2026-12-07T04:30:00Z';
	const requests: URL[] = [];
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

	await enableTab(page);
	await page.clock.install({ time: new Date('2026-12-07T04:30:40Z') });
	await page.route(
		(url) => url.pathname === securityPath || url.pathname.startsWith(`${securityPath}/`),
		async (route) => {
			const url = new URL(route.request().url());
			requests.push(url);
			if (url.pathname === securityPath) {
				await route.fulfill({
					json: {
						success: true,
						data: {
							agent_sync_enabled: true,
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
										vulnerabilities_state: 'available',
										vulnerabilities_at: when,
										vulnerabilities: {
											critical: 26,
											high: 0,
											medium: 0,
											low: 0,
											worst_cve: finding,
											last_detection_at: when
										},
										sca_state: 'available',
										sca_at: when,
										sca: {
											score: 51.58,
											last_scan_at: when,
											policies_truncated: false,
											policies: [
												{
													id: 'cis_ubuntu24-04',
													name: 'Ubuntu 24.04 policy',
													score: 51.58,
													pass_count: 49,
													fail_count: 46,
													not_applicable_count: 88,
													last_scan_at: when
												}
											]
										},
										inventory_state: 'available',
										inventory_at: when,
										inventory: {
											serial_number: 'RECORDED-001',
											mac_addresses: ['00:16:3e:00:01:02'],
											network_cards: [{ name: 'eth0', mac_address: '00:16:3e:00:01:02' }],
											network_card_count: 1,
											hotfix_count: 0,
											service_count: null,
											user_count: 2,
											browser_extension_count: 0
										}
									}
								}
							]
						}
					}
				});
				return;
			}
			const offset = Number(url.searchParams.get('offset'));
			const items = url.pathname.endsWith('/vulnerabilities')
				? offset
					? [{ ...finding, id: 'CVE-2026-7210' }]
					: [finding]
				: url.pathname.endsWith('/checks')
					? [
							{
								id: 35501,
								title: 'Recorded file permission check',
								result: 'failed',
								description: 'Recorded description',
								rationale: '<script>recorded rationale</script>',
								remediation: 'Review file permissions.'
							}
						]
					: [{ name: 'eth0', mac_address: '00:16:3e:00:01:02', type: 'ethernet' }];
			await route.fulfill({
				json: {
					success: true,
					data: {
						state: 'available',
						offset,
						limit: 25,
						total_count: 26,
						has_more: offset === 0,
						cached_at: when,
						items
					}
				}
			});
		}
	);
	await page.goto(`${UI}/devices?open=${device}`);
	const panel = page.getByRole('dialog');
	await panel.getByRole('tab', { name: 'Security', exact: true }).click();
	const vulnerabilities = panel.getByRole('region', { name: 'Vulnerabilities', exact: true });
	await expect(vulnerabilities.getByText('GHSA-recorded-001', { exact: false })).toBeVisible();
	await expect(panel.getByRole('region', { name: 'Configuration checks' })).toContainText(
		'Ubuntu 24.04 policy'
	);
	await expect(panel.getByRole('region', { name: 'Inventory' })).toContainText('RECORDED-001');
	await expect(panel.getByText('Unavailable on this Wazuh version')).toBeVisible();
	expect(requests.every((url) => url.pathname === securityPath)).toBe(true);
	await vulnerabilities.getByRole('button', { name: 'Show all' }).click();
	await expect(panel.getByText('<img src=x onerror=alert(1)>', { exact: true })).toBeVisible();
	await expect(panel.getByText(/^As of \d{1,2}:\d{2}:\d{2}/)).toBeVisible();
	const reference = panel.getByRole('link', { name: 'https://example.test/advisory' });
	await expect(reference).toHaveAttribute('rel', 'noopener noreferrer');
	await expect(reference).toHaveAttribute('target', '_blank');
	await expect(panel.getByRole('link', { name: 'javascript:alert(1)' })).toHaveCount(0);
	await expectNoAxeViolations(page, '.state-list');
	const callsBeforePoll = requests.filter((url) => url.pathname.endsWith('/vulnerabilities')).length;
	await page.clock.fastForward(65_000);
	await page.clock.runFor(1_000);
	expect(requests.filter((url) => url.pathname.endsWith('/vulnerabilities'))).toHaveLength(callsBeforePoll);
	await panel.getByRole('button', { name: 'Next page', exact: true }).click();
	await expect(panel.getByRole('heading', { name: 'CVE-2026-7210' })).toBeVisible();
	expect(requests.at(-1)?.searchParams.get('offset')).toBe('25');
	await panel.getByLabel('Severity', { exact: true }).selectOption('critical');
	await panel.getByLabel('Finding ID starts with').fill('GHSA');
	await panel.getByRole('button', { name: 'Apply filters' }).click();
	await expect(panel.getByRole('heading', { name: 'GHSA-recorded-001' })).toBeVisible();
	expect(Object.fromEntries(requests.at(-1)?.searchParams ?? [])).toMatchObject({
		connection_id: 'connection-1',
		offset: '0',
		severity: 'critical',
		search: 'GHSA'
	});

	await panel.getByRole('button', { name: 'Back to Security' }).click();
	await expect(vulnerabilities.getByRole('button', { name: 'Show all' })).toBeFocused();
	await panel.getByRole('button', { name: 'Ubuntu 24.04 policy' }).click();
	await panel.getByLabel('Result', { exact: true }).selectOption('failed');
	await panel.getByRole('button', { name: 'Apply filters' }).click();
	await expect(panel.getByRole('heading', { name: 'Recorded file permission check' })).toBeVisible();
	expect(requests.at(-1)?.searchParams.get('result')).toBe('failed');
	await expect(panel.getByText('<script>recorded rationale</script>', { exact: true })).toBeHidden();
	await panel.getByText('Rationale and remediation', { exact: true }).click();
	await expect(panel.getByText('<script>recorded rationale</script>', { exact: true })).toBeVisible();
	await panel.getByRole('button', { name: 'Back to Security' }).click();
	await panel.getByRole('region', { name: 'Inventory' }).getByRole('button', { name: 'Show all' }).click();
	await expect(panel.getByRole('heading', { name: 'eth0' })).toBeVisible();

	const operator = await browser.newContext({ baseURL, storageState: authFile('operator') });
	try {
		const restricted = await operator.newPage();
		await enableTab(restricted);
		await restricted.clock.install();
		const securityRequests: string[] = [];
		restricted.on('request', (request) => {
			if (new URL(request.url()).pathname.includes(securityPath)) securityRequests.push(request.url());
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
		expect(securityRequests).toEqual([]);
	} finally {
		await operator.close();
	}
});

const recordedCopy = {
	en: {
		roleScope: 'API role scope',
		relative: '7 minutes ago',
		arrived: 'The test event arrived in Wazuh.',
		heartbeat: 'Delivery test event',
		unlinked: '1 agent without a device',
		manager: 'Wazuh manager',
		agentVersion: 'Wazuh agent version',
		help: 'NeoDesk updates this field from Wazuh.'
	},
	de: {
		roleScope: 'Berechtigungsumfang der API-Rolle',
		relative: 'vor 7 Minuten',
		arrived: 'Das Testereignis ist in Wazuh angekommen.',
		heartbeat: 'Testereignis zur Zustellung',
		unlinked: '1 Agent ohne Gerät',
		manager: 'Wazuh-Manager',
		agentVersion: 'Wazuh-Agentenversion',
		help: 'NeoDesk aktualisiert dieses Feld mit Daten aus Wazuh.'
	},
	fr: {
		roleScope: 'Périmètre des droits du rôle API',
		relative: 'il y a 7 minutes',
		arrived: 'L’événement de test est arrivé dans Wazuh.',
		heartbeat: 'Événement de test d’envoi',
		unlinked: '1 agent sans appareil',
		manager: 'Gestionnaire Wazuh',
		agentVersion: 'Version de l’agent Wazuh',
		help: 'NeoDesk met à jour ce champ à partir de Wazuh.'
	}
} as const;

for (const lang of ['en', 'de', 'fr'] as const) {
	test(`shows the recorded Wazuh setup, pack, delivery and agent states in ${lang}`, async ({
		page,
		baseURL
	}) => {
		test.setTimeout(110_000);
		page.setDefaultTimeout(12_000);
		const copy = recordedCopy[lang];
		const call = await api(page);
		const name = 'Fernhill test Wazuh';
		const device = '900100001';
		const { id } = await data<{ id: string }>(
			await call('POST', base, { name, api_url: 'https://wazuh.example.com:55000' })
		);
		const conn = `${base}/${id}`;
		const settings = `${UI}/settings?tab=integrations&wazuhConnection=${id}#wazuh-section`;
		const now = new Date();
		const recent = new Date(now.getTime() - 7.5 * 60_000).toISOString();
		const boot = await page.request.fetch(`/api/console/strings/${lang}`);
		const words = (await boot.json()) as Record<string, Record<string, string>>;
		const w = (key: string) => {
			const [section, label] = key.split('.') as [string, string];
			const value = words[section]?.[label];
			if (!value) throw new Error(`Missing ${lang} string ${key}`);
			return value;
		};
		const reply = (route: Route, result: object) => route.fulfill({ json: { success: true, data: result } });
		async function shot(label: string, locator: Locator) {
			const out = process.env.WAZUH_SCREENSHOTS;
			if (!out || lang === 'fr') return;
			for (const theme of ['light', 'dark'] as const) {
				await page.emulateMedia({ colorScheme: theme });
				await locator.screenshot({ path: `${out}/${label}-${lang}-${theme}.png`, animations: 'disabled' });
			}
			await page.emulateMedia({ colorScheme: 'light' });
		}

		await page
			.context()
			.addCookies([{ name: 'neodesk_lang', value: lang, domain: new URL(baseURL!).hostname, path: '/' }]);
		await page.addInitScript((language) => localStorage.setItem('neodesk_lang', language), lang);
		await page.clock.setFixedTime(now);

		const objectName = 'neodesk-fernhill';
		const object = { name: objectName };
		let setupRan = false;
		await page.route(`**${conn}/setup`, async (route) => {
			setupRan = true;
			await reply(route, {
				ok: true,
				error: '',
				collision: false,
				steps: [
					{ target: 'api', what: `policy ${objectName}-agents`, done: 'created' },
					{ target: 'api', what: `role ${objectName}`, done: 'created' },
					{ target: 'api', what: `user ${objectName}`, done: 'created' }
				]
			});
		});
		await page.route(`**${conn}`, async (route) => {
			const body = await data<Record<string, unknown>>(await call('GET', conn));
			await reply(route, {
				...body,
				setup_objects: setupRan
					? {
							api: {
								user: object,
								role: object,
								policies: [{ name: objectName + '-agents' }, { name: 'neodesk-pending', pending: true }]
							},
							indexer: { role: object, user: object, mapping: object }
						}
					: {},
				last_test: {
					ok: true,
					stored: true,
					tested_at: recent,
					missing_permissions: [],
					unreadable_indices: [],
					hidden_values: ['hostname'],
					stages: [
						{
							id: 'api.permission',
							subject: 'manager:restart on *:*:*',
							state: 'ok',
							message: 'Reload the rules (Wazuh 4.13 and later). NeoDesk never restarts a manager.'
						},
						{
							id: 'api.role_scope',
							state: 'ok',
							message: "The role allows NeoDesk's file actions only on its own files."
						},
						{ id: 'indexer.health', state: 'ok', message: 'The indexer cluster is green, 1 node.' }
					]
				}
			});
		});
		const missing = '<list>etc/lists/neodesk-work-hours</list>';
		let waitingForRestart = true;
		await page.route(`**${conn}/pack`, (route) =>
			reply(route, {
				shipped: { version: 12, files: [] },
				installed: {
					version: 12,
					files: [],
					partial: ['correlation.xml'],
					missing_lists: ['neodesk-work-hours'],
					installed_at: recent,
					installed_by: ''
				},
				run: null,
				running: false,
				cluster: false,
				interrupted: false,
				reload: 'restart',
				update_available: false,
				restart: waitingForRestart
					? { operation: 'install', loaded: 'waiting', command: 'systemctl restart wazuh-manager' }
					: null
			})
		);
		let arrival: 'found' | 'not_found' | 'not_checked' | 'indexer_unreadable' | 'not_sent' | 'pending' =
			'found';
		const states = {
			found: 'complete',
			not_found: 'pipeline',
			not_checked: 'indexer_login',
			indexer_unreadable: 'indexer',
			not_sent: 'delivery',
			pending: 'queued'
		};
		// The server's own reason why events can't be sent, in its English
		const fileGroupError = 'WAZUH_FILE_GID must be a nonnegative numeric group ID.';
		let unavailable = false;
		await page.route(`**${conn}/events`, async (route) => {
			const body = await data<Record<string, unknown>>(await call('GET', conn + '/events'));
			await reply(route, {
				...body,
				enabled: true,
				state: unavailable ? 'unavailable' : 'ready',
				mode: unavailable ? 'file' : body.mode,
				reason: unavailable ? fileGroupError : '',
				last_loopback: {
					state: arrival,
					stage: states[arrival],
					message: 'The heartbeat arrived in Wazuh.',
					delay_seconds: 1,
					recent_neodesk_alerts: arrival === 'not_found' ? true : null
				}
			});
		});
		await page.route(`**${conn}/events/deliveries?*`, (route) =>
			reply(route, {
				deliveries: [
					{
						id: 'one',
						event_type: 'integration.heartbeat',
						status: 'delivered',
						attempts: 1,
						created_at: recent
					}
				]
			})
		);
		await page.route(`**${conn}/coverage`, (route) =>
			reply(route, {
				has_agent_data: true,
				device_count: 2,
				devices_without_agent_count: 1,
				agents_without_device_count: 1,
				disconnected_count: 1,
				outdated_count: 0,
				never_connected_count: 1,
				suggestions_open_count: 1,
				last_sync_at: recent,
				last_sync_error: '',
				last_sync_complete: true,
				last_sync_notes: []
			})
		);
		const agent = {
			agent_version: 'fixture',
			connection_id: id,
			agent_id: '002',
			name: 'ndlab-linux',
			os: { name: 'Debian', platform: 'linux', version: '12', arch: 'x86_64' },
			version: '4.14.11',
			outdated: false,
			manager: false,
			status: 'active',
			last_keepalive_at: recent,
			groups: ['default'],
			device_id: device,
			device_name: 'ndlab-linux',
			link_kind: 'confirmed',
			linked_by: 'Test account',
			gone_at: null
		};
		await page.route(`**${conn}/agents?*`, (route) =>
			reply(route, {
				offset: 0,
				limit: 50,
				total_count: 2,
				agents: [
					{
						...agent,
						name: 'fernhill-manager',
						manager: true,
						agent_id: '000',
						device_id: '',
						device_name: '',
						last_keepalive_at: null
					},
					agent
				]
			})
		);
		await page.route(`**${conn}/suggestions?*`, (route) =>
			reply(route, {
				offset: 0,
				limit: 50,
				total_count: 1,
				suggestions: [
					{
						agent_id: '002',
						device_id: device,
						agent_version: 'fixture',
						suggestion_version: 'fixture',
						agent_name: 'ndlab-linux',
						device_name: 'ndlab-linux',
						score: 160,
						candidate_count: 1,
						state: 'open',
						reasons: ['label', 'host_name', 'address', 'mac']
					}
				]
			})
		);
		await page.route(`**/api/devices/${device}/wazuh`, (route) =>
			reply(route, {
				agent_sync_enabled: true,
				agents: [{ ...agent, connection_name: name, dashboard_url: '' }]
			})
		);
		const field = {
			id: 700,
			key: 'wazuh_agent_version',
			label: 'Wazuh agent version',
			type: 'text',
			help: 'Kept by a Wazuh connection: written after each agent sync, not by hand.',
			kept_by: `wazuh:${id}`,
			value: agent.version,
			stored: true,
			updated_at: recent,
			can_edit: false
		};
		await page.route(`**/api/devices/${device}/fields`, (route) =>
			reply(route, { device_id: device, fields: [field] })
		);
		await page.route('**/api/device-fields', async (route) => {
			const body = await data<Record<string, unknown>>(await call('GET', '/api/device-fields'));
			await reply(route, { ...body, fields: [field] });
		});

		try {
			await page.goto(settings);
			await expect(page.locator('html')).toHaveAttribute('lang', lang);
			const detail = page.getByRole('dialog', { name, exact: true });
			await detail.getByRole('button', { name: w('actions.edit'), exact: true }).click();
			const edit = page.getByRole('dialog');
			await edit
				.locator('summary')
				.filter({ hasText: w('wazuh.required_roles') })
				.click();
			await expect(edit.getByText('wazuh-alerts-*', { exact: true })).toBeVisible();
			await expect(edit).not.toContainText('The setup names every object');
			const roles = edit.locator('li').filter({ hasText: 'wazuh-alerts-*' });
			await expect(roles).toContainText(w('wazuh.index_alerts'));
			await expect(edit.getByRole('link', { name: w('wazuh.setup_docs') })).toHaveAttribute(
				'href',
				`https://docs.neode.sk${lang === 'de' ? '/de' : ''}/operations/wazuh/#let-neodesk-create-the-users`
			);
			await shot('index-purposes', edit.locator('ul').filter({ hasText: 'wazuh-alerts-*' }));
			await shot('setup-docs-link', edit.locator('p').filter({ hasText: w('wazuh.setup_docs') }));
			await edit.getByRole('radio', { name: w('wazuh.setup_choice') }).check();
			await edit.getByLabel(w('wazuh.api_admin_user'), { exact: true }).fill('test-admin');
			await edit.getByLabel(w('wazuh.api_admin_password'), { exact: true }).fill('fixture-only-password');
			await edit.getByRole('button', { name: w('wazuh.run_setup'), exact: true }).click();
			const setup = edit.locator('.setup-result');
			await expect(setup).toContainText(w('wazuh.step_created'));
			await expect(setup).toContainText(w('wazuh.setup_policy'));
			await expect(setup.getByText(`policy ${objectName}-agents`, { exact: true })).toHaveCount(0);
			await expect(setup).not.toContainText(' · ');
			await shot('setup-result', setup);
			await edit.getByRole('button', { name: w('wazuh.open_connection'), exact: true }).click();
			await page.reload();

			const owned = detail.getByRole('region', { name: w('wazuh.created_objects') });
			await expect(owned.getByText(objectName, { exact: true })).toHaveCount(5);
			// an object the setup was about to make may exist in Wazuh
			await expect(owned.getByRole('definition').filter({ hasText: 'neodesk-pending' })).toContainText(
				w('wazuh.object_pending')
			);
			await expect(owned).not.toContainText(' · ');
			await expect(owned).not.toContainText('fixture-only-password');
			await shot('created-objects', owned);

			const pack = detail.locator('#wazuh-pack');
			await expect(pack).toContainText(w('wazuh_pack.state_restart'));
			await expect(pack.getByText(missing, { exact: true })).toBeVisible();
			await shot('pack-missing-lists', pack);
			waitingForRestart = false;
			await page.reload();
			await expect(pack).toContainText(w('wazuh_pack.state_partial').replace('{version}', '12'));
			await expect(pack.getByText(missing, { exact: true })).toBeVisible();
			await shot('pack-partial', pack);

			const report = detail.locator('#wazuh-test');
			await expect(report).toContainText(copy.roleScope);
			await expect(report).toContainText(copy.relative);
			await expect(report).toContainText('The indexer cluster is green, 1 node.');
			await expect(report).toContainText('NeoDesk never restarts a manager.');
			await expect(report).not.toContainText('api.role_scope');
			await shot('test-stages', report);

			const agents = detail.locator('#wazuh-agents');
			await expect(agents.getByRole('checkbox', { name: w('wazuh_agents.sync') })).not.toBeChecked();
			await expect(agents).toContainText(w('wazuh_agents.sync_help'));
			await expect(agents.getByRole('link', { name: copy.unlinked })).toBeVisible();
			await expect(agents).toContainText(copy.relative);
			await shot('agents-settings', agents);

			const events = detail.getByRole('region', { name: w('wazuh.events_title') });
			await expect(events).toContainText(copy.arrived);
			await events
				.locator('summary')
				.filter({ hasText: w('auditforward.deliveries') })
				.click();
			await expect(events).toContainText(copy.heartbeat);
			await expect(events).not.toContainText('integration.heartbeat');
			await expect(events).not.toContainText('The heartbeat arrived in Wazuh.');
			await shot('event-and-delivery', events);

			for (const next of ['not_found', 'not_checked', 'indexer_unreadable', 'not_sent', 'pending'] as const) {
				arrival = next;
				await page.reload();
				await expect(events).toContainText(w(`wazuh.loopback_${next}`));
				await expect(events).not.toContainText('The heartbeat arrived in Wazuh.');
				if (next === 'not_found') {
					await expect(events).toContainText(w('wazuh.loopback_detail_threshold'));
					await expect(events).toContainText(w('wazuh.loopback_detail_recent_alerts'));
					await shot('event-not-found', events.locator('.result'));
				}
				if (next === 'not_sent') await expect(events).toContainText(w('wazuh.loopback_detail_not_sent'));
			}
			unavailable = true;
			await page.reload();
			const notice = events.locator('.notice').first();
			await expect(notice).toContainText(w('wazuh.events_unavailable'));
			await expect(notice.locator('p[lang="en"]')).toHaveText(fileGroupError);
			await shot('events-unavailable', notice);
			unavailable = false;

			await page.goto(`${UI}/settings/wazuh?connection=${id}`);
			const list = page.locator('.wazuh-list');
			await expect(list.getByText(copy.manager, { exact: true })).toBeVisible();
			await expect(list).toContainText(copy.relative);
			const filters = list.locator('.filters select');
			await expect(filters).toHaveCount(4);
			const positions = await filters.evaluateAll((elements) =>
				elements.map((select) => select.getBoundingClientRect().bottom)
			);
			expect(Math.max(...positions) - Math.min(...positions)).toBeLessThan(2);
			await shot('agents-list', list);

			await list.getByRole('link', { name: w('wazuh_agents.suggestions'), exact: true }).click();
			const suggestion = list.getByRole('row').filter({ hasText: 'ndlab-linux' });
			for (const reason of ['label', 'host_name', 'address', 'mac']) {
				await expect(suggestion).toContainText(w(`wazuh_agents.reason_${reason}`));
			}
			const deviceLink = suggestion.getByRole('link', { name: 'ndlab-linux', exact: true });
			await expect(deviceLink).toHaveCSS('white-space', 'nowrap');
			await expect.poll(() => deviceLink.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
			if (lang === 'de') {
				await expect(
					suggestion.getByRole('button', {
						name: 'Vorgeschlagene Verknüpfung von ndlab-linux mit ndlab-linux ablehnen'
					})
				).toBeVisible();
				// the page says Verknüpfung, also in the names a screen reader reads
				const names = await list
					.locator('button, input, a, [role="checkbox"]')
					.evaluateAll((elements) =>
						elements.map((el) => el.getAttribute('aria-label') ?? el.textContent ?? '')
					);
				expect(names.filter((label) => /\bLinks?\b/.test(label))).toEqual([]);
			}
			await shot('suggestions', list);
			await list.getByRole('link', { name: w('wazuh_agents.coverage_without_agent'), exact: true }).click();
			await expect(
				list.getByRole('heading', { name: w('wazuh_agents.coverage_without_agent') })
			).toBeVisible();

			// A device has a Security tab once a connection reads agents
			await data(await call('PATCH', conn, { sync: { agents: true } }));
			await page.goto(`${UI}/devices?open=${device}`);
			const panel = page.getByRole('dialog');
			await panel.getByRole('tab', { name: w('wazuh_agents.security'), exact: true }).click();
			await expect(panel).toContainText(copy.relative);
			await expect(panel).toContainText(w('wazuh_agents.link_confirmed'));
			await shot('device-security', panel.getByRole('tabpanel'));
			await panel.getByRole('tab', { name: w('customfields.fields_title'), exact: true }).click();
			await expect(panel).toContainText(copy.agentVersion);
			await expect(panel).toContainText(copy.help);
			await shot('device-kept-field', panel.getByRole('tabpanel'));
			await page.goto(`${UI}/settings?tab=device-fields`);
			const fields = page.locator('#device-fields-server');
			await expect(fields).toContainText(copy.agentVersion);
			await shot('kept-fields-settings', fields);
		} finally {
			await call('DELETE', conn);
		}
	});
}

// One test for both languages: each writes the account's dashboards
test("counts the Wazuh coverage widget in each language's plural forms", async ({
	page,
	baseURL,
	browserName
}) => {
	test.skip(browserName !== 'chromium', "writes the account's dashboards once");
	for (const lang of ['en', 'de'] as const) {
		const call = await api(page);
		const boot = await page.request.fetch(`/api/console/strings/${lang}`);
		const words = (await boot.json()) as Record<string, Record<string, string>>;
		const count = (key: string, n: number) =>
			(words.wazuh_agents?.[key] ?? key).replace('{count}', String(n));
		const before = await data<{ own: unknown }>(await call('GET', '/api/dashboards'));
		const { id } = await data<{ id: string }>(
			await call('POST', base, {
				name: `Coverage ${lang}`,
				api_url: 'https://wazuh.example.com:55000',
				sync: { agents: true }
			})
		);
		try {
			await data(
				await call('PUT', '/api/dashboards', {
					boards: [
						{
							id: 'wazuh-coverage-e2e',
							name: 'Wazuh',
							widgets: [{ id: 'coverage', type: 'wazuh-coverage', size: 'm', config: { connection: id } }]
						}
					],
					active: 'wazuh-coverage-e2e',
					hidden: []
				})
			);
			await page
				.context()
				.addCookies([{ name: 'neodesk_lang', value: lang, domain: new URL(baseURL!).hostname, path: '/' }]);
			await page.addInitScript((language) => localStorage.setItem('neodesk_lang', language), lang);
			// one linked device, two without an agent, one disconnected agent, four older ones
			await page.route(`**${base}/${id}/coverage`, (route) =>
				route.fulfill({
					json: {
						success: true,
						data: {
							has_agent_data: true,
							device_count: 3,
							devices_without_agent_count: 2,
							agents_without_device_count: 0,
							disconnected_count: 1,
							outdated_count: 4,
							never_connected_count: 0,
							suggestions_open_count: 0,
							last_sync_at: null,
							last_sync_error: '',
							last_sync_complete: true,
							last_sync_notes: []
						}
					}
				})
			);
			await page.goto(`${UI}/?board=wazuh-coverage-e2e`);
			const widget = page.getByRole('region', { name: new RegExp(`Coverage ${lang}$`) });
			for (const text of [
				count('count_linked_one', 1),
				count('count_without_agent_many', 2),
				count('count_disconnected_one', 1),
				count('count_outdated_many', 4)
			])
				await expect(widget).toContainText(text);
			const out = process.env.WAZUH_SCREENSHOTS;
			if (out)
				for (const theme of ['light', 'dark'] as const) {
					await page.emulateMedia({ colorScheme: theme });
					await widget.screenshot({
						path: `${out}/coverage-widget-${lang}-${theme}.png`,
						animations: 'disabled'
					});
				}
		} finally {
			const own = before.own as { boards?: unknown[] } | null;
			if (own?.boards?.length) await call('PUT', '/api/dashboards', own);
			else await call('DELETE', '/api/dashboards');
			await call('DELETE', `${base}/${id}`);
		}
	}
});
