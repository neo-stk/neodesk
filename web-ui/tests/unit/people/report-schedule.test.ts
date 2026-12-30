/**
 * The Schedule section of a saved report: the form of a stored schedule,
 * what a save sends, the hint in place of the form while the console
 * can't send mail, a failed send with its reason, a schedule the server
 * stopped, and "Send now". The section is read in the console's English
 * strings, so a key that is missing there shows here.
 */
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { cleanup, render, screen, waitFor } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import * as v from 'valibot';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

vi.mock('$app/state', () => ({ page: { url: new URL('http://localhost/reports'), state: {} } }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(), beforeNavigate: vi.fn(), replaceState: vi.fn() }));

vi.mock('#lib/api/reports.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/reports.ts')>()),
	getTrends: async () => null,
	listReportSchedules: vi.fn(async () => []),
	listSavedReports: async () => [
		{ id: '1', title: 'Alpha' },
		{ id: '2', title: 'Beta' }
	],
	getSavedReport: async (id: string) => ({ id, type: 'tickets', title: id, payload: {}, filters: {} }),
	getReportSchedule: vi.fn(),
	saveReportSchedule: vi.fn(),
	deleteReportSchedule: vi.fn(async () => ({})),
	sendReportNow: vi.fn(),
	listScheduleRecipients: vi.fn(async () => [
		{ username: 'anna', has_email: true },
		{ username: 'ben', has_email: false }
	]),
	listReportFields: vi.fn(async () => ({
		fields: [
			{ key: 'customer', label: 'Customer', type: 'text', org_id: '', restricted: false },
			{ key: 'site', label: 'Site', type: 'text', org_id: 'acme', restricted: false },
			{ key: 'site', label: 'Standort', type: 'text', org_id: 'globex', restricted: false }
		],
		types: ['devices', 'security'],
		max_columns: 2
	}))
}));

import * as api from '../../../src/lib/api/reports.ts';
import {
	scheduleAddressProblem,
	scheduleBody,
	scheduleErrors,
	scheduleStoppedText,
	scheduleValues,
	weekdayOptions
} from '../../../src/lib/people/reports.ts';
import { i18n } from '#lib/i18n/i18n.svelte.ts';
import { setFormatPrefs } from '#lib/i18n/prefs.svelte.ts';
import { session } from '../../../src/lib/state/session.svelte.ts';
import ReportSchedule from '../../../src/routes/(console)/reports/ReportSchedule.svelte';

const english = JSON.parse(
	readFileSync(
		path.resolve(__dirname, '../../../../neodesk-server/console/static/files/lang/en.json'),
		'utf8'
	)
) as typeof i18n.strings;

const t = (key: string, params?: Record<string, string | number>) =>
	params ? `${key} ${JSON.stringify(params)}` : key;

function info(over: Record<string, unknown> = {}): api.ScheduleInfo {
	return v.parse(api.ScheduleInfo, {
		schedule: null,
		status: { last_attempt_at: null, last_success_at: null, last_error: null, last_sent: 0, stopped: '' },
		next: { at: null, time_zone: 'Europe/Berlin' },
		mail_ready: true,
		formats: ['csv'],
		...over
	});
}

const weekly = {
	enabled: true,
	frequency: 'weekly',
	weekday: 3,
	day: 1,
	time_of_day: '07:30',
	recipients: [{ user: 'anna' }, { email: 'board@example.com' }],
	format: 'csv',
	owner: 'carla'
};

beforeEach(() => {
	session.user = { id: 1, username: 'admin', role: 'admin' } as typeof session.user;
	session.permissions = ['audit.view'];
	i18n.strings = english;
	vi.mocked(api.getReportSchedule).mockReset();
	vi.mocked(api.saveReportSchedule).mockReset();
	vi.mocked(api.sendReportNow).mockReset();
});

afterEach(() => {
	cleanup();
	i18n.strings = {};
	session.user = null;
	session.permissions = [];
});

