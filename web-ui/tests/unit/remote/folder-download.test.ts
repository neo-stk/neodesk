/**
 * "Download folder" in the browser viewer's file sheet (RustDesk file
 * transfer): the client walks the remote folder through the file transfer
 * protocol (read_dir), fetches every file, and saves one ZIP archive of the
 * folder. A fake device answers the file session's requests.
 */
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { FileTransferModal } from '../../../src/lib/remote/client/file-modal.ts';
import { RDFileTransfer } from '../../../src/lib/remote/client/filetransfer.ts';
import { FileResponse, type MessageInit } from '../../../src/lib/remote/client/generated/protos.ts';
import { RDProtocol } from '../../../src/lib/remote/client/protocol.ts';
import { buildZip, crc32 } from '../../../src/lib/remote/client/zip.ts';

/** The device's files: folders map to their entries, files to their text */
const TREE: Record<string, { name: string; dir?: boolean; drive?: boolean; text?: string }[]> = {
	'C:\\data': [{ name: 'docs', dir: true }],
	'C:\\data\\docs': [
		{ name: 'readme.txt', text: 'hello' },
		{ name: 'sub', dir: true },
		{ name: 'empty', dir: true }
	],
	'C:\\data\\docs\\sub': [{ name: 'notes.md', text: '# notes\nline two' }],
	'C:\\data\\docs\\empty': [],
	'C:\\odd': [{ name: 'box', dir: true }],
	'C:\\odd\\box': [
		{ name: '../out.txt', text: 'x' },
		{ name: '..\\out.txt', text: 'x' },
		{ name: '..', dir: true },
		{ name: '../drive', dir: true, drive: true },
		{ name: '.', dir: true },
		{ name: '', text: 'x' },
		{ name: 'in.txt', text: 'inside' }
	],
	'/srv': [{ name: 'box', dir: true }],
	'/srv/box': [{ name: 'a\\b.txt', text: 'one name' }],
	'/ops': [{ name: 'mix', dir: true }],
	'/ops/mix': [
		{ name: 'a_first.txt', text: 'first' },
		{ name: 'm_blocked.exe', text: 'MZ' },
		{ name: 'z_last.txt', text: 'last' }
	]
};
const FILES: Record<string, string> = {
	'C:\\data\\docs\\readme.txt': 'hello',
	'C:\\data\\docs\\sub\\notes.md': '# notes\nline two',
	'C:\\odd\\box\\in.txt': 'inside',
	'/srv/box/a\\b.txt': 'one name',
	'/ops/mix/a_first.txt': 'first',
	'/ops/mix/m_blocked.exe': 'MZ',
	'/ops/mix/z_last.txt': 'last'
};
const BLOCKED_MESSAGE = "This file is blocked by your organization's data protection policy.";

const enc = (s: string) => new Uint8Array(new TextEncoder().encode(s));

/**
 * A device behind the file session: answers read_dir, send and send_confirm like
 * RustDesk. `block` (a path predicate) refuses a file the way the data protection
 * gate does: an error instead of the file's bytes (#1464).
 */
function fakeDevice(ft: () => RDFileTransfer, block?: (path: string) => boolean) {
	const sends = new Map<number, string>();
	const answer = (resp: object) =>
		queueMicrotask(() =>
			ft().handleFileResponse(
				FileResponse.decode(FileResponse.encode(FileResponse.fromObject(resp)).finish())
			)
		);
	return (msg: MessageInit) => {
		const action = msg.fileAction;
		if (action?.readDir) {
			// An empty path is the device's home folder, as RustDesk answers it
			const path = action.readDir.path || 'C:\\data';
			const entries = (TREE[path] ?? []).map((e) => ({
				name: e.name,
				entryType: e.drive ? 3 : e.dir ? 0 : 4,
				size: e.text ? enc(e.text).length : 0,
				modifiedTime: 1_699_999_999
			}));
			answer({ dir: { id: 0, path, entries } });
		} else if (action?.send) {
			const id = Number(action.send.id);
			const path = action.send.path ?? '';
			sends.set(id, path);
			if (block?.(path)) {
				answer({ error: { id, fileNum: 0, error: BLOCKED_MESSAGE } });
				return;
			}
			answer({
				digest: { id, fileNum: 0, fileSize: enc(FILES[path] ?? '').length, lastModified: 1_699_999_999 }
			});
		} else if (action?.sendConfirm) {
			const id = Number(action.sendConfirm.id);
			const data = enc(FILES[sends.get(id) ?? ''] ?? '');
			answer({ block: { id, fileNum: 0, data, compressed: false, blkId: 0 } });
			answer({ done: { id, fileNum: 0 } });
		}
	};
}

/** The files of a stored (uncompressed) ZIP archive */
function unzip(bytes: Uint8Array): Record<string, string> {
	const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
	const out: Record<string, string> = {};
	const dec = new TextDecoder();
	let at = 0;
	while (view.getUint32(at, true) === 0x04034b50) {
		const size = view.getUint32(at + 18, true);
		const nameLen = view.getUint16(at + 26, true);
		const extra = view.getUint16(at + 28, true);
		const name = dec.decode(bytes.subarray(at + 30, at + 30 + nameLen));
		const start = at + 30 + nameLen + extra;
		out[name] = dec.decode(bytes.subarray(start, start + size));
		at = start + size;
	}
	return out;
}

