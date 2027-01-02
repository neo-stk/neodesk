/**
 * The file sheet of the remote viewer (src/lib/remote/client/file-modal.ts)
 * with fake sessions: what it listens to when it moves between devices, and
 * the actions it offers for the file transfer of each kind of session.
 */
import { describe, expect, test, vi } from 'vitest';
import { CDAPFileTransfer } from '../../../src/lib/remote/client/cdap-filetransfer.ts';
import { FileTransferModal, type FileSheetTransfer } from '../../../src/lib/remote/client/file-modal.ts';
import { RDFileTransfer } from '../../../src/lib/remote/client/filetransfer.ts';
import { MeshFileTransfer } from '../../../src/lib/remote/client/mesh-files.ts';
import { session } from './file-sheet-session.ts';

const remotePath = (sheet: FileTransferModal) => sheet._el?.querySelector('.ft-remote-path')?.textContent;

describe('the file sheet moving between sessions', () => {
	test('listens to each session once, and only the session it shows repaints it', () => {
		const a = session('900100001');
		const b = session('900100002');
		const sheet = new FileTransferModal();
		sheet.open(a);
		sheet.open(b);
		sheet.open(a);
		expect(a.listeners.get('file_dir')).toHaveLength(1);
		a.emit('file_dir', { path: '/a', entries: [] });
		expect(remotePath(sheet)).toBe('/a');
		b.emit('file_dir', { path: '/b', entries: [] });
		expect(remotePath(sheet)).toBe('/a');
		sheet.close();
	});

	test('a new client for the same device gets the sheet too', () => {
		const first = session('900100001');
		const again = session('900100001');
		const sheet = new FileTransferModal();
		sheet.open(first);
		sheet.open(again);
		again.emit('file_dir', { path: '/again', entries: [] });
		expect(remotePath(sheet)).toBe('/again');
		sheet.close();
	});
});

describe('the actions the sheet offers', () => {
	const entries = [
		{ name: 'docs', isDir: true, size: 0, entryType: 0 },
		{ name: 'a.txt', isDir: false, size: 3, entryType: 4 }
	];

	/** The sheet on a session, the remote folder listed; what each menu and the toolbar offer */
	function offers(transfer: FileSheetTransfer) {
		const s = session('900100001', transfer);
		s.client.fileTransfer = transfer;
		const sheet = new FileTransferModal();
		sheet.open(s);
		s.emit('file_dir', { path: '/home', entries });
		const menu = (open: () => void) => {
			open();
			const items = [...(sheet._contextMenu?.querySelectorAll('.ft-context-item') ?? [])].map(
				(b) => b.textContent
			);
			sheet._hideContextMenu();
			return items;
		};
		const rows = sheet._el!.querySelectorAll<HTMLElement>('.ft-remote-list .ft-row');
		const rightClick = (row: HTMLElement) => () =>
			row.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true }));
		const toolbar = (sel: string) => sheet._el!.querySelector<HTMLElement>(sel)!.style.display !== 'none';
		const result = {
			folder: menu(rightClick(rows[0]!)),
			file: menu(rightClick(rows[1]!)),
			localFolder: menu(() =>
				sheet._showLocalContextMenu(new MouseEvent('contextmenu'), {
					name: 'pics',
					isDir: true,
					path: '/pics'
				} as never)
			),
			newFolder: toolbar('.ft-remote-new-folder'),
			showHidden: toolbar('.ft-remote-hidden')
		};
		sheet.close();
		return result;
	}

	const base = (): FileSheetTransfer => ({
		browseDir: vi.fn(),
		browseParent: vi.fn(),
		uploadFile: vi.fn(),
		downloadFile: vi.fn(),
		cancelTransfer: vi.fn(),
		enabled: true,
		currentPath: '/home'
	});

	test('a RustDesk session: everything', () => {
		expect(
			offers({
				...base(),
				createDir: vi.fn(),
				rename: vi.fn(),
				removeDir: vi.fn(),
				removeFile: vi.fn(),
				setShowHidden: vi.fn(),
				uploadFolder: vi.fn(),
				downloadFolderAsZip: vi.fn()
			})
		).toEqual({
			folder: [
				'folder_openOpen',
				'folder_zipDownload folder',
				'drive_file_rename_outlineRename',
				'delete_outlineDelete'
			],
			file: ['downloadDownload', 'drive_file_rename_outlineRename', 'delete_outlineDelete'],
			localFolder: ['folder_openOpen', 'drive_folder_uploadUpload folder'],
			newFolder: true,
			showHidden: true
		});
	});

	test('a CDAP session: no new folder, rename, delete or folder transfers', () => {
		const cdap = new CDAPFileTransfer({ deviceId: 'cdap-1', emit: () => {} });
		vi.spyOn(cdap, 'browseDir').mockImplementation(() => {});
		expect(offers(cdap)).toEqual({
			folder: ['folder_openOpen'],
			file: ['downloadDownload'],
			localFolder: ['folder_openOpen'],
			newFolder: false,
			showHidden: true
		});
	});

	test('a mesh session: no hidden files, rename or folder transfers', () => {
		const mesh = new MeshFileTransfer('mesh01', () => {});
		vi.spyOn(mesh, 'browseDir').mockImplementation(() => {});
		expect(offers(mesh)).toEqual({
			folder: ['folder_openOpen', 'delete_outlineDelete'],
			file: ['downloadDownload', 'delete_outlineDelete'],
			localFolder: ['folder_openOpen'],
			newFolder: true,
			showHidden: false
		});
	});
});

