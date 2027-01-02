/**
 * MeshCentral remote files protocol (relay p=5) for NeoDesk mesh transport.
 */
import { asRecord } from './cdap-filetransfer.ts';
import { fieldOf } from './fields.ts';
import { RDFileTransfer, type RDFileActionErrorEvent, type RDFileActionEvent } from './filetransfer.ts';
import { foldersFirst } from './local-files.ts';
import { askState, asksPerson, askText, cannotAsk } from './mesh-ask.ts';
import { page } from './page.ts';

const CTRL = '102938';
const PROTOCOL = '5';

/** A directory entry as the file sheet lists it */
export interface MeshFileEntry {
	name: string;
	size: number;
	/** Milliseconds */
	modifiedTime: number;
	isDir: boolean;
}

export interface MeshDownload {
	id: number;
	type: 'download';
	/** The whole path on the device */
	path: string;
	fileName: string;
	fileSize: number;
	receivedBytes: number;
	chunks: Uint8Array<ArrayBuffer>[];
	/** 'transferring' once the agent said that the pieces of this file follow */
	status: 'pending' | 'transferring';
	reqid: number;
}

export interface MeshUpload {
	id: number;
	type: 'upload';
	/** The whole path on the device */
	path: string;
	file: File;
	fileSize: number;
	/** Bytes read and sent so far */
	offset: number;
	reqid: number;
}

export type MeshTransfer = MeshDownload | MeshUpload;

/** The events the transfer emits through its session, and their data */
export interface MeshFileEvents {
	file_browsing: { path: string };
	/** text: what it waits for */
	file_connecting: { text: string };
	file_browse_timeout: { path: string };
	file_browse_error: { path: string; error: string };
	file_connect_error: { error: unknown };
	file_dir: { path: string; entries: MeshFileEntry[] };
	file_transfer_start: { id: number; type: 'download' | 'upload'; fileName: string; fileSize: number };
	/** The fields the file sheet reads */
	file_transfer_progress: { id: number; transferred: number; fileSize: number; percent: number };
	file_transfer_complete: { id: number; type: 'download' | 'upload' };
	file_transfer_error: { id: number; error: unknown };
	file_transfer_cancelled: { id: number };
	/** Something on the device changed: the file sheet lists the folder again */
	file_action: undefined;
	file_action_error: RDFileActionErrorEvent;
}

export type MeshFileEmit = <E extends keyof MeshFileEvents>(event: E, data: MeshFileEvents[E]) => void;

/** A file of the remote list to download */
export interface MeshRemoteFile {
	name: string;
	size?: unknown;
}

/** A message of the files relay as JSON.parse read it */
interface MeshFileMessage {
	ctrlChannel?: unknown;
	action?: unknown;
	dir?: unknown;
	path?: unknown;
	reqid?: unknown;
	/** Why an ls, mkdir or rm failed: exists, access, gone, or the agent's words */
	error?: unknown;
}

/** An entry of an ls answer: name, size, modified time in seconds */
interface MeshDirItem {
	n?: unknown;
	s?: unknown;
	/** 1 a drive, 2 a folder, 3 a file */
	t?: unknown;
	dt?: unknown;
}

interface MeshLs {
	action: 'ls';
	path: string;
	reqid: number;
}

interface MeshMkdir {
	action: 'mkdir';
	path: string;
	reqid: number;
}

interface MeshRm {
	action: 'rm';
	path: string;
	delfiles: string[];
	rec?: number;
	reqid: number;
}

/** How long the agent may take for a change: a large folder takes a while to delete */
const CHANGE_LIMIT_MS = 120_000;

/** A change the agent was asked for and hasn't answered yet */
interface MeshPendingChange {
	event: RDFileActionEvent;
	timer: ReturnType<typeof setTimeout>;
}

interface MeshDownloadRequest {
	action: 'download';
	path: string;
	reqid: number;
}

interface MeshUploadRequest {
	action: 'upload';
	path: string;
	reqid: number;
}

interface MeshUploadDone {
	action: 'uploaddone';
	reqid: number;
}

interface MeshTransferStep {
	action: 'downloadack' | 'downloadcancel' | 'uploadcancel';
	reqid: number;
}

/** What the client sends on the files relay as JSON */
export type MeshFileRequest =
	MeshLs | MeshMkdir | MeshRm | MeshDownloadRequest | MeshUploadRequest | MeshUploadDone | MeshTransferStep;