let saved: Blob[] = [];
beforeEach(() => {
	saved = [];
	vi.spyOn(URL, 'createObjectURL').mockImplementation((b: Blob | MediaSource) => {
		if (b instanceof Blob) saved.push(b);
		return 'blob:zip';
	});
	vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {});
	vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
});
afterEach(() => vi.restoreAllMocks());

describe('Download folder in the browser', () => {
	test('saves the remote folder as one ZIP archive, sub-folders and empty folders included', async () => {
		const alert = vi.spyOn(window, 'alert').mockImplementation(() => {});
		const proto = new RDProtocol();
		await proto.load();
		let device: (msg: MessageInit) => void = () => {};
		const events: [string, unknown][] = [];
		const ft = new RDFileTransfer({
			proto,
			sendMessage: (msg) => device(msg),
			emit: (event: string, ...args: unknown[]) => events.push([event, args[0]]),
			ensureConnected: async () => {},
			isConnected: () => true
		});
		device = fakeDevice(() => ft);
		ft.enable();

		const sheet = new FileTransferModal();
		sheet.open({ deviceId: '900100012', client: { fileTransfer: ft, on: () => {} } });
		// The sheet lists the remote folder when it opens; the operator picks from that list
		await vi.waitFor(() => expect(events.some(([ev]) => ev === 'file_dir')).toBe(true));
		await sheet._downloadRemoteFolder({ name: 'docs', isDir: true, size: 0, entryType: 0 });

		await vi.waitFor(() => expect(saved).toHaveLength(1), { timeout: 4000 });
		expect(alert).not.toHaveBeenCalled();
		const anchor = document.querySelector<HTMLAnchorElement>('a[download]');
		expect(anchor?.download).toBe('docs.zip');
		expect(unzip(new Uint8Array(await saved[0]!.arrayBuffer()))).toEqual({
			'docs/': '',
			'docs/sub/': '',
			'docs/empty/': '',
			'docs/readme.txt': 'hello',
			'docs/sub/notes.md': '# notes\nline two'
		});
		await vi.waitFor(() =>
			expect(
				events.some(
					([ev, data]) => ev === 'file_transfer_complete' && (data as { isFolder?: boolean }).isFolder
				)
			).toBe(true)
		);
		sheet.close();
	});
});

describe('names of the device', () => {
	test.each([
		['a Windows device', 'C:\\odd', { 'box/': '', 'box/in.txt': 'inside' }],
		['another device', '/srv', { 'box/': '', 'box/a_b.txt': 'one name' }]
	])("of %s are the archive's paths", async (_name, folder, files) => {
		const proto = new RDProtocol();
		await proto.load();
		let device: (msg: MessageInit) => void = () => {};
		const ft = new RDFileTransfer({
			proto,
			sendMessage: (msg) => device(msg),
			emit: () => {},
			ensureConnected: async () => {},
			isConnected: () => true
		});
		device = fakeDevice(() => ft);
		ft.enable();
		ft.downloadFolderAsZip(folder, { name: 'box', isDir: true, size: 0, entryType: 0 } as never);
		await vi.waitFor(() => expect(saved).toHaveLength(1), { timeout: 4000 });
		expect(unzip(new Uint8Array(await saved[0]!.arrayBuffer()))).toEqual(files);
	});
});