describe('schedule values', () => {
	test('a stored schedule fills the form, accounts apart from plain addresses', () => {
		expect(scheduleValues(weekly)).toEqual({
			enabled: true,
			frequency: 'weekly',
			weekday: 3,
			day: 1,
			time: '07:30',
			users: ['anna'],
			emails: ['board@example.com'],
			format: 'csv',
			fields: [],
			groupBy: ''
		});
		expect(scheduleValues({ ...weekly, fields: ['customer'], group_by: 'customer' })).toMatchObject({
			fields: ['customer'],
			groupBy: 'customer'
		});
		// a new schedule starts with the device fields of the saved report
		expect(scheduleValues(null, { fields: ['tags'], groupBy: 'customer' })).toMatchObject({
			fields: ['tags'],
			groupBy: 'customer'
		});
		expect(scheduleValues(null)).toMatchObject({
			enabled: true,
			frequency: 'monthly',
			day: 1,
			time: '08:00'
		});
	});

	test('a save sends the day of its frequency only, and each recipient once', () => {
		const values = {
			...scheduleValues(weekly),
			users: ['anna', 'anna'],
			emails: [' board@example.com ', 'board@example.com', '']
		};
		expect(scheduleBody(values)).toEqual({
			enabled: true,
			frequency: 'weekly',
			weekday: 3,
			time_of_day: '07:30',
			recipients: [{ user: 'anna' }, { email: 'board@example.com' }],
			format: 'csv'
		});
		expect(scheduleBody({ ...values, fields: ['customer'], groupBy: 'customer' })).toMatchObject({
			fields: ['customer'],
			group_by: 'customer'
		});
		expect(scheduleBody({ ...values, frequency: 'monthly', day: 31 })).toMatchObject({ day: 31 });
		expect(scheduleBody({ ...values, frequency: 'monthly' })).not.toHaveProperty('weekday');
		expect(scheduleBody({ ...values, frequency: 'daily' })).not.toHaveProperty('day');
	});

	test('a schedule needs a time and someone to mail', () => {
		const values = scheduleValues(weekly);
		expect(scheduleErrors(values, t)).toEqual({});
		expect(scheduleErrors({ ...values, users: [], emails: [] }, t)).toEqual({
			recipients: 'reports.schedule_recipients_required'
		});
		expect(scheduleErrors({ ...values, users: [], emails: ['  '] }, t).recipients).toBe(
			'reports.schedule_recipients_required'
		);
		expect(scheduleErrors({ ...values, emails: ['a@b.example, c@d.example'] }, t).recipients).toBe(
			'reports.schedule_email_invalid'
		);
		expect(scheduleErrors({ ...values, time: '' }, t).time).toBe('reports.schedule_time_invalid');
		expect(scheduleAddressProblem('Board <board@example.com>', t)).toBe('reports.schedule_email_invalid');
		expect(scheduleAddressProblem('board@example.com', t)).toBe('');
	});

	test('the days of the week start on Monday and keep the numbers the server reads', () => {
		setFormatPrefs({ formats: 'en-GB' });
		const days = weekdayOptions();
		expect(days.map((d) => d.value)).toEqual([1, 2, 3, 4, 5, 6, 0]);
		expect(days[0]?.label).toBe('Monday');
		expect(days[6]?.label).toBe('Sunday');
		setFormatPrefs({ formats: 'de-DE' });
		expect(weekdayOptions()[2]?.label).toBe('Mittwoch');
		setFormatPrefs({ formats: 'auto' });
	});

	test('only the reasons the server gives make a stopped sentence', () => {
		expect(scheduleStoppedText('owner_disabled', 'carla', t)).toBe(
			'reports.schedule_stopped_owner_disabled {"user":"carla"}'
		);
		expect(scheduleStoppedText('', 'carla', t)).toBe('');
		expect(scheduleStoppedText('else', 'carla', t)).toBe('');
	});
});