export class MeshFileTransfer {
	_deviceId: string;
	_emit: MeshFileEmit;
	_ws: WebSocket | null;
	_enabled: boolean;
	_currentPath: string;
	_nextId: number;
	_nextReqId: number;
	_transfers: Map<number, MeshTransfer>;
	/** By the request's id */
	_changes: Map<number, MeshPendingChange>;
	/** The agent serves one transfer at a time: the one that runs, and those that wait */
	_active: number | null = null;
	_waiting: number[] = [];
	_browseTimeout: ReturnType<typeof setTimeout> | null;
	/** The ls answer came, or the browse timed out */
	_browseTimedOut: boolean;
	_connecting: Promise<void> | null;
	_relayReady: boolean;
	/**
	 * Set by the file sheet: saves a finished download into the chosen local
	 * folder; false (or a promise of false) leaves it to the browser
	 */
	_saveDownload: ((fileName: string, blob: Blob) => unknown) | null;

	constructor(deviceId: string, emit?: MeshFileEmit | null) {
		this._deviceId = deviceId;
		this._emit = emit || (() => {});
		this._ws = null;
		this._enabled = false;
		this._currentPath = '';
		this._nextId = 1;
		this._nextReqId = 1;
		this._transfers = new Map();
		this._changes = new Map();
		this._browseTimeout = null;
		this._browseTimedOut = false;
		this._connecting = null;
		this._relayReady = false;
		this._saveDownload = null;
	}

	enable(): void {
		this._enabled = true;
	}

	disable(): void {
		this._enabled = false;
		this.cancelAll();
		for (const change of this._changes.values()) clearTimeout(change.timer);
		this._changes.clear();
		if (this._ws) {
			try {
				this._ws.close();
			} catch {
				/* ignore */
			}
			this._ws = null;
		}
		this._relayReady = false;
	}

	get enabled(): boolean {
		return this._enabled;
	}

	get currentPath(): string {
		return this._currentPath;
	}

	_ensureConnected(): Promise<void> {
		if (this._ws && this._ws.readyState === WebSocket.OPEN && this._relayReady) {
			return Promise.resolve();
		}
		if (this._connecting) return this._connecting;

		this._connecting = (async () => {
			const relayBase = window.location.origin + '/';
			const headers: Record<string, string> = {
				'Content-Type': 'application/json',
				Accept: 'application/json'
			};
			const csrf = page().NeoDesk?.csrfToken || '';
			if (csrf) headers['X-CSRF-Token'] = csrf;
			const resp = await fetch(
				'/api/mesh/devices/' +
					encodeURIComponent(this._deviceId) +
					'/files?relay_base=' +
					encodeURIComponent(relayBase),
				{
					method: 'POST',
					credentials: 'same-origin',
					headers: headers
				}
			);
			if (!resp.ok) {
				const err: unknown = await resp.json().catch(() => ({}));
				if (cannotAsk(err)) throw new Error(askText('cannot'));
				throw new Error(String(fieldOf(err, 'error') || 'Mesh files tunnel failed'));
			}
			const data: unknown = await resp.json();
			const url = fieldOf(data, 'browser_url') || fieldOf(fieldOf(data, 'data'), 'browser_url');
			if (!url || typeof url !== 'string') throw new Error('No mesh relay URL');
			const wsUrl = url.indexOf('http') === 0 ? url.replace(/^http/, 'ws') : window.location.origin + url;

			const asks = asksPerson(data);
			if (asks) {
				// The person gets their time; a browse that waits for them has not timed out
				if (this._browseTimeout) clearTimeout(this._browseTimeout);
				this._emit('file_connecting', { text: askText('waiting') });
			}

			return new Promise<void>((resolve, reject) => {
				const ws = new WebSocket(wsUrl);
				ws.binaryType = 'arraybuffer';
				this._ws = ws;
				this._relayReady = false;

				ws.onerror = () => {
					reject(new Error('Mesh files relay error'));
				};
				ws.onclose = () => {
					reject(new Error('Mesh files relay closed'));
					if (this._ws !== ws) return;
					this._relayReady = false;
					this._ws = null;
					// The rest of the running transfer never comes
					if (this._active != null) this._failTransfer(this._active);
					for (const reqid of [...this._changes.keys()]) this._changeEnded(reqid, 'silent');
				};
				let started = false;
				const ready = () => {
					this._relayReady = true;
					resolve();
				};
				ws.onmessage = (ev: MessageEvent<unknown>) => {
					if (typeof ev.data === 'string') {
						if (ev.data === 'c' || ev.data === 'cr') {
							if (started) return;
							started = true;
							ws.send(PROTOCOL);
							if (!asks) ready();
							return;
						}
						const ask = askState(ev.data);
						if (ask === 'allowed') ready();
						else if (ask && ask !== 'waiting') reject(new Error(askText(ask)));
						return;
					}
					if (ev.data instanceof ArrayBuffer || ArrayBuffer.isView(ev.data)) this._onBinary(ev.data);
				};

				setTimeout(
					() => {
						if (!this._relayReady) {
							reject(new Error('Mesh files relay timeout'));
							try {
								ws.close();
							} catch {
								/* ignore */
							}
						}
					},
					asks ? 60000 : 30000
				);
			});
		})().finally(() => {
			this._connecting = null;
		});

		return this._connecting;
	}