test('a change that was not made is said above the list until another folder is open', () => {
	const s = session('900100001', { currentPath: '/srv' });
	const sheet = new FileTransferModal();
	sheet.open(s);
	const note = () => sheet._el!.querySelector('.ft-note')!.textContent;
	s.emit('file_dir', { path: '/srv', entries: [] });
	s.emit('file_action_error', { action: 'remove_dir', path: '/srv/old', error: 'access' });
	expect(note()).toBe("old couldn't be deleted: access is denied or a program has it open");
	s.emit('file_action_error', { action: 'remove_dir', path: '/srv/old/sub/a.txt', error: 'in use' });
	expect(note()).toBe("old/sub/a.txt couldn't be deleted: in use");
	s.emit('file_action_error', { action: 'remove_file', path: '/srv/$&.txt', error: 'os error 13 {name}' });
	expect(note()).toBe("$&.txt couldn't be deleted: os error 13 {name}");
	// The list is read again after a change
	s.emit('file_dir', { path: '/srv', entries: [] });
	expect(note()).not.toBe('');
	s.emit('file_dir', { path: '/home', entries: [] });
	expect(note()).toBe('');
	sheet.close();
});

describe('overwrite prompts', () => {
	test('concurrent overwrite prompts queue in order and survive closing and reopening the sheet', () => {
		const confirmOverwrite = vi.fn();
		const s = session('900100001', { confirmOverwrite });
		const sheet = new FileTransferModal();
		sheet.open(s);

		s.emit('file_transfer_overwrite_prompt', { id: 1, fileName: 'first.txt' });
		s.emit('file_transfer_overwrite_prompt', { id: 2, fileName: 'second.txt' });

		const dlg = sheet._el!.querySelector<HTMLElement>('.ft-overwrite-dialog')!;
		const msg = () => sheet._el!.querySelector('.ft-overwrite-message')!.textContent;
		expect(dlg.hidden).toBe(false);
		expect(msg()).toContain('first.txt');

		// Closing and reopening on the same session restores the waiting prompt
		sheet.close();
		expect(dlg.hidden).toBe(true);
		sheet.open(s);
		expect(dlg.hidden).toBe(false);
		expect(msg()).toContain('first.txt');

		sheet._el!.querySelector<HTMLButtonElement>('.ft-overwrite-confirm')!.click();
		expect(confirmOverwrite).toHaveBeenCalledWith(1, false, false);
		expect(dlg.hidden).toBe(false);
		expect(msg()).toContain('second.txt');

		sheet._el!.querySelector<HTMLButtonElement>('.ft-overwrite-skip')!.click();
		expect(confirmOverwrite).toHaveBeenCalledWith(2, true, false);
		expect(dlg.hidden).toBe(true);
		sheet.close();
	});

	test('confirmOverwrite with applyToAll resolves every pending overwrite transfer', () => {
		const ft = new RDFileTransfer({ proto: {} as never, sendMessage: vi.fn(), emit: () => {} });
		const first = vi.fn();
		const second = vi.fn();
		ft._pendingOverwrite.set(1, { resolve: first });
		ft._pendingOverwrite.set(2, { resolve: second });

		ft.confirmOverwrite(1, false, true);
		expect(first).toHaveBeenCalledWith(false);
		expect(second).toHaveBeenCalledWith(false);
		expect(ft._pendingOverwrite.size).toBe(0);
	});

	test('pending overwrite prompts survive switching the sheet to another session and back', () => {
		const ft = new RDFileTransfer({ proto: {} as never, sendMessage: vi.fn(), emit: () => {} });
		const first = vi.fn();
		const second = vi.fn();
		ft._pendingOverwrite.set(1, {
			resolve: first,
			prompt: { id: 1, fileName: 'alpha.txt', fileSize: 10, remotePath: '/alpha.txt' }
		});
		ft._pendingOverwrite.set(2, {
			resolve: second,
			prompt: { id: 2, fileName: 'beta.txt', fileSize: 20, remotePath: '/beta.txt' }
		});
		vi.spyOn(ft, 'browseDir').mockImplementation(() => {});

		const a = session('900100001');
		a.client.fileTransfer = ft;
		const b = session('900100002');
		const sheet = new FileTransferModal();

		// Switch to another session while prompts wait on session A, then switch back to A
		sheet.open(b);
		sheet.open(a);

		const dlg = sheet._el!.querySelector<HTMLElement>('.ft-overwrite-dialog')!;
		const msg = () => sheet._el!.querySelector('.ft-overwrite-message')!.textContent;
		expect(dlg.hidden).toBe(false);
		expect(msg()).toContain('alpha.txt');

		sheet._el!.querySelector<HTMLButtonElement>('.ft-overwrite-confirm')!.click();
		expect(first).toHaveBeenCalledWith(false);
		expect(dlg.hidden).toBe(false);
		expect(msg()).toContain('beta.txt');

		sheet._el!.querySelector<HTMLButtonElement>('.ft-overwrite-skip')!.click();
		expect(second).toHaveBeenCalledWith(true);
		expect(dlg.hidden).toBe(true);
		sheet.close();
	});

	test('a skipped upload shows Skipped instead of Uploaded at 100%', () => {
		const s = session('900100001');
		const sheet = new FileTransferModal();
		sheet.open(s);

		s.emit('file_transfer_start', { id: 10, type: 'upload', fileName: 'dup.txt', fileSize: 1024 });
		s.emit('file_transfer_complete', {
			id: 10,
			type: 'upload',
			fileName: 'dup.txt',
			fileSize: 1024,
			skipped: true
		});

		const row = sheet._el!.querySelector<HTMLElement>('.ft-transfer-row[data-id="10"]')!;
		expect(row.classList.contains('done')).toBe(false);
		expect(row.classList.contains('skipped')).toBe(true);
		expect(row.querySelector('.ft-transfer-status')!.textContent).toBe('Skipped');
		expect(row.querySelector<HTMLElement>('.ft-transfer-fill')!.style.width).toBe('0%');
		sheet.close();
	});
});

describe('sizes in the file list', () => {
	test("decimal units in the reader's format: 1,500,000 bytes are 1.5 MB", async () => {
		const { setFormatPrefs } = await import('#lib/i18n/prefs.svelte.ts');
		setFormatPrefs({ formats: 'en-GB' });
		const a = session('900100001');
		const sheet = new FileTransferModal();
		sheet.open(a);
		a.emit('file_dir', {
			path: '/a',
			entries: [
				{ name: 'report.pdf', size: 1_500_000, isDir: false },
				{ name: 'note.txt', size: 742_400, isDir: false }
			]
		});
		const sizes = [...(sheet._el?.querySelectorAll('.ft-row-size') ?? [])]
			.map((e) => e.textContent)
			.filter(Boolean);
		expect(sizes).toEqual(expect.arrayContaining(['1.5 MB', '742 kB']));
		sheet.close();
		setFormatPrefs({ formats: 'auto' });
	});
});
