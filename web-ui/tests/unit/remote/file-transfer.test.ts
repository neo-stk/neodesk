/**
 * RustDesk file transfer in the browser viewer (src/lib/remote/client/
 * filetransfer.ts): downloads, uploads and folder jobs against a fake
 * device that answers through handleFileResponse. Nothing goes on a wire;
 * what the client sends is caught as messages.
 */
import { afterEach, describe, expect, test, vi } from 'vitest';
import { RDFileTransfer } from '../../../src/lib/remote/client/filetransfer.ts';
import { FileResponse, type MessageInit } from '../../../src/lib/remote/client/generated/protos.ts';
import { RDProtocol } from '../../../src/lib/remote/client/protocol.ts';

const enc = (s: string) => new Uint8Array(new TextEncoder().encode(s));
const tick = (ms = 0) => new Promise((r) => setTimeout(r, ms));

afterEach(() => {
	vi.useRealTimers();
	vi.restoreAllMocks();
});

async function setup() {
	const proto = new RDProtocol();
	await proto.load();
	const sent: MessageInit[] = [];
	const events: [string, Record<string, unknown>][] = [];
	const ft = new RDFileTransfer({
		proto,
		sendMessage: (msg) => sent.push(msg),
		emit: (event: string, ...args: unknown[]) =>
			events.push([event, (args[0] ?? {}) as Record<string, unknown>])
	});
	ft.enable();
	const saved: { name: string; text: string }[] = [];
	ft._saveDownload = async (name, blob) => {
		saved.push({ name, text: await blob.text() });
		return true;
	};
	/** A FileResponse as it comes off the wire */
	const respond = (resp: object) =>
		ft.handleFileResponse(FileResponse.decode(FileResponse.encode(FileResponse.fromObject(resp)).finish()));
	const named = (event: string) => events.filter(([e]) => e === event).map(([, a]) => a);
	return { proto, ft, sent, events, saved, respond, named };
}

/** Decompression that takes a while, as DecompressionStream does: the bytes come back as they went in */
function slowDecompress(ft: RDFileTransfer) {
	return vi.spyOn(ft, '_decompressBlock').mockImplementation(async (data: Uint8Array) => {
		await tick(5);
		return new Uint8Array(data);
	});
}

describe('a download with compressed blocks', () => {
	test('in the browser: the file holds every block in the order the device sent them', async () => {
		const t = await setup();
		slowDecompress(t.ft);
		const id = t.ft.downloadFile('C:\\data', { name: 'a.bin', size: 9 });
		t.respond({ digest: { id, fileNum: 0, fileSize: 9 } });
		t.respond({ block: { id, data: enc('AAA'), compressed: true } });
		t.respond({ block: { id, data: enc('BBB'), compressed: false } });
		t.respond({ block: { id, data: enc('CCC'), compressed: true } });
		t.respond({ done: { id } });
		await vi.waitFor(() => expect(t.saved).toHaveLength(1));
		expect(t.saved[0]).toEqual({ name: 'a.bin', text: 'AAABBBCCC' });
		expect(t.named('file_transfer_error')).toEqual([]);
	});
});

/** The device's folders: each lists its files (name and text) */
const TREE: Record<string, { name: string; text: string }[]> = {
	'/data/docs': [{ name: 'a.txt', text: 'abc' }],
	'/data/other': [{ name: 'b.txt', text: 'xyz' }]
};

/** A device that lists folders but never starts sending a file */
function silentSender(t: Awaited<ReturnType<typeof setup>>) {
	t.ft._sendMessage = (msg) => {
		t.sent.push(msg);
		const path = msg.fileAction?.readDir?.path;
		if (path != null) {
			const entries = (TREE[path] ?? []).map((f) => ({ name: f.name, entryType: 4, size: f.text.length }));
			queueMicrotask(() => t.respond({ dir: { id: 0, path, entries } }));
		}
	};
}