	_sendJson(obj: MeshFileRequest): void {
		if (!this._ws || this._ws.readyState !== WebSocket.OPEN) return;
		this._ws.send(JSON.stringify(obj));
	}

	_onBinary(data: ArrayBuffer | ArrayBufferView): void {
		const buf = data instanceof ArrayBuffer ? new Uint8Array(data) : new Uint8Array(data.buffer || data);
		if (buf.length === 0) return;

		if (buf[0] === 123) {
			try {
				const text = new TextDecoder().decode(buf);
				this._onJson(text);
			} catch {
				/* ignore */
			}
			return;
		}

		// A piece of the running download, with a zero byte in front
		const t = this._running();
		if (buf[0] !== 0 || t?.type !== 'download' || t.status !== 'transferring') return;
		t.receivedBytes += buf.length - 1;
		t.chunks.push(buf.slice(1));
		this._sendJson({ action: 'downloadack', reqid: t.reqid });
		this._emit('file_transfer_progress', {
			id: t.id,
			transferred: t.receivedBytes,
			fileSize: t.fileSize,
			percent: t.fileSize > 0 ? Math.min(100, Math.round((t.receivedBytes / t.fileSize) * 100)) : 0
		});
	}

	_running(): MeshTransfer | undefined {
		return this._active == null ? undefined : this._transfers.get(this._active);
	}

	/** Start the next waiting transfer when none runs */
	_startNext(): void {
		while (this._active == null) {
			const id = this._waiting.shift();
			if (id == null) return;
			const t = this._transfers.get(id);
			if (!t) continue; // cancelled while it waited
			this._active = id;
			this._ensureConnected()
				.then(() => {
					if (this._active === id) this._begin(t);
				})
				.catch((err: unknown) => this._failTransfer(id, fieldOf(err, 'message')));
		}
	}

	_begin(t: MeshTransfer): void {
		if (t.type === 'download') {
			this._sendJson({ action: 'download', path: t.path, reqid: t.reqid });
			return;
		}
		this._sendJson({ action: 'upload', path: t.path, reqid: t.reqid });
		this._continueUpload(t);
	}

	/** Forget a transfer and let the next one run */
	_endTransfer(id: number): void {
		this._transfers.delete(id);
		if (this._active !== id) return;
		this._active = null;
		this._startNext();
	}

	/** Without an error's words the file sheet says that it failed */
	_failTransfer(id: number, error?: unknown): void {
		if (!this._transfers.has(id)) return;
		this._emit('file_transfer_error', { id: id, error: error });
		this._endTransfer(id);
	}

