/**
 * Server › Backups as one settings page: backups go to a folder (the
 * network share login is gone, L122); the schedule and "Keep update
 * backups" are saved by one bar; "keep all" is a switch, not 0; the
 * switch is not there before the saved schedule is, so a first click
 * cannot be undone by the load; the restore is three steps.
 */
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

vi.mock('$app/state', () => ({ page: { url: new URL('http://localhost/server/backups'), state: {} } }));
vi.mock('$app/paths', () => ({ resolve: (p: string) => p || '/', asset: (p: string) => '/' + p }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(), beforeNavigate: vi.fn(), replaceState: vi.fn() }));

const schedule = vi.hoisted(() => ({
	resolve: null as null | (() => void)
}));

/** The state of the database's repair: nothing damaged, nothing repaired */
const repair = vi.hoisted(() => (change: Partial<DatabaseRepair> = {}): DatabaseRepair => ({
	damaged: [],
	index: [],
	refused: '',
	emptied: [],
	holding_backups: [],
	at: null,
	error: '',
	restarts: true,
	step_up: { password: true, code: false, passkey: false, app: false },
	kept_file: null,
	...change
}));

vi.mock('#lib/api/settings-system.ts', async (orig) => ({
	...(await orig<typeof import('../../../src/lib/api/settings-system.ts')>()),
	getBackupStats: vi.fn(async () => ({
		users: 1,
		settings: 1,
		folders: 0,
		user_groups: 0,
		device_groups: 0,
		strategies: 0,
		backend: 'neodesk',
		db_type: 'sqlite',
		components: { env: false, go_priv_key: true, go_api_key: true, uploads: 0 },
		parts: [
			{ id: 'database', included: true, files: 1, secret: true },
			{ id: 'env', included: false, reason: 'docker', files: 0, secret: true }
		]
	})),
	restoreBackup: vi.fn(),
	getBackupSchedule: vi.fn(async () => {
		if (schedule.resolve === null) {
			await new Promise<void>((r) => (schedule.resolve = r));
		}
		return {
			schedule: {
				enabled: false,
				interval_hours: 24,
				retention_count: 7,
				destination_type: 'local',
				destination_path: '',
				time_of_day: ''
			},
			status: null,
			next: { at: null, time_zone: 'UTC' }
		};
	}),
	saveBackupSchedule: vi.fn(async () => ({})),
	getBackupRetention: vi.fn(async () => ({ count: 0, source: 'unset' })),
	setBackupRetention: vi.fn(async () => ({})),
	checkBackup: vi.fn(async (): Promise<{ missing: string[]; incomplete: boolean }> => ({
		missing: [],
		incomplete: false
	})),
	listUpdateBackups: vi.fn(async () => []),
	getDatabaseRepair: vi.fn(async () => repair()),
	repairDatabase: vi.fn(async () => repair()),
	deleteDamagedFile: vi.fn(async () => repair())
}));

import * as api from '../../../src/lib/api/settings-system.ts';
import type { DatabaseRepair } from '../../../src/lib/api/settings-system.ts';
import BackupTab from '../../../src/lib/settings/tabs/BackupTab.svelte';
import { formatDateTime } from '#lib/i18n/format.ts';
import { goLogin } from '../../../src/lib/shell/session-guard.svelte.ts';
import { session } from '../../../src/lib/state/session.svelte.ts';

const requests: string[] = [];

beforeEach(() => {
	session.isSuperAdmin = true;
	session.permissions = ['server.config'];
	schedule.resolve = () => {};
	requests.length = 0;
	vi.mocked(api.saveBackupSchedule).mockClear();
	vi.mocked(api.setBackupRetention).mockClear();
	vi.stubGlobal(
		'fetch',
		vi.fn(async (input: RequestInfo | URL) => {
			requests.push(String(input));
			return new Response('{"success":false}', {
				status: 404,
				headers: { 'Content-Type': 'application/json' }
			});
		})
	);
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	session.isSuperAdmin = false;
	session.permissions = [];
});

async function ready() {
	return screen.findByRole('checkbox', { name: 'Make backups on a schedule' });
}

