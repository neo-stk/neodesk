/**
 * Add computers › NeoDesk Companion, Automatic updates: the state of the
 * automatic import (running or paused, by whom), its last check and import,
 * the release installed Companions update to, and how many Companions run
 * which version. The switch pauses and resumes the import with a PUT of
 * {paused}; Import latest release still imports while it is paused.
 */
import { cleanup, render, screen, waitFor, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

vi.mock('$app/paths', () => ({ resolve: (p: string) => '/app' + (p || '/'), asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(), pushState: vi.fn(), replaceState: vi.fn() }));
vi.mock('$app/state', () => ({ page: { url: new URL('http://localhost/app/devices/add?tab=companion') } }));

import Page from '../../../src/lib/devices-area/add/Companion.svelte';
import { session } from '../../../src/lib/state/session.svelte.ts';
import { setStrings } from '#lib/i18n/i18n.svelte.ts';

const STRINGS = {
	companion: {
		auto_title: 'Automatic updates',
		auto_hint: 'Every {hours} hours the console looks for a new signed release.',
		auto_switch: 'Import new releases automatically',
		auto_resumed: 'Automatic import is on.',
		auto_paused_done: 'Automatic import paused.',
		auto_state_label: 'Automatic import',
		auto_on: 'On, every {hours} hours',
		auto_off_env: 'Off on this server: NEODESK_COMPANION_AUTO_IMPORT is off.',
		auto_paused_by: 'Paused by {name}, {date}',
		auto_paused_at: 'Paused, {date}',
		auto_last_check: 'Last check',
		auto_result_imported: 'imported a new release',
		auto_result_up_to_date: 'no new release',
		auto_result_failed: 'failed: {error}',
		auto_never: 'Not yet',
		auto_last_import: 'Last import',
		auto_offered: 'Update for installed Companions',
		auto_offered_none: 'None yet.',
		keep_label: 'Keep the newest releases',
		keep_all: 'All',
		keep_hint: 'Older ones are removed.',
		keep_saved: 'Saved.',
		auto_check_line: '{date}, {result}',
		auto_import_line: '{version}, {date}',
		release_label: 'Imported release',
		release_facts: 'imported on {date}, {count} installers, signature checked',
		release_facts_undated: '{count} installers, signature checked',
		versions_title: 'Installed Companions',
		versions_hint: 'Companions that checked in during the last 90 days.',
		versions_kind: 'Kind',
		versions_version: 'Version',
		versions_count: 'Companions',
		kind_generic: 'Generic',
		kind_embedded: 'Embedded',
		version_unknown: 'unknown',
		versions_empty: 'No Companion has checked in yet.',
		sync_import: 'Import latest release',
		sync_importing: 'Downloading and checking the latest release…',
		sync_imported: 'Imported {{tag}}.',
		request_failed: 'The request could not be completed.',
		rollout_title: 'Companion update groups',
		rollout_pilot: 'Pilot',
		approval_waiting: '{version} waits for approval.',
		approval_where: 'Approve it in the update groups below.'
	}
};

type State = Record<string, unknown>;
interface Call {
	method: string;
	path: string;
	body: unknown;
}
let calls: Call[] = [];
let state: State;
let source: State;
let putFails = false;
let releases: unknown[] = [];
/** The status of GET available, the versions the source offers */
let availableStatus = 200;
/** What POST sync answers, and the states GET auto-import answers after it, one per GET */
let syncAnswer: () => Response;
let after: State[] = [];

const json = (status: number, data: unknown) =>
	new Response(JSON.stringify(data), { status, headers: { 'Content-Type': 'application/json' } });

const running: State = {
	success: true,
	paused: false,
	last_check: '2026-11-30T18:00:00.000Z',
	last_result: 'up_to_date',
	last_import: 'companion-v0.0.15',
	last_import_at: '2026-11-29T12:00:00.000Z',
	interval_hours: 6,
	offered: 'companion-v0.0.15',
	versions: [
		{ kind: 'embedded', version: '0.0.14', count: 2 },
		{ kind: 'generic', version: '0.0.15', count: 1234 },
		{ kind: 'generic', version: '', count: 3 }
	]
};

beforeEach(() => {
	calls = [];
	putFails = false;
	releases = [];
	availableStatus = 200;
	state = { ...running };
	source = {
		success: true,
		source: 'github',
		path: '/data/companion-import',
		url_set: false,
		url_host: '',
		own_key: false,
		require_approval: false,
		approved_tag: ''
	};
	after = [];
	syncAnswer = () => json(202, { success: true, tag: 'companion-v0.0.16', running: true });
	setStrings('en', 'ltr', STRINGS as unknown as Parameters<typeof setStrings>[2]);
	session.isSuperAdmin = false;
	session.permissions = ['enrollment.manage'];
	session.user = { id: 1, username: 'demo', role: 'admin', preferred_language: null, avatar_version: null };
	vi.stubGlobal('fetch', async (input: string, init: RequestInit = {}) => {
		const url = new URL(input, location.origin);
		const method = init.method ?? 'GET';
		const body = typeof init.body === 'string' ? (JSON.parse(init.body) as unknown) : undefined;
		calls.push({ method, path: url.pathname, body });
		if (url.pathname === '/api/companion-releases/auto-import') {
			if (method === 'PUT') {
				if (putFails) return json(500, { success: false, error: 'disk full' });
				const keep = (body as { keep_releases?: number }).keep_releases;
				if (keep !== undefined) return json(200, (state = { ...state, keep_releases: keep }));
				const paused = (body as { paused: boolean }).paused;
				state = paused
					? { ...state, paused, paused_by: 'demo', paused_at: '2026-12-01T09:00:00.000Z' }
					: { ...state, paused, paused_by: undefined, paused_at: undefined };
			}
			if (method === 'GET' && after.length) state = after.shift()!;
			return json(200, state);
		}
		if (url.pathname === '/api/companion-releases/sync') {
			const answer = syncAnswer();
			if (answer.status === 202) state = { ...state, importing: true };
			return answer;
		}
		if (url.pathname === '/api/companion-releases') return json(200, { success: true, releases });
		if (url.pathname === '/api/companion-releases/available')
			return availableStatus === 200
				? json(200, { success: true, releases: [{ tag: 'companion-v0.0.16', version: '0.0.16' }] })
				: json(availableStatus, { success: false });
		if (url.pathname === '/api/companion-releases/source') return json(200, source);
		if (url.pathname === '/api/companion-releases/rollout')
			return json(200, {
				groups: [{ name: 'pilot', tag: '', version: '', rollback_from: '', rollback_tags: [], results: {} }],
				devices: [],
				releases: []
			});
		return json(200, { success: true });
	});
});

afterEach(() => {
	vi.useRealTimers();
	cleanup();
	vi.unstubAllGlobals();
	setStrings('en', 'ltr', {});
});

const fact = (label: string) => {
	const dt = screen.getAllByText(label).find((el) => el.tagName === 'DT');
	return (dt?.nextElementSibling?.textContent ?? '').replace(/\s+/g, ' ').trim();
};
/** What a fact shows on screen: its text without the screen reader's copy of a date, spaces as they are */
const shown = (label: string) => {
	const dt = screen.getAllByText(label).find((el) => el.tagName === 'DT');
	const dd = dt?.nextElementSibling?.cloneNode(true) as HTMLElement | undefined;
	dd?.querySelectorAll('.sr-only').forEach((el) => el.remove());
	return (dd?.textContent ?? '').replace(/\s+/g, (ws) => (ws.includes('\n') ? ' ' : ws)).trim();
};
const puts = () => calls.filter((c) => c.method === 'PUT').map((c) => c.body);

test('opening Companion update groups fetches the group results on the first toggle', async () => {
	render(Page);
	const details = screen.getByText('Companion update groups').closest('details')!;
	const requested = () => calls.some((c) => c.path === '/api/companion-releases/rollout');
	expect(requested()).toBe(false);
	details.open = true;
	details.dispatchEvent(new Event('toggle'));
	expect(requested()).toBe(true);
	expect(await screen.findByRole('rowheader', { name: 'Pilot' })).toBeVisible();
});

test('how many releases stay is chosen beside the import; a choice that fails goes back', async () => {
	state = { ...state, keep_releases: 7 };
	render(Page);
	const select = await screen.findByRole('combobox', { name: 'Keep the newest releases' });
	// A number set over the API is a choice too
	expect(select).toHaveValue('7');
	await userEvent.selectOptions(select, 'All');
	expect(await screen.findByText('Saved.')).toBeVisible();
	expect(puts()).toEqual([{ keep_releases: 0 }]);
	expect(select).toHaveValue('0');
	putFails = true;
	await userEvent.selectOptions(select, '3');
	await waitFor(() => expect(select).toHaveValue('0'));
});

test('the waiting-for-approval line shows without fetching the rollout', async () => {
	// Approval on, and a newer release imported than the approved one.
	releases = [
		{ tag: 'companion-v0.0.16', imported_at: '2026-12-01T00:00:00.000Z', manifest: { assets: [] } }
	];
	source = { ...source, require_approval: true, approved_tag: 'companion-v0.0.15' };
	render(Page);
	expect(await screen.findByText(/0\.0\.16 waits for approval\./)).toBeVisible();
	// The rollout walks every device, so the page must not fetch it to show this.
	expect(calls.some((c) => c.path === '/api/companion-releases/rollout')).toBe(false);
});

test('opening Options again after a failed load of the versions loads them and clears the error', async () => {
	availableStatus = 502;
	render(Page);
	const options = (await screen.findByText('Options')).closest('summary')!;
	await userEvent.click(options);
	expect(await screen.findByText('The request could not be completed.')).toBeInTheDocument();
	availableStatus = 200;
	await userEvent.click(options);
	await userEvent.click(options);
	expect(await screen.findByRole('option', { name: '0.0.16' })).toBeInTheDocument();
	expect(screen.queryByText('The request could not be completed.')).toBeNull();
});

describe('Automatic updates on the NeoDesk Companion tab', () => {
	test('a running import shows its interval, last check, last import and the offered release', async () => {
		render(Page);
		const box = await screen.findByRole('checkbox', { name: 'Import new releases automatically' });
		expect(box).toBeChecked();
		expect(fact('Automatic import')).toBe('On, every 6 hours');
		expect(fact('Last check')).toMatch(/, no new release$/);
		expect(fact('Last import')).toMatch(/^companion-v0\.0\.15, \S/);
		expect(fact('Update for installed Companions')).toContain('0.0.15');
		expect(screen.getByText('Every 6 hours the console looks for a new signed release.')).toBeInTheDocument();
	});

	test('the release, last check and last import read as one line each, a comma and one space between the parts', async () => {
		releases = [
			{
				tag: 'companion-v0.0.15',
				imported_at: '2026-11-29T12:00:00.000Z',
				manifest: { assets: Array.from({ length: 12 }, () => ({})) }
			}
		];
		render(Page);
		await screen.findByRole('checkbox', { name: 'Import new releases automatically' });
		await waitFor(() => expect(shown('Imported release')).toContain('installers'));
		const parts = /^[^\s,](?:[^,\s]| (?=\S))*(?:, [^,\s](?:[^,\s]| (?=\S))*)*$/;
		expect(shown('Imported release')).toMatch(/, 12 installers, signature checked$/);
		expect(shown('Imported release')).toMatch(/^companion-v0\.0\.15\s*imported on /);
		expect(shown('Last check')).toMatch(/, no new release$/);
		expect(shown('Last check')).toMatch(parts);
		expect(shown('Last import')).toMatch(/^companion-v0\.0\.15, /);
		expect(shown('Last import')).toMatch(parts);
	});

	test('a paused import shows who paused it and the switch is off', async () => {
		state = { ...running, paused: true, paused_by: 'anna', paused_at: '2026-11-30T08:00:00.000Z' };
		render(Page);
		const box = await screen.findByRole('checkbox', { name: 'Import new releases automatically' });
		expect(box).not.toBeChecked();
		expect(fact('Automatic import')).toMatch(/^Paused by anna, \S/);
		expect(fact('Automatic import')).not.toContain('{date}');
	});

	test('an import the server turned off says so, not the interval, and the switch is off and greyed out', async () => {
		state = { ...running, off: true };
		render(Page);
		const box = await screen.findByRole('checkbox', { name: 'Import new releases automatically' });
		expect(box).not.toBeChecked();
		expect(box).toBeDisabled();
		expect(fact('Automatic import')).toBe('Off on this server: NEODESK_COMPANION_AUTO_IMPORT is off.');
	});

	test('a failed check shows the error; nothing imported or offered yet says so', async () => {
		state = {
			success: true,
			paused: false,
			last_check: '2026-11-30T18:00:00.000Z',
			last_result: 'failed',
			last_error: 'GitHub answered 503',
			interval_hours: 6,
			offered: null,
			versions: []
		};
		render(Page);
		await screen.findByRole('checkbox', { name: 'Import new releases automatically' });
		expect(fact('Last check')).toMatch(/, failed: GitHub answered 503$/);
		expect(fact('Last import')).toBe('Not yet');
		expect(fact('Update for installed Companions')).toBe('None yet.');
		expect(screen.getByText('No Companion has checked in yet.')).toBeInTheDocument();
		expect(screen.queryByRole('table')).toBeNull();
	});

	test('the versions table counts Companions per kind and version', async () => {
		render(Page);
		const table = await screen.findByRole('table', { name: 'Installed Companions' });
		const rows = within(table)
			.getAllByRole('row')
			.map((r) => Array.from(r.querySelectorAll('th, td')).map((c) => c.textContent?.trim()));
		expect(rows).toEqual([
			['Kind', 'Version', 'Companions'],
			['Embedded', '0.0.14', '2'],
			['Generic', '0.0.15', '1,234'],
			['Generic', 'unknown', '3']
		]);
	});

	test('turning the switch off pauses with {paused: true}, on again resumes with {paused: false}', async () => {
		const user = userEvent.setup();
		render(Page);
		const box = await screen.findByRole('checkbox', { name: 'Import new releases automatically' });
		await user.click(box);
		await waitFor(() => expect(puts()).toEqual([{ paused: true }]));
		await waitFor(() => expect(fact('Automatic import')).toMatch(/^Paused by demo, /));
		expect(box).not.toBeChecked();
		expect(screen.getByText('Automatic import paused.')).toBeInTheDocument();

		await user.click(box);
		await waitFor(() => expect(puts()).toEqual([{ paused: true }, { paused: false }]));
		await waitFor(() => expect(fact('Automatic import')).toBe('On, every 6 hours'));
		expect(box).toBeChecked();
		expect(screen.getByText('Automatic import is on.')).toBeInTheDocument();
	});

	test('a failed pause turns the switch back on and says why', async () => {
		putFails = true;
		const user = userEvent.setup();
		render(Page);
		const box = await screen.findByRole('checkbox', { name: 'Import new releases automatically' });
		await user.click(box);
		await waitFor(() => expect(puts()).toEqual([{ paused: true }]));
		await waitFor(() => expect(box).toBeChecked());
		expect(fact('Automatic import')).toBe('On, every 6 hours');
		expect(document.querySelector('.companion-auto .form-status.is-error')?.textContent).not.toBe('');
	});

	/** One look of the page at a running import */
	const poll = () => vi.advanceTimersByTimeAsync(3100);

	const imported: State = {
		...running,
		importing: false,
		last_result: 'imported',
		last_import: 'companion-v0.0.16',
		last_check: '2026-12-11T09:00:00.000Z'
	};

	test('Import latest release still imports while the automatic import is paused', async () => {
		state = { ...running, paused: true, paused_by: 'anna', paused_at: '2026-11-30T08:00:00.000Z' };
		vi.useFakeTimers({ shouldAdvanceTime: true });
		const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
		render(Page);
		await screen.findByRole('checkbox', { name: 'Import new releases automatically' });
		after = [
			{ ...state, importing: true },
			{ ...imported, paused: true }
		];
		await user.click(screen.getByRole('button', { name: 'Import latest release' }));
		expect(calls.some((c) => c.method === 'POST' && c.path === '/api/companion-releases/sync')).toBe(true);
		await poll();
		await poll();
		await poll();
		await waitFor(() => expect(screen.getByText('Imported companion-v0.0.16.')).toBeInTheDocument());
	});

	// The server answers once the release's tag is checked and downloads its
	// files after the answer, which takes minutes on a slow line: the page
	// shows the import running until the state says it ended, then its result
	test('a slow import shows that it runs until it has ended, then its result', async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
		render(Page);
		await screen.findByRole('checkbox', { name: 'Import new releases automatically' });
		after = [{ ...running, importing: true }, { ...running, importing: true }, imported];
		await user.click(screen.getByRole('button', { name: 'Import latest release' }));
		expect(await screen.findByText('Downloading and checking the latest release…')).toBeInTheDocument();
		await poll();
		expect(screen.getByText('Downloading and checking the latest release…')).toBeInTheDocument();
		expect(screen.queryByText('Imported companion-v0.0.16.')).toBeNull();
		await poll();
		await poll();
		await poll();
		await waitFor(() => expect(screen.getByText('Imported companion-v0.0.16.')).toBeInTheDocument());
	});

	test('Import while another import runs waits for that one and shows what it came to', async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
		syncAnswer = () =>
			json(409, {
				success: false,
				error: 'An import of the Companion release is already running. Try again when it has ended.',
				code: 'import_running'
			});
		render(Page);
		await screen.findByRole('checkbox', { name: 'Import new releases automatically' });
		after = [
			{ ...running, importing: true },
			{ ...running, importing: false, last_result: 'failed', last_error: 'dial tcp: connection reset' }
		];
		await user.click(screen.getByRole('button', { name: 'Import latest release' }));
		expect(await screen.findByText('Downloading and checking the latest release…')).toBeInTheDocument();
		await poll();
		// still waiting for the other import, no error yet
		expect(screen.getByText('Downloading and checking the latest release…')).toBeInTheDocument();
		expect(document.querySelector('.form-status.is-error')).toBeNull();
		await poll();
		await waitFor(() =>
			expect(document.querySelector('.form-status.is-error')?.textContent).toContain(
				'The request could not be completed.'
			)
		);
	});

	test('a page opened while an import runs shows it running and then its result', async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		state = { ...running, importing: true };
		after = [{ ...running, importing: true }, imported];
		render(Page);
		expect(await screen.findByText('Downloading and checking the latest release…')).toBeInTheDocument();
		await poll();
		await poll();
		await poll();
		await waitFor(() => expect(screen.getByText('Imported companion-v0.0.16.')).toBeInTheDocument());
		expect(calls.some((c) => c.method === 'POST')).toBe(false);
	});

	test('without enrollment.manage the section is not there and nothing is asked', async () => {
		session.permissions = ['enrollment.approve'];
		render(Page);
		expect(screen.queryByRole('heading', { name: 'Automatic updates' })).toBeNull();
		expect(calls.some((c) => c.path === '/api/companion-releases/auto-import')).toBe(false);
	});
});