	_onJson(text: string): void {
		let parsed: unknown;
		try {
			parsed = JSON.parse(text);
		} catch {
			return;
		}
		const msg = asRecord<MeshFileMessage>(parsed);

		if (msg.ctrlChannel === CTRL) return;

		if (msg.action === 'ls' && msg.dir) {
			this._browseTimedOut = true;
			if (this._browseTimeout) clearTimeout(this._browseTimeout);
			const path = typeof msg.path === 'string' ? msg.path : '';
			// The folder can't be read: an empty list would say that it is empty
			if (msg.error) {
				this._emit('file_browse_error', { path: path, error: String(msg.error) });
				return;
			}
			this._currentPath = path;
			const dir: unknown[] = Array.isArray(msg.dir) ? msg.dir : [];
			const entries = dir.map((item): MeshFileEntry => {
				const e = asRecord<MeshDirItem>(item);
				const name = typeof e.n === 'string' ? e.n : '';
				return {
					name: name,
					size: typeof e.s === 'number' ? e.s : 0,
					modifiedTime: Number(e.dt || 0) * 1000,
					isDir: e.t === 1 || e.t === 2
				};
			});
			entries.sort(foldersFirst);
			this._emit('file_dir', { path: this._currentPath, entries: entries });
			return;
		}

		if (msg.action === 'mkdir' || msg.action === 'rm') {
			this._changeEnded(Number(msg.reqid), msg.error ? String(msg.error) : undefined);
			return;
		}

		const t = this._running();
		if (!t || t.reqid !== msg.reqid) return;
		if (msg.action === 'uploaderror' || msg.action === 'downloaderror') {
			this._failTransfer(t.id);
		} else if (t.type === 'download') {
			if (msg.action === 'downloadstart') t.status = 'transferring';
			else if (msg.action === 'downloaddone') this._finishDownload(t);
		} else if (msg.action === 'uploadack') {
			// The agent wrote the last chunk
			this._continueUpload(t);
		} else if (msg.action === 'uploaddone') {
			this._emit('file_transfer_complete', { id: t.id, type: 'upload' });
			this._emit('file_action', undefined);
			this._endTransfer(t.id);
		}
	}

	browseDir(path?: string | null): void {
		if (!this._enabled) return;
		const dir = path != null ? path : '';
		this._emit('file_browsing', { path: dir });
		this._browseTimedOut = false;
		const limit = () => {
			if (this._browseTimeout) clearTimeout(this._browseTimeout);
			this._browseTimeout = setTimeout(() => {
				if (!this._browseTimedOut) {
					this._browseTimedOut = true;
					this._emit('file_browse_timeout', { path: dir });
				}
			}, 8000);
		};
		limit();

		this._ensureConnected()
			.then(() => {
				limit();
				const reqid = this._nextReqId++;
				this._sendJson({ action: 'ls', path: dir, reqid: reqid });
			})
			.catch((err: unknown) => this._connectFailed(err));
	}

	/** The files connection could not be opened: the file sheet says why */
	_connectFailed(err: unknown): void {
		this._browseTimedOut = true;
		if (this._browseTimeout) clearTimeout(this._browseTimeout);
		this._emit('file_connect_error', { error: fieldOf(err, 'message') });
	}

	browseParent(): void {
		if (!this._currentPath) return;
		const parent = RDFileTransfer.parentRemotePath(this._currentPath);
		this.browseDir(parent);
	}

	createDir(path: string): void {
		const reqid = this._nextReqId++;
		this._change({ action: 'mkdir', path: path, reqid: reqid }, { action: 'create_dir', path: path });
	}

	removeFile(path: string): void {
		this._remove(path, { action: 'remove_file', path: path });
	}

	removeDir(path: string, recursive?: boolean): void {
		this._remove(path, { action: 'remove_dir', path: path }, recursive);
	}

	_remove(path: string, event: RDFileActionEvent, recursive?: boolean): void {
		const name = RDFileTransfer.remoteName(path);
		this._change(
			{
				action: 'rm',
				path: RDFileTransfer.parentRemotePath(path) || '/',
				delfiles: [name],
				rec: recursive ? 1 : 0,
				reqid: this._nextReqId++
			},
			event
		);
	}

	/** Ask the agent for a change; its answer tells the sheet */
	_change(ask: MeshMkdir | MeshRm, event: RDFileActionEvent): void {
		this._ensureConnected()
			.then(() => {
				const timer = setTimeout(() => this._changeEnded(ask.reqid, 'silent'), CHANGE_LIMIT_MS);
				this._changes.set(ask.reqid, { event: event, timer: timer });
				this._sendJson(ask);
			})
			.catch((err: unknown) => this._connectFailed(err));
	}

	/** A change is done, or wasn't made because of error */
	_changeEnded(reqid: number, error?: string): void {
		const change = this._changes.get(reqid);
		if (!change) return;
		clearTimeout(change.timer);
		this._changes.delete(reqid);
		this._emit('file_action', undefined);
		if (error) this._emit('file_action_error', { ...change.event, error: error });
	}