const readDirs = (t: Awaited<ReturnType<typeof setup>>) =>
	t.sent.map((m) => m.fileAction?.readDir?.path).filter((p) => p != null);
const sendIds = (t: Awaited<ReturnType<typeof setup>>) =>
	t.sent.map((m) => m.fileAction?.send?.id).filter((p) => p != null);

describe('a folder transfer whose file does not go through', () => {
	test('a file the device never starts fails the folder after the stall time, and the next folder runs', async () => {
		const t = await setup();
		silentSender(t);
		t.ft.TRANSFER_STALL_MS = 20;
		const first = t.ft.downloadFolderAsZip('/data', { name: 'docs', isDir: true });
		t.ft.downloadFolderAsZip('/data', { name: 'other', isDir: true });
		await vi.waitFor(() =>
			expect(t.named('file_transfer_error').filter((e) => e.id === first && e.isFolder)).toHaveLength(1)
		);
		await vi.waitFor(() => expect(readDirs(t)).toEqual(['/data/docs', '/data/other']));
	});

	test('cancelling the file of a folder ends that folder, and the next folder runs', async () => {
		const t = await setup();
		silentSender(t);
		const first = t.ft.downloadFolderAsZip('/data', { name: 'docs', isDir: true });
		t.ft.downloadFolderAsZip('/data', { name: 'other', isDir: true });
		await vi.waitFor(() => expect(sendIds(t)).toHaveLength(1));
		t.ft.cancelTransfer(Number(sendIds(t)[0]));
		await vi.waitFor(() =>
			expect(t.named('file_transfer_error').filter((e) => e.id === first && e.isFolder)).toHaveLength(1)
		);
		await vi.waitFor(() => expect(readDirs(t)).toEqual(['/data/docs', '/data/other']));
	});
});

describe('resuming a download', () => {
	test('goes on after the blocks that came before the connection broke', async () => {
		const t = await setup();
		// Blocks of 3 bytes
		t.ft.BLOCK_SIZE = 3;
		const sends = () => t.sent.filter((m) => m.fileAction?.send);
		const id = t.ft.downloadFile('/data', { name: 'a.bin', size: 12 });
		await vi.waitFor(() => expect(sends()).toHaveLength(1));
		t.respond({ digest: { id, fileNum: 0, fileSize: 12 } });
		for (const part of ['AAA', 'BBB', 'CCC']) t.respond({ block: { id, data: enc(part) } });
		await tick();
		t.respond({ error: { id, error: 'connection reset' } });
		expect(t.named('file_transfer_error').at(-1)).toMatchObject({ id, resumable: true });

		t.ft.resumeTransfer(id);
		await vi.waitFor(() => expect(sends()).toHaveLength(2));
		t.respond({ digest: { id, fileNum: 0, fileSize: 12 } });
		expect(t.sent.findLast((m) => m.fileAction?.sendConfirm)?.fileAction?.sendConfirm?.offsetBlk).toBe(3);
		t.respond({ block: { id, data: enc('DDD') } });
		t.respond({ done: { id } });
		await vi.waitFor(() => expect(t.saved).toEqual([{ name: 'a.bin', text: 'AAABBBCCCDDD' }]));
	});
});

describe('a file for another device (downloadFileToBlob)', () => {
	test('fails at once when file transfer is off for the session', async () => {
		const t = await setup();
		t.ft.disable();
		await expect(t.ft.downloadFileToBlob('/data', { name: 'a.txt', size: 3 })).rejects.toThrow(
			'File transfer not enabled'
		);
		expect(t.sent).toEqual([]);
	});

	test('gives the file once the device sent it', async () => {
		const t = await setup();
		const blob = t.ft.downloadFileToBlob('/data', { name: 'a.txt', size: 3 });
		const id = Number(t.sent[0]?.fileAction?.send?.id);
		t.respond({ digest: { id, fileNum: 0, fileSize: 3 } });
		t.respond({ block: { id, data: enc('abc') } });
		t.respond({ done: { id } });
		expect(await (await blob).text()).toBe('abc');
	});
});