describe('Backups page', () => {
	test('has the schedule and its folder, and no network share login', async () => {
		render(BackupTab);
		expect(await screen.findByRole('heading', { level: 2, name: 'Scheduled backups' })).toBeTruthy();
		expect(document.getElementById('scheduled-backup-smb-panel')).toBeNull();
		expect(screen.queryByLabelText('backup.smb_host')).toBeNull();
		expect(requests.filter((url) => url.includes('/backup/smb'))).toEqual([]);
	});

	test('a server admin with server.config sees why the full backup actions are missing', async () => {
		// The server lets only super admins download, schedule or restore full backups (L387)
		session.isSuperAdmin = false;
		render(BackupTab);
		expect(await screen.findByText('settings.backup_tab.super_admin_only')).toBeTruthy();
		expect(document.getElementById('backup-download-btn')).toBeNull();
		expect(document.getElementById('scheduled-backup-panel')).toBeNull();
		expect(document.getElementById('backup-restore')).toBeNull();
		// "Keep update backups" is theirs to set
		expect(await screen.findByRole('group', { name: 'settings.updates_tab.retention_label' })).toBeTruthy();
	});

	test('the schedule switch appears only with the saved schedule, so a first click sticks', async () => {
		schedule.resolve = null;
		render(BackupTab);
		await screen.findByRole('heading', { level: 2, name: 'Make a backup' });
		expect(screen.queryByRole('checkbox', { name: 'Make backups on a schedule' })).toBeNull();
		await vi.waitFor(() => expect(schedule.resolve).not.toBeNull());
		(schedule.resolve as unknown as () => void)();
		const enable = await ready();
		await userEvent.click(enable);
		expect(enable).toBeChecked();
		expect(screen.getByText('1 unsaved change')).toBeTruthy();
	});

	test('every night at 02:00, keep 14, and keep 10 update backups: one Save for all of it', async () => {
		const user = userEvent.setup();
		render(BackupTab);
		await user.click(await ready());
		await user.selectOptions(screen.getByRole('combobox', { name: 'How often' }), 'Every day');
		await user.selectOptions(screen.getByRole('combobox', { name: 'Time of day' }), '02:00');
		const keep = screen.getByRole('spinbutton', { name: 'backup.schedule_retention' });
		await user.clear(keep);
		await user.type(keep, '14');
		// Update backups: "Keep all" is a switch, the number appears when it is off
		const updates = screen.getByRole('group', { name: 'settings.updates_tab.retention_label' });
		const all = within(updates).getByRole('checkbox', { name: 'Keep all update backups' });
		expect(all).toBeChecked();
		await user.click(all);
		const count = within(updates).getByRole('spinbutton', { name: 'Keep this many' });
		await user.clear(count);
		await user.type(count, '10');

		// One bar, one Save; no per-group save buttons
		expect(screen.queryByRole('button', { name: /Save schedule|Save number/ })).toBeNull();
		expect(screen.getByText('4 unsaved changes')).toBeTruthy();
		expect(screen.getByText('When you save, the next backup runs on the new schedule.')).toBeTruthy();
		await user.click(screen.getByRole('button', { name: 'Save changes' }));

		await vi.waitFor(() =>
			expect(api.saveBackupSchedule).toHaveBeenCalledWith({
				enabled: true,
				interval_hours: 24,
				time_of_day: '02:00',
				retention_count: 14,
				destination_type: 'local',
				destination_path: ''
			})
		);
		expect(api.setBackupRetention).toHaveBeenCalledWith(10);
		await vi.waitFor(() => expect(screen.queryByText(/^\d+ unsaved changes?$/)).toBeNull());
	});

	test('"Keep all update backups" saves the 0 the server stores for all', async () => {
		vi.mocked(api.getBackupRetention).mockResolvedValueOnce({ count: 5, source: 'database' });
		const user = userEvent.setup();
		render(BackupTab);
		await ready();
		const all = await screen.findByRole('checkbox', { name: 'Keep all update backups' });
		expect(all).not.toBeChecked();
		await user.click(all);
		await user.click(screen.getByRole('button', { name: 'Save changes' }));
		await vi.waitFor(() => expect(api.setBackupRetention).toHaveBeenCalledWith(0));
		// Only what changed is saved
		expect(api.saveBackupSchedule).not.toHaveBeenCalled();
	});

	test('a refused number keeps the changes and says why', async () => {
		const user = userEvent.setup();
		render(BackupTab);
		await user.click(await ready());
		const keep = screen.getByRole('spinbutton', { name: 'backup.schedule_retention' });
		await user.clear(keep);
		await user.type(keep, '0');
		expect(keep).toHaveAttribute('aria-invalid', 'true');
		await user.click(screen.getByRole('button', { name: 'Save changes' }));
		expect(api.saveBackupSchedule).not.toHaveBeenCalled();
		expect(screen.getAllByText('Enter a whole number from 1 to 365.').length).toBeGreaterThan(0);
		// On and the refused number stay unsaved
		expect(screen.getByText('2 unsaved changes')).toBeTruthy();
	});

	test('no side column: what a backup holds is a group of the page, and the secrets warning sits once on Make a backup', async () => {
		render(BackupTab);
		await ready();
		// Rows get the page's width: nothing beside them pushes them into one column
		expect(document.querySelector('.settings-summary')).toBeNull();
		const contents = await screen.findByRole('region', { name: 'What a backup holds now' });
		await within(contents).findByText('In a backup');
		expect(within(contents).getByText('Left out')).toBeTruthy();
		expect(contents.querySelector('#backup-stat-users')).not.toBeNull();
		// It comes after the settings, so the backup actions and the schedule are first
		const order = [...document.querySelectorAll('section.settings-group')].map((g) => g.id);
		expect(order.indexOf('backup-contents')).toBeGreaterThan(order.indexOf('backup-restore'));
		const make = screen.getByRole('region', { name: 'Make a backup' });
		await vi.waitFor(() => expect(within(make).getByText(/backup_tab\.warning/)).toBeTruthy());
		expect(screen.getAllByText(/backup_tab\.warning/)).toHaveLength(1);
	});

	test('the danger zone shows only once there are update backups to delete', async () => {
		render(BackupTab);
		await ready();
		await vi.waitFor(() => expect(api.listUpdateBackups).toHaveBeenCalled());
		expect(screen.queryByRole('button', { name: /Delete older update backups/ })).toBeNull();
		cleanup();
		const one = { timestamp: null, sha: 'abc1234', fileCount: 1, filesBackedUp: 1, size_bytes: 10 };
		vi.mocked(api.listUpdateBackups).mockResolvedValueOnce([
			{ ...one, name: 'update-a' },
			{ ...one, name: 'update-b' }
		]);
		render(BackupTab);
		await ready();
		expect(await screen.findByRole('button', { name: /Delete older update backups/ })).toBeTruthy();
	});

	test('restore: a file, then what to restore, then a red confirmation that names it', async () => {
		const user = userEvent.setup();
		render(BackupTab);
		await ready();
		const steps = screen.getAllByRole('listitem').filter((li) => li.classList.contains('restore-step'));
		expect(steps).toHaveLength(3);
		expect(steps[0]).toHaveAttribute('aria-current', 'step');
		// Nothing red before anything dangerous is chosen
		expect(
			document.querySelector('#backup-restore .btn-danger, #backup-restore .btn-danger-quiet')
		).toBeNull();

		// The page binds the input's files both ways: give the input a list it may also set
		const input = screen.getByLabelText('settings.backup_tab.restore_file') as HTMLInputElement;
		const archive = new File([new Uint8Array([0x1f, 0x8b])], 'neodesk-backup.tar.gz', {
			type: 'application/gzip'
		});
		Object.defineProperty(input, 'files', {
			value: { 0: archive, length: 1, item: () => archive },
			writable: true,
			configurable: true
		});
		await fireEvent.change(input);
		expect(steps[1]).toHaveAttribute('aria-current', 'step');
		const start = screen.getByRole('button', { name: 'Review and restore…' });
		expect(start).toBeDisabled();
		await user.click(screen.getByRole('checkbox', { name: /settings.backup_tab.opt_uploads/ }));
		await user.click(start);
		const dialog = await screen.findByRole('dialog');
		expect(dialog).toHaveTextContent('settings.backup_tab.opt_uploads');
		expect(dialog).toHaveTextContent(/is lost/);
		expect(within(dialog).getByRole('button', { name: 'settings.backup_tab.confirm_button' })).toHaveClass(
			'btn-danger'
		);
		expect(steps[2]).toHaveAttribute('aria-current', 'step');
	});

	test('restore: signs everyone out, and its result waits for the sign-in page', async () => {
		const user = userEvent.setup();
		const assign = vi.fn();
		vi.stubGlobal('location', { pathname: '/server/backups', search: '', assign });
		vi.mocked(api.restoreBackup).mockImplementationOnce(async () => {
			// another request of the page finds its session gone while the restore runs
			goLogin('session_revoked');
			return {
				type: 'full',
				restored: ['database (90 tables)'],
				skipped: [],
				warnings: [],
				requires_restart: false,
				backed_up_at: null,
				signed_out: true,
				compared: true,
				accounts_back: ['leaver'],
				accounts_back_enabled: [],
				org_accounts_back: ['guest (Acme)'],
				missing: [],
				incomplete: false,
				filled: []
			};
		});
		render(BackupTab);
		await ready();
		const input = screen.getByLabelText('settings.backup_tab.restore_file') as HTMLInputElement;
		const archive = new File([new Uint8Array([0x1f, 0x8b])], 'neodesk-backup.tar.gz');
		Object.defineProperty(input, 'files', {
			value: { 0: archive, length: 1, item: () => archive },
			writable: true,
			configurable: true
		});
		await fireEvent.change(input);
		await user.click(screen.getByRole('checkbox', { name: /settings.backup_tab.opt_database/ }));
		await user.click(screen.getByRole('button', { name: 'Review and restore…' }));
		const asks = await screen.findByRole('dialog');
		expect(asks).toHaveTextContent(/Everyone is signed out\..*Sign in afterwards with an account/);
		await user.click(within(asks).getByRole('button', { name: 'settings.backup_tab.confirm_button' }));

		const result = await screen.findByRole('dialog', { name: 'settings.backup_tab.restore_title' });
		expect(result).toHaveTextContent('you can enable them: leaver');
		expect(result).toHaveTextContent('password=...: guest (Acme)');
		expect(result).not.toHaveTextContent('does not know what was revoked');
		expect(result).not.toHaveTextContent('reset-password');
		expect(assign).not.toHaveBeenCalled();
		await user.click(within(result).getByRole('button', { name: 'auth.login' }));
		expect(assign).toHaveBeenCalledTimes(1);
		expect(assign.mock.calls[0]?.[0]).toMatch(/^\/login\?/);
	});

	test('restore: a backup without the accounts says so and needs a yes of its own', async () => {
		vi.mocked(api.checkBackup).mockResolvedValueOnce({ missing: ['users'], incomplete: true });
		vi.mocked(api.restoreBackup).mockResolvedValue({
			type: 'full',
			restored: [],
			skipped: [],
			warnings: [],
			requires_restart: false,
			backed_up_at: null,
			missing: ['users'],
			incomplete: true,
			signed_out: false,
			compared: true,
			accounts_back: [],
			accounts_back_enabled: [],
			org_accounts_back: [],
			filled: []
		});
		const user = userEvent.setup();
		render(BackupTab);
		await ready();
		const input = screen.getByLabelText('settings.backup_tab.restore_file') as HTMLInputElement;
		const archive = new File([new Uint8Array([0x1f, 0x8b])], 'neodesk-backup.tar.gz');
		Object.defineProperty(input, 'files', {
			value: { 0: archive, length: 1, item: () => archive },
			writable: true,
			configurable: true
		});
		await fireEvent.change(input);
		await user.click(screen.getByRole('checkbox', { name: /settings.backup_tab.opt_database/ }));
		await user.click(screen.getByRole('button', { name: 'Review and restore…' }));
		const dialog = await screen.findByRole('dialog');
		expect(api.checkBackup).toHaveBeenCalledWith(archive);
		expect(api.restoreBackup).not.toHaveBeenCalled();
		expect(dialog).toHaveTextContent('backups_page.restore_incomplete');
		expect(dialog).not.toHaveTextContent('Sign in afterwards with an account');
		const go = within(dialog).getByRole('button', { name: 'settings.backup_tab.confirm_button' });
		expect(go).toBeDisabled();
		await user.click(within(dialog).getByRole('checkbox', { name: 'backups_page.restore_without_accounts' }));
		await user.click(go);
		await vi.waitFor(() => expect(api.restoreBackup).toHaveBeenCalledTimes(1));
		expect(vi.mocked(api.restoreBackup).mock.calls[0]?.[1]).toMatchObject({
			restore_database: true,
			allow_missing_accounts: true
		});
	});

	test('restore: the page shows the restored schedule and keeps what is typed but not saved', async () => {
		const restored = {
			schedule: {
				enabled: true,
				interval_hours: 168,
				retention_count: 30,
				destination_type: 'path' as const,
				destination_path: '/mnt/restored',
				time_of_day: ''
			},
			status: null,
			next: { at: null, time_zone: 'UTC' }
		};
		vi.mocked(api.restoreBackup).mockImplementationOnce(async () => {
			vi.mocked(api.getBackupSchedule).mockResolvedValueOnce(restored);
			return {
				type: 'json',
				restored: ['settings'],
				skipped: [],
				warnings: [],
				requires_restart: false,
				backed_up_at: null,
				signed_out: false,
				compared: true,
				accounts_back: [],
				accounts_back_enabled: [],
				org_accounts_back: [],
				missing: [],
				incomplete: false,
				filled: []
			};
		});
		const user = userEvent.setup();
		render(BackupTab);
		await user.click(await ready());
		const keep = () => screen.getByRole('spinbutton', { name: 'backup.schedule_retention' });
		await fireEvent.input(keep(), { target: { value: '9' } });
		vi.mocked(api.getBackupStats).mockClear();

		const input = screen.getByLabelText('settings.backup_tab.restore_file') as HTMLInputElement;
		const settingsFile = new File(['{}'], 'neodesk-settings.json');
		Object.defineProperty(input, 'files', {
			value: { 0: settingsFile, length: 1, item: () => settingsFile },
			writable: true,
			configurable: true
		});
		await fireEvent.change(input);
		await user.click(screen.getByRole('button', { name: 'Review and restore…' }));
		const dialog = await screen.findByRole('dialog');
		await user.click(within(dialog).getByRole('button', { name: 'settings.backup_tab.confirm_button' }));

		await vi.waitFor(() =>
			expect(document.getElementById('scheduled-backup-path-control')).toHaveValue('/mnt/restored')
		);
		expect(keep()).toHaveValue(9);
		expect(api.getBackupStats).toHaveBeenCalled();
		await user.click(screen.getByRole('button', { name: /^Save/ }));
		await vi.waitFor(() => expect(api.saveBackupSchedule).toHaveBeenCalled());
		expect(vi.mocked(api.saveBackupSchedule).mock.calls[0]?.[0]).toMatchObject({
			interval_hours: 168,
			retention_count: 9,
			destination_path: '/mnt/restored'
		});
	});

	test("says when the next backup runs in the server's time zone, with its name", async () => {
		// 13:00 UTC is 02:00 the next day in Auckland, whatever the browser's zone
		const at = '2099-03-14T13:00:00.000Z';
		session.serverTimeZone = 'Pacific/Auckland';
		vi.mocked(api.getBackupSchedule).mockResolvedValueOnce({
			schedule: {
				enabled: true,
				interval_hours: 24,
				retention_count: 7,
				destination_type: 'local',
				destination_path: '',
				time_of_day: '02:00'
			},
			status: null,
			next: { at, time_zone: 'Pacific/Auckland' }
		} as Awaited<ReturnType<typeof api.getBackupSchedule>>);
		render(BackupTab);
		await ready();
		const when = formatDateTime(at, { timeZone: 'Pacific/Auckland' });
		expect(when).toBe('Mar 15, 2099, 2:00 AM Pacific/Auckland');
		await vi.waitFor(() =>
			expect(document.body.textContent?.match(/The next backup runs on this schedule: [^.]*\./)?.[0]).toBe(
				`The next backup runs on this schedule: ${when}.`
			)
		);
		session.serverTimeZone = 'UTC';
	});

	test('a damaged table: what its loss means, and a repair with the password', async () => {
		vi.mocked(api.getDatabaseRepair).mockResolvedValueOnce(
			repair({
				damaged: [
					{ name: 'audit_log', label: 'Audit log', loss: 'Its entries are gone' },
					{ name: 'dlp_events' }
				]
			})
		);
		const user = userEvent.setup();
		render(BackupTab);
		await user.click(await screen.findByRole('button', { name: 'backups_page.repair_button' }));
		expect(document.getElementById('database-damaged')).toHaveTextContent('Audit log: Its entries are gone');
		expect(document.getElementById('database-damaged')).not.toHaveTextContent('audit_log');
		const dialog = await screen.findByRole('dialog');
		await user.type(within(dialog).getByLabelText(/confirm_password/), 'secret');
		await user.click(within(dialog).getByRole('button', { name: 'backups_page.repair_confirm' }));
		expect(api.repairDatabase).toHaveBeenCalledWith(['audit_log', 'dlp_events'], { password: 'secret' });
		expect(await screen.findByText('backups_page.repair_running')).toBeTruthy();
	});

	test('a database no repair helps has the reason and no button', async () => {
		vi.mocked(api.getDatabaseRepair).mockResolvedValueOnce(
			repair({ damaged: [{ name: 'users', label: 'Users' }], refused: 'The server needs it' })
		);
		render(BackupTab);
		expect(await screen.findByText('The server needs it')).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'backups_page.repair_button' })).toBeNull();
	});

	test('after a repair a restore fills only the emptied tables, without the parts with the whole database', async () => {
		vi.mocked(api.getDatabaseRepair).mockResolvedValueOnce(
			repair({
				emptied: [{ name: 'tickets', label: 'Tickets' }],
				holding_backups: [{ file: '/b/old.tar.gz', tables: [{ name: 'tickets', label: 'Tickets' }] }]
			})
		);
		vi.mocked(api.restoreBackup).mockClear();
		vi.mocked(api.restoreBackup).mockRejectedValueOnce(new Error('stop'));
		const user = userEvent.setup();
		render(BackupTab);
		await ready();
		const input = screen.getByLabelText('settings.backup_tab.restore_file') as HTMLInputElement;
		const archive = new File([new Uint8Array([0x1f, 0x8b])], 'neodesk-backup.tar.gz');
		Object.defineProperty(input, 'files', {
			value: { 0: archive, length: 1, item: () => archive },
			writable: true,
			configurable: true
		});
		await fireEvent.change(input);
		const only = await screen.findByRole('checkbox', { name: /only_emptied/ });
		const database = screen.getByRole('checkbox', { name: /opt_database/ });
		const server = screen.getByRole('checkbox', { name: /opt_godb/ });
		expect(only).toBeChecked();
		expect(screen.getByText(/holding_backup/)).toBeTruthy();
		await user.click(only);
		await user.click(database);
		await user.click(only);
		expect(database).toBeDisabled();
		expect(database).not.toBeChecked();
		expect(server).toBeDisabled();
		await user.click(screen.getByRole('button', { name: 'Review and restore…' }));
		const dialog = await screen.findByRole('dialog');
		expect(dialog).toHaveTextContent('backups_page.confirm_emptied');
		expect(dialog).not.toHaveTextContent(/confirm_intro|is lost|Everyone is signed out/);
		await user.click(within(dialog).getByRole('button', { name: 'settings.backup_tab.confirm_button' }));
		expect(vi.mocked(api.restoreBackup).mock.calls[0]?.[1]).toEqual({
			restore_emptied: true,
			restore_database: false,
			restore_go_db: false,
			restore_uploads: false,
			restore_secrets: false,
			restore_env: false
		});
	});
});