	downloadFile(remotePath: string, fileEntry: MeshRemoteFile): number {
		if (!this._enabled) return -1;
		const id = this._nextId++;
		const sep = remotePath.indexOf('\\') >= 0 ? '\\' : '/';
		const transfer: MeshDownload = {
			id: id,
			type: 'download',
			path: remotePath + (remotePath.endsWith(sep) ? '' : sep) + fileEntry.name,
			fileName: fileEntry.name,
			fileSize: Number(fileEntry.size || 0),
			receivedBytes: 0,
			chunks: [],
			status: 'pending',
			reqid: this._nextReqId++
		};
		this._transfers.set(id, transfer);

		this._emit('file_transfer_start', {
			id: id,
			type: 'download',
			fileName: fileEntry.name,
			fileSize: transfer.fileSize
		});

		this._waiting.push(id);
		this._startNext();
		return id;
	}

	_finishDownload(t: MeshDownload): void {
		const id = t.id;
		this._endTransfer(id);
		const blob = new Blob(t.chunks);
		const browserDownload = (): void => {
			const url = URL.createObjectURL(blob);
			const a = document.createElement('a');
			a.href = url;
			a.download = t.fileName;
			a.click();
			URL.revokeObjectURL(url);
		};
		// Into the folder chosen in the file sheet when its hook takes the file, else the browser's download
		const save = this._saveDownload;
		if (typeof save !== 'function') {
			browserDownload();
			this._emit('file_transfer_complete', { id: id, type: 'download' });
			return;
		}
		Promise.resolve()
			.then(() => save(t.fileName, blob))
			.then((savedToFolder) => {
				if (!savedToFolder) browserDownload();
				this._emit('file_transfer_complete', { id: id, type: 'download' });
			})
			.catch((err: unknown) => {
				this._emit('file_transfer_error', {
					id: id,
					error: 'Failed to save file: ' + (fieldOf(err, 'message') || 'unknown error')
				});
			});
	}

	uploadFile(file: File, remotePath: string): number {
		if (!this._enabled) return -1;
		const id = this._nextId++;
		const sep = remotePath.indexOf('\\') >= 0 ? '\\' : '/';
		const transfer: MeshUpload = {
			id: id,
			type: 'upload',
			path: remotePath + (remotePath.endsWith(sep) ? '' : sep) + file.name,
			file: file,
			fileSize: file.size,
			offset: 0,
			reqid: this._nextReqId++
		};
		this._transfers.set(id, transfer);

		this._emit('file_transfer_start', {
			id: id,
			type: 'upload',
			fileName: file.name,
			fileSize: file.size
		});

		this._waiting.push(id);
		this._startNext();
		return id;
	}

	/** Send the next chunk, or say that all are there; the agent answers when it closed the file */
	_continueUpload(t: MeshUpload): void {
		if (t.offset < t.fileSize) this._readUploadChunk(t);
		else this._sendJson({ action: 'uploaddone', reqid: t.reqid });
	}

	/** Read the next 64 KB of the file and send it; the agent's uploadack asks for the one after */
	_readUploadChunk(transfer: MeshUpload): void {
		const chunkSize = 65536;
		const start = transfer.offset;
		const end = Math.min(start + chunkSize, transfer.fileSize);
		const slice = transfer.file.slice(start, end);
		slice
			.arrayBuffer()
			.then((buf) => {
				if (this._active !== transfer.id) return;
				transfer.offset = end;
				this._sendUploadChunk(new Uint8Array(buf));
			})
			.catch((err: unknown) => {
				if (this._active !== transfer.id) return;
				this._sendJson({ action: 'uploadcancel', reqid: transfer.reqid });
				this._failTransfer(transfer.id, fieldOf(err, 'message'));
			});
	}

	_sendUploadChunk(chunk: Uint8Array): void {
		if (!this._ws || this._ws.readyState !== WebSocket.OPEN) return;
		const out = new Uint8Array(chunk.length + 1);
		out[0] = 0;
		out.set(chunk, 1);
		this._ws.send(out);
	}

	cancelTransfer(id: number): boolean {
		const t = this._transfers.get(id);
		if (!t) return false;
		if (this._active === id) {
			this._sendJson({ action: t.type === 'download' ? 'downloadcancel' : 'uploadcancel', reqid: t.reqid });
		}
		this._emit('file_transfer_cancelled', { id: id });
		this._endTransfer(id);
		return true;
	}

	cancelAll(): void {
		this._waiting = [];
		this._transfers.clear();
		this._active = null;
	}
}