describe('saving a download into the chosen local folder', () => {
	async function downloaded(save: () => Promise<boolean>) {
		const t = await setup();
		t.ft._saveDownload = save;
		const id = t.ft.downloadFile('/data', { name: 'a.txt', size: 3 });
		t.respond({ digest: { id, fileNum: 0, fileSize: 3 } });
		t.respond({ block: { id, data: enc('abc') } });
		t.respond({ done: { id } });
		const outcome = () =>
			t.events.filter(([e, a]) => a.id === id && /complete|error/.test(e)).map(([e]) => e);
		return { t, id, outcome };
	}

	test('reports the download complete only once the file is saved', async () => {
		let finish: (ok: boolean) => void = () => {};
		const d = await downloaded(() => new Promise<boolean>((r) => (finish = r)));
		await tick(10);
		expect(d.outcome()).toEqual([]);
		finish(true);
		await vi.waitFor(() => expect(d.outcome()).toEqual(['file_transfer_complete']));
	});

	test('a save that fails is an error of the download, not a completion followed by an error', async () => {
		const d = await downloaded(async () => {
			throw new Error('disk full');
		});
		await vi.waitFor(() => expect(d.outcome()).toContain('file_transfer_error'));
		await tick(10);
		expect(d.outcome()).toEqual(['file_transfer_error']);
		expect(d.t.named('file_transfer_error')[0]?.error).toBe('Failed to save file: disk full');
	});
});

describe('a folder walk and the sheet listing at the same time', () => {
	test("each listing goes where it was asked for: the sheet's to the sheet, the walk's to the walk", async () => {
		const t = await setup();
		const entries = (name: string) => [{ name, entryType: 4, size: 3 }];
		let walked: string[] | null = null;
		void t.ft.readDirAsync('/data/docs').then((list) => (walked = list.map((e) => e.name)));
		t.ft.browseDir('/data/other');
		t.respond({ dir: { id: 0, path: '/data/other', entries: entries('b.txt') } });
		await tick();
		expect(t.named('file_dir')).toEqual([
			{ path: '/data/other', entries: [expect.objectContaining({ name: 'b.txt' })] }
		]);
		expect(walked).toBeNull();
		t.respond({ dir: { id: 0, path: '/data/docs', entries: entries('a.txt') } });
		await vi.waitFor(() => expect(walked).toEqual(['a.txt']));
		expect(t.named('file_dir')).toHaveLength(1);
	});

	// L234: RustDesk answers a send request with the job's files as a FileDirectory
	// under the transfer's id and the file's path
	test("a download's file list does not move the sheet into the file", async () => {
		const t = await setup();
		t.ft.browseDir('C:\\data');
		t.respond({ dir: { id: 0, path: 'C:\\data', entries: [{ name: 'a.txt', entryType: 4, size: 3 }] } });
		await tick();
		const id = t.ft.downloadFile('C:\\data', { name: 'a.txt', size: 3 });
		t.respond({ dir: { id, path: 'C:\\data\\a.txt', entries: [{ name: '', entryType: 4, size: 3 }] } });
		t.respond({ digest: { id, fileNum: 0, fileSize: 3 } });
		t.respond({ block: { id, data: enc('abc'), compressed: false } });
		t.respond({ done: { id } });
		await vi.waitFor(() => expect(t.saved).toEqual([{ name: 'a.txt', text: 'abc' }]));
		expect(t.named('file_dir')).toEqual([
			{ path: 'C:\\data', entries: [expect.objectContaining({ name: 'a.txt' })] }
		]);
		expect(t.ft.currentPath).toBe('C:\\data');
	});

	test('a device that names the folder a little differently still answers the walk', async () => {
		const t = await setup();
		let walked: string[] | null = null;
		void t.ft.readDirAsync('C:/data/docs').then((list) => (walked = list.map((e) => e.name)));
		t.respond({ dir: { id: 0, path: 'C:/Data/Docs', entries: [{ name: 'a.txt', entryType: 4 }] } });
		await vi.waitFor(() => expect(walked).toEqual(['a.txt']));
		expect(t.named('file_dir')).toEqual([]);
	});
});

