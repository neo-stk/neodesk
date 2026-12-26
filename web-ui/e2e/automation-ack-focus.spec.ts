/**
 * Acknowledging an alert with the keyboard keeps the keyboard in the alert
 * history: the Acknowledge button goes away with the acknowledgement, and
 * focus moves to the next alert's Acknowledge instead of falling back to
 * the start of the page.
 *
 * The test makes an offline rule, waits for the server's offline check
 * (once a minute) to raise alerts for the seeded offline devices, and
 * deletes the rule and its alerts afterwards.
 */
import { test, expect, csrfHeaders } from './fixtures.ts';
import { UI } from './roles.ts';

test.describe('acknowledging alerts with the keyboard', () => {
	test.use({ role: 'admin' });

	test('focus moves to the next alert after Acknowledge', async ({ page }) => {
		test.setTimeout(240_000);
		const h = await csrfHeaders(page);
		const made = await page.request.post('/api/automation/rules', {
			headers: h,
			data: {
				name: 'e2e ack focus',
				condition_type: 'offline_duration',
				condition_op: 'gte',
				condition_value: 1,
				cooldown_seconds: 86400
			}
		});
		expect(made.status()).toBe(201);
		const ruleId = ((await made.json()) as { rule: { id: number } }).rule.id;
		try {
			const open = async () => {
				const r = await page.request.get('/api/automation/alerts?acknowledged=false&held=include', {
					headers: h
				});
				const { alerts } = (await r.json()) as { alerts: { rule_id: number }[] };
				return alerts.filter((a) => a.rule_id === ruleId).length;
			};
			await expect.poll(open, { timeout: 150_000, intervals: [5_000] }).toBeGreaterThanOrEqual(2);

			await page.goto(`${UI}/automation?tab=alerts`);
			const table = page.getByRole('table', { name: 'Alert history' });
			// A maintenance window of another test may hold them all: list the
			// held ones too before looking for rows
			const held = page.getByRole('checkbox', { name: 'Show held alerts' });
			await held.check();
			await expect(held).toBeChecked();
			await expect(table.locator('tbody tr[data-key]').first()).toBeVisible();
			const buttons = table.getByRole('button', { name: 'Acknowledge' });
			await expect(buttons.nth(1)).toBeVisible();
			const first = buttons.first();
			const firstRow = await first.locator('xpath=ancestor::tr').getAttribute('data-key');
			await first.focus();
			await page.keyboard.press('Enter');
			await expect(
				table.locator(`tr[data-key="${firstRow}"]`).getByRole('button', { name: 'Acknowledge' })
			).toHaveCount(0);
			const focused = page.locator(':focus');
			await expect(focused).toHaveText(/Acknowledge/);
			expect(await focused.evaluate((el) => el.closest('tr')?.getAttribute('data-key'))).not.toBe(firstRow);
		} finally {
			await page.request.delete(`/api/automation/rules/${ruleId}`, { headers: h });
		}
	});
});
