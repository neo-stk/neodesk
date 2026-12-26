/**
 * An alert rule made in the console reaches its recipients: a mail to the
 * address on the rule and a message in the notification channel the rule
 * names.
 *
 * The test runs a mail server and an HTTP server of its own (sinks.ts),
 * points the console's mail settings at the first and makes an ntfy
 * channel for the second in Settings › Integrations. Then it creates a
 * rule in Alerts and automation, for a device that is offline, with both
 * as recipients, and waits for the server's next offline check (once a
 * minute). Afterwards it removes the rule and the channel and puts saved
 * mail settings back.
 *
 * The channel subscribes to no events: what arrives, arrives because the
 * rule names the channel.
 */
import type { APIResponse, Page } from '@playwright/test';
import { test, expect, csrfHeaders } from './fixtures.ts';
import { UI } from './roles.ts';
import { httpSink, mailSink, ownAddresses, unquote, until, type HttpSink, type MailSink } from './sinks.ts';

interface Api {
	get: (path: string) => Promise<APIResponse>;
	send: (method: 'POST' | 'PUT' | 'PATCH' | 'DELETE', path: string, data?: unknown) => Promise<APIResponse>;
}

async function api(page: Page): Promise<Api> {
	const headers = await csrfHeaders(page);
	return {
		get: (path) => page.request.get(path, { headers }),
		send: (method, path, data) => page.request.fetch(path, { method, data: data ?? {}, headers })
	};
}

/** The first seeded device that is offline and was online before: the offline check counts only those */
async function offlineDevice(a: Api): Promise<string> {
	const r = await a.get('/api/devices');
	const body = (await r.json()) as {
		devices?: Record<string, unknown>[];
		data?: { devices?: Record<string, unknown>[] };
	};
	const list = body.devices ?? body.data?.devices ?? [];
	const found = list.find(
		(d) =>
			!d.online &&
			!d.banned &&
			!d.soft_deleted &&
			!d.remote_target &&
			typeof d.last_online === 'string' &&
			d.last_online
	);
	return String(found?.id ?? '');
}

/**
 * The address the console reaches this machine at: an ntfy channel is made
 * for each candidate and tested, and the first whose test arrives is it.
 */
async function reachableHost(a: Api, sink: HttpSink): Promise<string> {
	const seen: string[] = [];
	const sessions = await a.get('/api/users/me/sessions');
	if (sessions.ok()) {
		const text = await sessions.text();
		for (const m of text.matchAll(/\b(\d{1,3}(?:\.\d{1,3}){3})\b/g)) seen.push(m[1] ?? '');
	}
	for (const host of ownAddresses(seen)) {
		const made = await a.send('POST', '/api/integrations/targets', {
			kind: 'ntfy',
			name: `e2e probe ${host}`,
			events: [],
			settings: { server: `http://${host}:${sink.port}`, topic: 'e2e-probe' }
		});
		if (!made.ok()) continue;
		const id = ((await made.json()) as { data: { id: string } }).data.id;
		const before = sink.hits.length;
		await a.send('POST', `/api/integrations/targets/${id}/test`);
		await a.send('DELETE', `/api/integrations/targets/${id}`);
		if (sink.hits.length > before) return host;
	}
	return '';
}