describe('a folder the device refuses', () => {
	test('says why at once instead of timing out, and a transfer error stays a transfer error', async () => {
		vi.useFakeTimers();
		const t = await setup();
		t.ft.browseDir('/root');
		// The device answers a listing it can't read with an error of job 0
		t.respond({ error: { id: 0, error: 'Permission denied (os error 13)', fileNum: -1 } });
		expect(t.named('file_browse_error')).toEqual([
			{ path: '/root', error: 'Permission denied (os error 13)' }
		]);
		vi.advanceTimersByTime(6000);
		expect(t.named('file_browse_timeout')).toEqual([]);
		expect(t.named('file_transfer_error')).toEqual([]);

		// Without a listing pending, an error is a transfer's
		t.respond({ error: { id: 7, error: 'Disk full', fileNum: 0 } });
		expect(t.named('file_browse_error')).toHaveLength(1);
		expect(t.named('file_transfer_error')).toEqual([expect.objectContaining({ id: 7, error: 'Disk full' })]);
	});
});

describe('the remote-to-remote limit', () => {
	test("is refused in the console language, with the limit in the reader's format", async () => {
		const { setStrings } = await import('#lib/i18n/i18n.svelte.ts');
		const { setFormatPrefs } = await import('#lib/i18n/prefs.svelte.ts');
		setStrings('de', 'ltr', {
			remote: { file_remote_to_remote_too_large: 'Höchstens {size} je Datei.' }
		});
		setFormatPrefs({ formats: 'de-DE' });
		const ft = new RDFileTransfer({ proto: new RDProtocol(), sendMessage: () => {}, emit: () => {} });
		await expect(ft.downloadFileToBlob('/big.iso', { size: 300_000_000 } as never)).rejects.toThrow(
			'Höchstens 256 MB je Datei.'
		);
		setFormatPrefs({ formats: 'auto' });
		setStrings('en', 'ltr', {});
	});
});

/** A device's folder: what is in it by name. An array stands for a link to somewhere else */
interface Tree {
	[name: string]: Tree | string | [string];
}

/**
 * A device that deletes as the NeoDesk app does (hbb_common fs.rs): a
 * folder loses its links and empty folders, and the answer is done also
 * when something is left.
 */
function device(t: Awaited<ReturnType<typeof setup>>, root: Tree, refuse: Record<string, string> = {}) {
	const at = (path: string) => {
		const names = path.split('/').filter(Boolean);
		const name = names.pop() ?? '';
		const parent = names.reduce<Tree>((dir, n) => dir[n] as Tree, root);
		return { parent, name };
	};
	const folder = (path: string) => (path === '/' ? root : (at(path).parent[at(path).name] as Tree));
	const kind = (v: Tree[string]) => (typeof v === 'string' ? 4 : Array.isArray(v) ? 2 : 0);
	const prune = (dir: Tree): boolean => {
		for (const [name, v] of Object.entries(dir)) {
			if (kind(v) === 2 || (kind(v) === 0 && prune(v as Tree))) Reflect.deleteProperty(dir, name);
		}
		return Object.keys(dir).length === 0;
	};
	const asked: string[] = [];
	t.ft._sendMessage = (msg) => {
		const a = (msg as { fileAction: Record<string, { id: number; path: string; includeHidden?: boolean }> })
			.fileAction;
		const [what, req] = Object.entries(a)[0]!;
		asked.push(what + ' ' + req.path);
		const answer = (): object => {
			if (refuse[req.path]) return { error: { id: req.id ?? 0, error: refuse[req.path] } };
			if (what === 'readDir') {
				const entries = Object.entries(folder(req.path))
					.filter(([name]) => req.includeHidden || !name.startsWith('.'))
					.map(([name, v]) => ({ name, entryType: kind(v) }));
				return { dir: { path: req.path, entries } };
			}
			const { parent, name } = at(req.path);
			if (what === 'removeFile' || prune(parent[name] as Tree)) Reflect.deleteProperty(parent, name);
			return { done: { id: req.id } };
		};
		queueMicrotask(() => t.respond(answer()));
	};
	return asked;
}