describe('a blocked file in the folder (#1464)', () => {
	function run(block: (path: string) => boolean) {
		const events: [string, Record<string, unknown>][] = [];
		return (async () => {
			const proto = new RDProtocol();
			await proto.load();
			let device: (msg: MessageInit) => void = () => {};
			const ft = new RDFileTransfer({
				proto,
				sendMessage: (msg) => device(msg),
				emit: (event: string, ...args: unknown[]) =>
					events.push([event, (args[0] as Record<string, unknown>) || {}]),
				ensureConnected: async () => {},
				isConnected: () => true
			});
			device = fakeDevice(() => ft, block);
			ft.enable();
			ft.downloadFolderAsZip('/ops', { name: 'mix', isDir: true, size: 0, entryType: 0 } as never);
			// The folder job's own terminal event, not a blocked child's error.
			const isFolderDone = ([ev, d]: [string, Record<string, unknown>]) =>
				(ev === 'file_transfer_complete' || ev === 'file_transfer_error') && !!d.isFolder;
			await vi.waitFor(() => expect(events.some(isFolderDone)).toBe(true), { timeout: 4000 });
			const done = events.find(isFolderDone)!;
			return { event: done[0], data: done[1], events };
		})();
	}

	test('downloads without it: the ZIP has the rest and the job names what it left out', async () => {
		const { event, data } = await run((p) => p.endsWith('.exe'));
		// The archive holds the two allowed files, never the blocked one.
		expect(saved).toHaveLength(1);
		expect(unzip(new Uint8Array(await saved[0]!.arrayBuffer()))).toEqual({
			'mix/': '',
			'mix/a_first.txt': 'first',
			'mix/z_last.txt': 'last'
		});
		// The folder still completes, and it reports the left-out file by a code
		// the UI translates ("blocked"), not the raw sentence, so the archive
		// never looks complete when it isn't.
		expect(event).toBe('file_transfer_complete');
		expect(data.skippedFiles).toEqual([{ name: 'm_blocked.exe', reason: 'blocked' }]);
	});

	test('every file blocked: no ZIP, the job fails and names all of them', async () => {
		const { event, data } = await run(() => true);
		expect(saved).toHaveLength(0);
		expect(event).toBe('file_transfer_error');
		expect((data.skippedFiles as { name: string }[]).map((f) => f.name).sort()).toEqual([
			'a_first.txt',
			'm_blocked.exe',
			'z_last.txt'
		]);
		expect((data.skippedFiles as { reason: string }[]).every((f) => f.reason === 'blocked')).toBe(true);
	});

	test('the connection drops after the first file: the job fails, no ZIP', async () => {
		const events: [string, Record<string, unknown>][] = [];
		const proto = new RDProtocol();
		await proto.load();
		let served = 0;
		const ftRef = { ft: null as RDFileTransfer | null };
		const answer = (resp: object) =>
			queueMicrotask(() =>
				ftRef.ft!.handleFileResponse(
					FileResponse.decode(FileResponse.encode(FileResponse.fromObject(resp)).finish())
				)
			);
		const sends = new Map<number, string>();
		const dropDevice = (msg: MessageInit) => {
			const action = msg.fileAction;
			if (action?.readDir) {
				const path = action.readDir.path || '/ops';
				const entries = (TREE[path] ?? []).map((e) => ({
					name: e.name,
					entryType: e.dir ? 0 : 4,
					size: e.text ? enc(e.text).length : 0,
					modifiedTime: 1
				}));
				answer({ dir: { id: 0, path, entries } });
			} else if (action?.send) {
				// The device answers the first file and then the connection drops:
				// nothing comes back, so the child stalls (a _failTransfer, not a
				// per-file error the device sent) and the whole job must fail.
				if (served >= 1) return;
				served++;
				const id = Number(action.send.id);
				sends.set(id, action.send.path ?? '');
				answer({ digest: { id, fileNum: 0, fileSize: enc('first').length, lastModified: 1 } });
			} else if (action?.sendConfirm) {
				const id = Number(action.sendConfirm.id);
				answer({
					block: { id, fileNum: 0, data: enc(FILES[sends.get(id) ?? ''] ?? ''), compressed: false, blkId: 0 }
				});
				answer({ done: { id, fileNum: 0 } });
			}
		};
		const ft = new RDFileTransfer({
			proto,
			sendMessage: (msg) => dropDevice(msg),
			emit: (event: string, ...args: unknown[]) =>
				events.push([event, (args[0] as Record<string, unknown>) || {}]),
			ensureConnected: async () => {},
			isConnected: () => true
		});
		ftRef.ft = ft;
		(ft as unknown as { TRANSFER_STALL_MS: number }).TRANSFER_STALL_MS = 40;
		ft.enable();
		ft.downloadFolderAsZip('/ops', { name: 'mix', isDir: true, size: 0, entryType: 0 } as never);
		const isFolderDone = ([ev, d]: [string, Record<string, unknown>]) =>
			(ev === 'file_transfer_complete' || ev === 'file_transfer_error') && !!d.isFolder;
		await vi.waitFor(() => expect(events.some(isFolderDone)).toBe(true), { timeout: 5000 });
		const done = events.find(isFolderDone)!;
		// The job fails outright (no silent skip), and no archive is saved.
		expect(done[0]).toBe('file_transfer_error');
		expect(done[1].skippedFiles).toBeFalsy();
		expect(saved).toHaveLength(0);
	});
});

describe('the ZIP archive', () => {
	test('uses the standard CRC-32 and stores the entries a zip tool can list', async () => {
		expect(crc32(new TextEncoder().encode('123456789'))).toBe(0xcbf43926);
		const zip = await buildZip([
			{ path: 'a/' },
			{ path: 'a/b.txt', data: new Blob(['hi']), modifiedTime: 1_700_000_000 }
		]);
		const bytes = new Uint8Array(await zip.arrayBuffer());
		const view = new DataView(bytes.buffer);
		// End of central directory: two entries, the directory right after the files
		const end = bytes.length - 22;
		expect(view.getUint32(end, true)).toBe(0x06054b50);
		expect(view.getUint16(end + 10, true)).toBe(2);
		const dirAt = view.getUint32(end + 16, true);
		expect(view.getUint32(dirAt, true)).toBe(0x02014b50);
		expect(unzip(bytes)).toEqual({ 'a/': '', 'a/b.txt': 'hi' });
		// The file's CRC in its local header
		const second = 30 + 2;
		expect(view.getUint32(second + 14, true)).toBe(crc32(new TextEncoder().encode('hi')));
	});
});