describe('Schedule section', () => {
	test('without mail settings the form is left out and a hint says what is missing', async () => {
		vi.mocked(api.getReportSchedule).mockResolvedValue(info({ mail_ready: false, schedule: weekly }));
		render(ReportSchedule, { reportId: '7', name: 'Fleet' });
		expect(await screen.findByText(/Sending reports by email needs the email settings/)).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Save schedule' })).toBeNull();
		expect(screen.queryByRole('checkbox', { name: 'Send this report on a schedule' })).toBeNull();
		// the link to the email settings is for those who can change them
		expect(screen.queryByRole('link', { name: 'Open the email settings' })).toBeNull();
		cleanup();
		session.permissions = ['audit.view', 'server.config'];
		render(ReportSchedule, { reportId: '7', name: 'Fleet' });
		expect(await screen.findByRole('link', { name: 'Open the email settings' })).toBeTruthy();
	});

	test('a report without a schedule gets a new one: saving sends the whole form', async () => {
		vi.mocked(api.getReportSchedule).mockResolvedValue(info());
		vi.mocked(api.saveReportSchedule).mockResolvedValue(info({ schedule: { ...weekly, owner: 'admin' } }));
		const user = userEvent.setup();
		render(ReportSchedule, { reportId: '7', name: 'Fleet' });
		const save = await screen.findByRole('button', { name: 'Save schedule' });
		// nothing to send or remove before there is a schedule
		expect(screen.queryByRole('button', { name: 'Send now' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Remove schedule' })).toBeNull();
		expect(screen.getByText('Each mail covers the last full month.')).toBeTruthy();

		// nobody to mail: refused here, with the reason
		await user.click(save);
		expect(await screen.findByText('Choose at least one account or add an address.')).toBeTruthy();
		expect(api.saveReportSchedule).not.toHaveBeenCalled();

		await user.click(screen.getByRole('checkbox', { name: /anna/ }));
		await user.selectOptions(screen.getByLabelText(/How often/), 'weekly');
		expect(screen.getByText('Each mail covers the seven days before.')).toBeTruthy();
		await user.selectOptions(screen.getByLabelText(/Day of the week/), '3');
		await user.click(save);
		await waitFor(() => expect(api.saveReportSchedule).toHaveBeenCalledTimes(1));
		expect(vi.mocked(api.saveReportSchedule).mock.calls[0]).toEqual([
			'7',
			{
				enabled: true,
				frequency: 'weekly',
				weekday: 3,
				time_of_day: '08:00',
				recipients: [{ user: 'anna' }],
				format: 'csv'
			}
		]);
		expect(await screen.findByText('Schedule saved.')).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Send now' })).toBeTruthy();
	});

	test('a schedule of a device report keeps device field columns and a grouping', async () => {
		vi.mocked(api.getReportSchedule).mockResolvedValue(info());
		vi.mocked(api.saveReportSchedule).mockResolvedValue(info({ schedule: { ...weekly, owner: 'admin' } }));
		const user = userEvent.setup();
		render(ReportSchedule, {
			reportId: '7',
			name: 'Fleet',
			type: 'devices',
			fieldDefaults: { fields: ['customer'], groupBy: '' }
		});
		const save = await screen.findByRole('button', { name: 'Save schedule' });
		// the saved report's columns come first; two fields with one key are one choice
		expect(screen.getByRole('checkbox', { name: 'Customer' })).toHaveProperty('checked', true);
		expect(screen.getAllByRole('checkbox', { name: 'Site' })).toHaveLength(1);
		expect(screen.queryByRole('checkbox', { name: 'Standort' })).toBeNull();
		await user.click(screen.getByRole('checkbox', { name: 'Site' }));
		await user.selectOptions(screen.getByLabelText(/Group devices by/), 'site');
		await user.click(screen.getByRole('checkbox', { name: /anna/ }));
		await user.click(save);
		await waitFor(() => expect(api.saveReportSchedule).toHaveBeenCalledTimes(1));
		expect(vi.mocked(api.saveReportSchedule).mock.calls[0]?.[1]).toMatchObject({
			fields: ['customer', 'site'],
			group_by: 'site'
		});
	});

	test('a full list of columns says so, and a report without devices has no field picker', async () => {
		vi.mocked(api.getReportSchedule).mockResolvedValue(info());
		render(ReportSchedule, {
			reportId: '7',
			name: 'Fleet',
			type: 'security',
			fieldDefaults: { fields: ['customer', 'site'], groupBy: '' }
		});
		await screen.findByRole('button', { name: 'Save schedule' });
		expect(screen.getByText(/the most a report shows/)).toBeTruthy();
		cleanup();
		// a report that lists no devices has no device fields
		render(ReportSchedule, { reportId: '7', name: 'Tickets', type: 'tickets' });
		await screen.findByRole('button', { name: 'Save schedule' });
		expect(screen.queryByRole('checkbox', { name: 'Customer' })).toBeNull();
	});

	test('a failed send shows with its reason, and the time zone with the time', async () => {
		vi.mocked(api.getReportSchedule).mockResolvedValue(
			info({
				schedule: weekly,
				status: {
					last_attempt_at: '2026-11-25T06:30:00.000Z',
					last_success_at: null,
					last_error: 'board@example.com: connection refused',
					last_sent: 0,
					stopped: ''
				},
				next: { at: '2026-12-02T06:30:00.000Z', time_zone: 'Europe/Berlin' }
			})
		);
		render(ReportSchedule, { reportId: '7', name: 'Fleet' });
		expect(
			await screen.findByText('The last send failed: board@example.com: connection refused')
		).toBeTruthy();
		expect(screen.getByText("In the server's time zone (Europe/Berlin).")).toBeTruthy();
		// 06:30 UTC on the server's clock in Berlin, whatever the browser's zone is
		expect(screen.getByText('Next mail: Dec 2, 2026, 7:30 AM Europe/Berlin')).toBeTruthy();
		expect(screen.getByText('Nothing sent yet')).toBeTruthy();
		// saved by someone else: it says whose view the recipients get
		expect(screen.getByText(/^Runs as carla: /)).toBeTruthy();
		// an account without an address is marked
		expect(screen.getByRole('checkbox', { name: 'ben (no email address)' })).toBeTruthy();
		expect(screen.getByRole('checkbox', { name: 'anna' })).toHaveProperty('checked', true);
	});

	test('a schedule the server stopped says why', async () => {
		vi.mocked(api.getReportSchedule).mockResolvedValue(
			info({
				schedule: { ...weekly, enabled: false },
				status: {
					last_attempt_at: '2026-11-25T06:30:00.000Z',
					last_success_at: null,
					last_error: 'the account that set up the schedule (carla) is disabled',
					last_sent: 0,
					stopped: 'owner_disabled'
				}
			})
		);
		render(ReportSchedule, { reportId: '7', name: 'Fleet' });
		expect(
			await screen.findByText(/The schedule stopped because the account that set it up \(carla\) is disabled/)
		).toBeTruthy();
		expect(screen.getByText('The schedule is off.')).toBeTruthy();
		expect(screen.queryByText(/The last send failed/)).toBeNull();
	});

	test('"Send now" says how many it reached, or why it failed', async () => {
		vi.mocked(api.getReportSchedule).mockResolvedValue(info({ schedule: weekly }));
		vi.mocked(api.sendReportNow).mockResolvedValueOnce({ sent: 2 });
		const user = userEvent.setup();
		render(ReportSchedule, { reportId: '7', name: 'Fleet' });
		const send = await screen.findByRole('button', { name: 'Send now' });
		await user.click(send);
		expect(await screen.findByText('Sent. Recipients reached: 2.')).toBeTruthy();
		expect(api.sendReportNow).toHaveBeenCalledWith('7');

		vi.mocked(api.sendReportNow).mockRejectedValueOnce(new Error('email is not set up'));
		await user.click(send);
		expect(await screen.findByText('Could not send the report: email is not set up')).toBeTruthy();
	});
});

test('a late save cannot change the recipients of the next report', async () => {
	HTMLElement.prototype.scrollIntoView = vi.fn();
	const Reports = (await import('../../../src/routes/(console)/reports/+page.svelte')).default;
	let resolveSave!: (value: api.ScheduleInfo) => void;
	const saving = new Promise<api.ScheduleInfo>((r) => {
		resolveSave = r;
	});
	vi.mocked(api.getReportSchedule)
		.mockResolvedValueOnce(info({ schedule: weekly }))
		.mockResolvedValueOnce(info({ schedule: { ...weekly, recipients: [{ email: 'beta@example.org' }] } }));
	vi.mocked(api.saveReportSchedule).mockReturnValue(saving);
	const user = userEvent.setup();
	render(Reports);
	await user.click(await screen.findByRole('button', { name: 'Open Alpha' }));
	await user.click(await screen.findByRole('button', { name: 'Save schedule' }));
	expect(api.saveReportSchedule).toHaveBeenCalledOnce();
	await user.click(screen.getByRole('button', { name: 'Open Beta' }));
	await waitFor(() => expect(screen.getByRole('checkbox', { name: 'anna' })).not.toBeChecked());
	resolveSave(info({ schedule: weekly }));
	await waitFor(() => expect(api.listReportSchedules).toHaveBeenCalledTimes(2));
	expect(screen.getByRole('checkbox', { name: 'anna' })).not.toBeChecked();
});