test.describe('an alert rule made in the console', () => {
	// The offline check runs once a minute and the delivery queue is read every few seconds
	test.setTimeout(240_000);
	test.use({ role: 'admin' });

	let mails: MailSink;
	let posts: HttpSink;
	let smtpBefore: Record<string, unknown> | null = null;
	let cleanup: (() => Promise<void>)[] = [];

	test.beforeEach(async () => {
		mails = await mailSink();
		posts = await httpSink();
		cleanup = [];
	});

	test.afterEach(async () => {
		for (const undo of cleanup.reverse()) await undo().catch(() => undefined);
		await mails.close();
		await posts.close();
	});

	test('mails the address on the rule and posts to the channel it names', async ({ page, browserName }) => {
		// One browser is enough: the test changes the server's mail settings, which every test shares
		test.skip(browserName !== 'chromium', 'runs once, in Chromium');
		const a = await api(page);
		const device = await offlineDevice(a);
		test.skip(!device, 'the instance has no device that is offline');
		const host = await reachableHost(a, posts);
		test.skip(!host, 'the console cannot reach the machine the tests run on (set E2E_CALLBACK_HOST)');
		const stamp = Date.now().toString(36);
		const ruleName = `E2E offline ${stamp}`;
		const channelName = `E2E alarm phone ${stamp}`;
		const topic = `e2e-alerts-${stamp}`;
		const address = `oncall-${stamp}@e2e.example`;

		// The console's mail goes to the test's own mail server
		const smtp = await a.get('/api/settings/email/smtp');
		smtpBefore = (await smtp.json()) as Record<string, unknown>;
		// Saved mail settings can be replaced but not removed: an instance that had none keeps the
		// test's, which lead to a port nothing listens on any more
		cleanup.push(async () => {
			if (smtpBefore && smtpBefore.configured !== false && smtpBefore.host)
				await a.send('PUT', '/api/settings/email/smtp', smtpBefore);
		});
		const saved = await a.send('PUT', '/api/settings/email/smtp', {
			host,
			port: mails.port,
			secure: false,
			user: '',
			pass: '',
			from: 'alerts@e2e.example',
			tls_verify: false
		});
		expect(saved.ok(), `mail settings: ${saved.status()} ${await saved.text()}`).toBe(true);

		// Settings › Integrations: an ntfy channel that subscribes to nothing
		await page.goto(`${UI}/settings?tab=integrations`);
		await page.locator('#channels-add').click();
		await page.locator('[data-testid=channel-kind-ntfy]').click();
		await page.locator('#channel-name').fill(channelName);
		await page.locator('#channel-server').fill(`http://${host}:${posts.port}`);
		await page.locator('#channel-topic').fill(topic);
		// A new channel starts with the usual events ticked: take them off
		for (const event of ['Alert raised', 'Help request opened', 'Person waiting in chat'])
			await page.getByRole('checkbox', { name: event, exact: true }).uncheck();
		const made = page.waitForResponse(
			(r) => r.request().method() === 'POST' && r.url().endsWith('/api/integrations/targets')
		);
		await page.locator('button[type=submit][form=channel-form]').click();
		const channel = ((await (await made).json()) as { data: { id: string; events: string[] } }).data;
		expect(channel.events).toEqual([]);
		cleanup.push(async () => void (await a.send('DELETE', `/api/integrations/targets/${channel.id}`)));
		await expect(page.locator('#channels-section')).toContainText(channelName);

		// Alerts and automation: a rule for the offline device, with both recipients
		await page.goto(`${UI}/automation`);
		await page.getByRole('button', { name: 'Create rule' }).first().click();
		const sheet = page.locator('.rule-sheet');
		await sheet.getByLabel('Rule name').fill(ruleName);
		await sheet.getByLabel('Condition', { exact: true }).selectOption({ label: 'Time offline (seconds)' });
		await sheet.getByLabel('Comparison').selectOption({ label: 'Greater than' });
		await sheet.getByLabel('Threshold').fill('1');
		await sheet.getByRole('radio', { name: 'One device' }).check({ force: true });
		await sheet.getByLabel('Device ID').fill(device);
		await sheet.locator('#rule-notify-emails').fill(address);
		await sheet.locator(`[data-testid=rule-channels] input[value="${channel.id}"]`).check();
		const ruleMade = page.waitForResponse(
			(r) => r.request().method() === 'POST' && r.url().endsWith('/api/automation/rules')
		);
		const channelsSet = page.waitForResponse(
			(r) => r.request().method() === 'PUT' && r.url().includes('/api/integrations/rule-channels/')
		);
		await sheet.getByRole('button', { name: 'Create rule' }).click();
		const rule = ((await (await ruleMade).json()) as { rule: { id: number; notify_emails: string } }).rule;
		expect((await channelsSet).ok()).toBe(true);
		cleanup.push(async () => void (await a.send('DELETE', `/api/automation/rules/${rule.id}`)));
		expect(rule.notify_emails).toBe(address);
		await expect(sheet).toBeHidden();
		const row = page.getByRole('row').filter({ hasText: ruleName });
		await expect(row).toContainText('1 address');
		await expect(row).toContainText(channelName);

		// The next offline check raises the alert: one mail, one message
		const mail = await until(() => mails.mails.find((m) => m.to.includes(address)), 150_000);
		expect(mail, 'no mail for the rule arrived within 150 s').toBeTruthy();
		const text = unquote(mail?.raw ?? '');
		expect(text).toContain(ruleName);
		expect(mail?.from).toBe('alerts@e2e.example');

		const post = await until(() => posts.hits.find((h) => h.body.includes(topic)), 60_000);
		expect(post, 'no message for the channel arrived within 60 s').toBeTruthy();
		const message = JSON.parse(post?.body ?? '{}') as {
			topic: string;
			title: string;
			message: string;
			click?: string;
		};
		expect(post?.method).toBe('POST');
		expect(message.topic).toBe(topic);
		expect(message.title).toContain(ruleName);
		expect(message.message).toContain(device);

		// Once each: the rule names the channel and nothing else sends there
		await new Promise((r) => setTimeout(r, 8_000));
		expect(posts.hits.filter((h) => h.body.includes(topic))).toHaveLength(1);
		expect(mails.mails.filter((m) => m.to.includes(address))).toHaveLength(1);

		// And the delivery shows in the channel's log
		const log = await a.get(`/api/integrations/targets/${channel.id}/deliveries`);
		const deliveries = (
			(await log.json()) as { data: { deliveries: { event_type: string; status: string }[] } }
		).data.deliveries;
		expect(deliveries.map((d) => `${d.event_type} ${d.status}`)).toEqual(['alert.raised succeeded']);
	});
});