describe('deleting a folder', () => {
	test('takes its files, hidden ones too, and never what a link points to', async () => {
		const t = await setup();
		const root: Tree = {
			old: { 'a.txt': 'a', '.hidden': 'h', sub: { deep: { 'b.txt': 'b' }, empty: {} }, link: ['/keep'] },
			keep: { 'c.txt': 'c' }
		};
		const asked = device(t, root);
		t.ft.removeDir('/old', true);
		await vi.waitFor(() => expect(t.named('file_action')).toHaveLength(1));
		expect(root).toEqual({ keep: { 'c.txt': 'c' } });
		expect(asked.filter((a) => a.includes('link') || a.includes('keep'))).toEqual([]);
		expect(t.named('file_action_error')).toEqual([]);
	});

	test('stops at a file that stays and names it', async () => {
		const t = await setup();
		const root: Tree = { old: { 'open.docx': 'x' } };
		const asked = device(t, root, { '/old/open.docx': 'Used by another process (os error 32)' });
		t.ft.removeDir('/old', true);
		await vi.waitFor(() => expect(t.named('file_action_error')).toHaveLength(1));
		expect(t.named('file_action_error')[0]).toEqual({
			action: 'remove_dir',
			path: '/old/open.docx',
			error: 'Used by another process (os error 32)'
		});
		expect(asked).not.toContain('removeDir /old');
	});

	test('a folder in it that cannot be read is an error at once', async () => {
		const t = await setup();
		device(t, { old: { locked: { 'a.txt': 'a' } } }, { '/old/locked': 'Permission denied (os error 13)' });
		t.ft.removeDir('/old', true);
		await vi.waitFor(() => expect(t.named('file_action_error')).toHaveLength(1));
		expect(t.named('file_action_error')[0]).toMatchObject({ error: 'Permission denied (os error 13)' });
	});

	test('the device says done but the folder is still there', async () => {
		const t = await setup();
		const root: Tree = { old: {} };
		device(t, root);
		const send = t.ft._sendMessage;
		t.ft._sendMessage = (msg) => {
			send(msg);
			// Something new landed in it in the meantime
			if ('removeDir' in (msg as { fileAction: object }).fileAction) (root.old as Tree)['new.txt'] = 'n';
		};
		t.ft.removeDir('/old', true);
		await vi.waitFor(() => expect(t.named('file_action_error')).toHaveLength(1));
		expect(t.named('file_action_error')[0]).toMatchObject({ path: '/old', error: 'access' });
	});
});

test('a new folder, a deletion and a new name the device refuses are said, and end no transfer', async () => {
	const t = await setup();
	t.ft.createDir('/root/new');
	t.ft.removeFile('/root/a.txt');
	t.ft.rename('/root/a.txt', 'b.txt');
	for (const id of [1, 2, 3]) t.respond({ error: { id, error: 'Permission denied (os error 13)' } });
	await vi.waitFor(() => expect(t.named('file_action_error')).toHaveLength(3));
	expect(t.named('file_action_error').map((e) => e.action + ' ' + e.path)).toEqual([
		'create_dir /root/new',
		'remove_file /root/a.txt',
		'rename /root/a.txt'
	]);
	expect(t.named('file_transfer_error')).toEqual([]);
});
